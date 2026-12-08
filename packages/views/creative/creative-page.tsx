"use client";

import { useEffect, useMemo, useRef, useState } from "react";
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

export function CreativePage() {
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
        multicaUrl: new URL(navigation.getShareableUrl("/")).origin,
        token: token.data,
        theme: resolvedTheme === "dark" ? "dark" : "light",
        locale,
      }),
      studioOrigin,
    );
  }, [readyCount, token.data, resolvedTheme, locale, navigation, studioOrigin]);

  return (
    <div className="flex h-full min-h-0 flex-1 flex-col">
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
