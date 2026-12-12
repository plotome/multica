"use client";

import { useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { cn } from "@multica/ui/lib/utils";
import { useQuery } from "@tanstack/react-query";
import { api } from "@multica/core/api";
import { issueRouteRef, useWorkspacePaths } from "@multica/core/paths";
import { useTheme } from "@multica/ui/components/common/theme-provider";
import { useLocale, useT } from "../i18n";
import { useNavigation } from "../navigation";
import { CREATIVE_STUDIO_PATH, creativeInit, parseStudioMessage } from "./bridge";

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

function StudioFrame({ shown }: { shown: boolean }) {
  const { t } = useT("layout");
  const locale = useLocale();
  const { resolvedTheme } = useTheme();
  const navigation = useNavigation();
  const paths = useWorkspacePaths();
  const frame = useRef<HTMLIFrameElement>(null);
  // Bumped on every `ready`, so a studio that reloads gets init again.
  const [readyCount, setReadyCount] = useState(0);
  const token = useStudioToken();

  // The studio is served beside the web app; on desktop that is the app URL,
  // not the renderer's file:// origin.
  const src = navigation.getShareableUrl(CREATIVE_STUDIO_PATH);
  const studioOrigin = useMemo(() => new URL(src).origin, [src]);
  // A string, not the navigation object: that changes on every route change,
  // and the kept-alive studio must not be re-initialised by navigation.
  const multicaUrl = new URL(navigation.getShareableUrl("/")).origin;

  useEffect(() => {
    const onMessage = (event: MessageEvent) => {
      if (event.source !== frame.current?.contentWindow) return;
      const message = parseStudioMessage(event.data);
      if (!message) return;
      if (message.type === "ready") setReadyCount((n) => n + 1);
      else if (message.type === "navigate") {
        const { kind, id } = message.target;
        navigation.push(kind === "issue" ? paths.issueDetail(issueRouteRef({ id, identifier: id })) : paths.projectDetail(id));
      }
    };
    window.addEventListener("message", onMessage);
    return () => window.removeEventListener("message", onMessage);
  }, [navigation, paths]);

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
      }),
      studioOrigin,
    );
  }, [readyCount, token.data, resolvedTheme, locale, multicaUrl, studioOrigin]);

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
        src={src}
        title={t(($) => $.rail.creative_full)}
        className="min-h-0 w-full flex-1 border-0"
      />
    </div>
  );
}
