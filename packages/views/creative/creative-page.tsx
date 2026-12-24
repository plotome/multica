"use client";

import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { cn } from "@multica/ui/lib/utils";
import { useQuery } from "@tanstack/react-query";
import { api } from "@multica/core/api";
import {
  creativePath,
  creativeSearch,
  issueRouteRef,
  parseCreativeLocation,
  useWorkspacePaths,
  useWorkspaceSlug,
  type CreativeLocation,
} from "@multica/core/paths";
import { useTheme } from "@multica/ui/components/common/theme-provider";
import { useLocale, useT } from "../i18n";
import { useNavigation } from "../navigation";
import { CREATIVE_STUDIO_PATH, creativeInit, creativeOpen, parseStudioMessage, type CreativeNavigateTarget } from "./bridge";

/**
 * Bearer credential for the studio. Desktop already holds one; the web app
 * runs on cookies, so it asks for a short-lived token the same way the CLI
 * login does. Re-read hourly so a long-open page keeps a valid one.
 */
function useStudioToken() {
  return useQuery({
    queryKey: ["creative", "studio-token"],
    queryFn: async () => api.getToken() ?? (await api.issueCliToken()).token,
    staleTime: 60 * 60 * 1000,
    refetchInterval: 60 * 60 * 1000,
  });
}

/**
 * Keep-alive: the studio is a full app (≈2 MB, a document fetch, its own
 * scroll and drafts), and both shells unmount a route on every navigation —
 * desktop even mounts only the active tab. So the iframe lives in
 * CreativeStudioHost, mounted once per shell beside the routed content, and the
 * routed CreativePage only says "show it now". Leaving the page hides the
 * studio instead of destroying it; coming back shows it as it was.
 */
let mountedPages = 0;
const listeners = new Set<() => void>();
function subscribe(listener: () => void) {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}
const isShown = () => mountedPages > 0;

/** The routed page: shows the shell's studio while it is mounted. */
export function CreativePage() {
  useEffect(() => {
    mountedPages += 1;
    listeners.forEach((l) => l());
    return () => {
      mountedPages -= 1;
      listeners.forEach((l) => l());
    };
  }, []);
  return <div className="min-h-0 flex-1" />;
}

/**
 * Mount once in the shell's content column (a `relative` box). Renders
 * nothing until the studio is first opened, then keeps it alive.
 */
export function CreativeStudioHost() {
  const shown = useSyncExternalStore(subscribe, isShown, () => false);
  const [opened, setOpened] = useState(shown);
  useEffect(() => {
    if (shown) setOpened(true);
  }, [shown]);
  return opened ? <StudioFrame shown={shown} /> : null;
}

/**
 * Keeps the page's address and the studio on the same manuscript. The address
 * is the only history: the studio reports where the author went and the page
 * navigates there; every other change of address — a link, back or forward,
 * another tab — is sent to the studio, which saves before it leaves.
 */
function useStudioAddress(shown: boolean, send: (location: CreativeLocation) => void) {
  const navigation = useNavigation();
  const slug = useWorkspaceSlug();
  // The studio outlives its page by a render while another route commits;
  // that route's address is not the studio's to read or change.
  const here = shown && !!slug && navigation.pathname === creativePath(slug);
  const address = here ? parseCreativeLocation(navigation.searchParams, navigation.hash) : null;
  const search = creativeSearch(address);

  const current = useRef({ navigation, slug, here, address, search });
  useLayoutEffect(() => {
    current.current = { navigation, slug, here, address, search };
  });
  /** Where the studio is, or was last asked to go. */
  const studio = useRef<CreativeLocation | null>(address);
  /** Addresses requested for the studio's own moves that have not committed yet. */
  const requested = useRef<{ search: string; push: boolean }[]>([]);

  useEffect(() => {
    const { navigation: nav, slug: workspace, address: location } = current.current;
    const own = requested.current.findIndex((r) => r.search === search);
    if (here && own >= 0) {
      requested.current.splice(0, own + 1);
      return;
    }
    requested.current = [];
    if (!here || !workspace) return;
    if (!location) {
      // The rail's bare address means "where I was"; the studio reports the
      // place it restores when this page has not seen one yet.
      if (studio.current) nav.replace(creativePath(workspace, studio.current));
      return;
    }
    if (search === creativeSearch(studio.current)) return;
    studio.current = location;
    send(location);
  }, [here, search, send]);

  // On the web a query-only move changes the URL before the page renders it.
  // Going back in that gap returns to the address last rendered, so nothing
  // above re-runs and the studio would stay on the manuscript just left.
  useEffect(() => {
    const onPopState = () => {
      if (requested.current.length === 0) return;
      const { slug: workspace } = current.current;
      if (!workspace || window.location.pathname !== creativePath(workspace)) return;
      const location = parseCreativeLocation(new URLSearchParams(window.location.search), window.location.hash);
      if (!location) return;
      requested.current = [];
      if (creativeSearch(location) === creativeSearch(studio.current)) return;
      studio.current = location;
      send(location);
    };
    window.addEventListener("popstate", onPopState);
    return () => window.removeEventListener("popstate", onPopState);
  }, [send]);

  return useMemo(
    () => ({
      /** The manuscript a (re)loading studio starts on; null lets it restore its own. */
      start: () => {
        const { here: onPage, address: location } = current.current;
        if (!onPage) return studio.current;
        if (location) studio.current = location;
        return location;
      },
      moved: (location: CreativeLocation, replace: boolean) => {
        const { navigation: nav, slug: workspace, here: onPage, address: at, search: now } = current.current;
        const pending = requested.current.at(-1);
        // `replace` only ever restyles the place already open. For another
        // manuscript it is a restored place reported after a link moved on.
        if (onPage && replace && !pending && at && (at.topic !== location.topic || at.file !== location.file)) return;
        studio.current = location;
        const next = creativeSearch(location);
        // Hidden: a late report must not change another page's address.
        if (!onPage || !workspace || next === (pending?.search ?? now)) return;
        // Replacing now would drop the entry still on its way.
        const push = !replace || requested.current.some((r) => r.push);
        requested.current.push({ search: next, push });
        nav[push ? "push" : "replace"](creativePath(workspace, location));
      },
    }),
    [],
  );
}

