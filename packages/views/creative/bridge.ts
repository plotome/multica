/**
 * creative-bridge/v1, shell side: the page that hosts the creative studio in an
 * iframe and hands it the signed-in identity.
 *
 * Shell → studio  `init` {multicaUrl, token, theme, locale}, sent after the
 *                 studio's `ready` and again whenever one of them changes.
 * Studio → shell  `ready`; `navigate` {target: issue | project}; `title`.
 *
 * The studio's own half validates the protocol version and shows an upgrade
 * prompt when it does not match, so this shell stays free of studio logic and
 * only changes when the protocol version does.
 */
export const CREATIVE_BRIDGE_PROTOCOL = "creative-bridge/v1";

/** Same-origin path the studio is served under, next to the web app. */
export const CREATIVE_STUDIO_PATH = "/creative/";

export type CreativeTheme = "light" | "dark";

export interface CreativeInit {
  protocol: typeof CREATIVE_BRIDGE_PROTOCOL;
  type: "init";
  multicaUrl: string;
  token: string;
  theme: CreativeTheme;
  locale: string;
}

export type CreativeStudioMessage =
  | { type: "ready" }
  | { type: "navigate"; target: { kind: "issue" | "project"; id: string } }
  | { type: "title"; title: string };

export function creativeInit(fields: Omit<CreativeInit, "protocol" | "type">): CreativeInit {
  return { protocol: CREATIVE_BRIDGE_PROTOCOL, type: "init", ...fields };
}

/** A studio message this shell understands, or null for anything else. */
export function parseStudioMessage(data: unknown): CreativeStudioMessage | null {
  if (!data || typeof data !== "object") return null;
  const message = data as Record<string, unknown>;
  if (message.protocol !== CREATIVE_BRIDGE_PROTOCOL) return null;
  if (message.type === "ready") return { type: "ready" };
  if (message.type === "title" && typeof message.title === "string") return { type: "title", title: message.title };
  if (message.type === "navigate" && message.target && typeof message.target === "object") {
    const { kind, id } = message.target as Record<string, unknown>;
    if ((kind === "issue" || kind === "project") && typeof id === "string" && id) return { type: "navigate", target: { kind, id } };
  }
  return null;
}