function StudioFrame({ shown }: { shown: boolean }) {
  const { t } = useT("layout");
  const locale = useLocale();
  const { resolvedTheme } = useTheme();
  const navigation = useNavigation();
  const paths = useWorkspacePaths();
  const slug = useWorkspaceSlug() ?? "";
  const frame = useRef<HTMLIFrameElement>(null);
  // Bumped on every `ready`, so a studio that reloads gets init again.
  const [readyCount, setReadyCount] = useState(0);
  const token = useStudioToken();
  /** `ready` that has been answered with init; until then init carries the place to open. */
  const answered = useRef(0);

  // The studio is served beside the web app; on desktop that is the app URL,
  // not the renderer's file:// origin.
  const base = navigation.getShareableUrl(CREATIVE_STUDIO_PATH);
  const studioOrigin = useMemo(() => new URL(base).origin, [base]);
  // Start on the linked manuscript instead of showing the last one first. Set
  // once: a new src would reload the studio.
  const [start] = useState(() => creativeSearch(parseCreativeLocation(navigation.searchParams, navigation.hash)));
  const send = useCallback(
    (location: CreativeLocation) => {
      if (answered.current) frame.current?.contentWindow?.postMessage(creativeOpen(location), studioOrigin);
    },
    [studioOrigin],
  );
  const place = useStudioAddress(shown, send);
  // A string, not the navigation object: that changes on every route change,
  // and the kept-alive studio must not be re-initialised by navigation.
  const multicaUrl = new URL(navigation.getShareableUrl("/")).origin;

  useEffect(() => {
    const openTarget = (target: CreativeNavigateTarget, newTab: boolean) => {
      let path: string;
      if (target.kind === "manuscript") path = creativePath(slug, target.location);
      else if (target.kind === "issue") path = paths.issueDetail(issueRouteRef({ id: target.id, identifier: target.id })) + target.hash;
      else path = paths.projectDetail(target.id) + target.hash;
      if (!newTab) navigation.push(path);
      else if (navigation.openInNewTab) navigation.openInNewTab(path);
      else window.open(navigation.getShareableUrl(path), "_blank", "noopener,noreferrer");
    };
    const onMessage = (event: MessageEvent) => {
      if (event.source !== frame.current?.contentWindow) return;
      const message = parseStudioMessage(event.data);
      if (!message) return;
      if (message.type === "ready") {
        answered.current = 0;
        setReadyCount((n) => n + 1);
      } else if (message.type === "navigate") openTarget(message.target, message.newTab);
      else if (message.type === "location") place.moved(message.location, message.replace);
    };
    window.addEventListener("message", onMessage);
    return () => window.removeEventListener("message", onMessage);
  }, [navigation, paths, slug, place]);

  // (Re)send identity once the studio listens, and whenever it changes. The
  // token only ever goes to the studio's own origin.
  useEffect(() => {
    if (!readyCount || !token.data) return;
    frame.current?.contentWindow?.postMessage(
      creativeInit({
        multicaUrl,
        token: token.data,
        theme: resolvedTheme === "dark" ? "dark" : "light",
        locale,
        location: place.start(),
      }),
      studioOrigin,
    );
    answered.current = readyCount;
  }, [readyCount, token.data, resolvedTheme, locale, multicaUrl, studioOrigin, place]);

  return (
    // visibility:hidden also takes the hidden studio out of focus order and
    // the accessibility tree, without unloading it.
    <div
      data-testid="creative-studio-host"
      aria-hidden={!shown}
      className={cn("absolute inset-0 flex min-h-0 flex-col bg-page-canvas", !shown && "pointer-events-none invisible")}
    >
      {token.isError && (
        <p role="alert" className="px-4 py-2 text-body text-destructive">
          {t(($) => $.rail.creative_token_failed)}
        </p>
      )}
      <iframe
        ref={frame}
        src={base + start}
        title={t(($) => $.rail.creative_full)}
        className="min-h-0 w-full flex-1 border-0"
      />
    </div>
  );
}
