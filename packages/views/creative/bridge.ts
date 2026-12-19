/**
 * creative-bridge/v1, shell side: the page that hosts the creative studio in an
 * iframe and hands it the signed-in identity.
 *
 * Shell → studio  `init` {multicaUrl, token, theme, locale, location}, sent
 *                 after the studio's `ready` and again whenever one of the
 *                 first four changes; `open` {location} when the page's
 *                 address names another manuscript.
 * Studio → shell  `ready`; `navigate` {target: issue | project | manuscript,
 *                 newTab?}; `title`; `location` {location, replace} when the
 *                 author moved inside the studio.
 *
 * `location` in `init`, null when the address names no manuscript, tells the
 * studio that the page's address is the only history. A studio that predates
 * it ignores the field and `open`, and keeps its own history.
 *
 * The studio's own half validates the protocol version and shows an upgrade
 * prompt when it does not match, so this shell stays free of studio logic and
 * only changes when the protocol version does.
 */
import { parseCreativeLocation, type CreativeLocation } from "@multica/core/paths";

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
  /** Read by the studio on the first `init` after its `ready`. */
  location: CreativeLocation | null;
}

export type CreativeNavigateTarget =
  | { kind: "issue" | "project"; id: string; hash: string }
  | { kind: "manuscript"; location: CreativeLocation };

export type CreativeStudioMessage =
  | { type: "ready" }
  | { type: "navigate"; target: CreativeNavigateTarget; newTab: boolean }
  | { type: "location"; location: CreativeLocation; replace: boolean }
  | { type: "title"; title: string };

export function creativeInit(fields: Omit<CreativeInit, "protocol" | "type">): CreativeInit {
  return { protocol: CREATIVE_BRIDGE_PROTOCOL, type: "init", ...fields };
}

export function creativeOpen(location: CreativeLocation) {
  return { protocol: CREATIVE_BRIDGE_PROTOCOL, type: "open", location } as const;
}

const hashOf = (value: unknown) => (typeof value === "string" && value.startsWith("#") ? value : "");

function locationOf(value: unknown): CreativeLocation | null {
  if (!value || typeof value !== "object") return null;
  const { topic, file, mode, hash } = value as Record<string, unknown>;
  const query = new URLSearchParams();
  for (const [key, field] of Object.entries({ topic, file, mode })) {
    if (typeof field === "string") query.set(key, field);
  }
  return parseCreativeLocation(query, hashOf(hash));
}

/** A studio message this shell understands, or null for anything else. */
export function parseStudioMessage(data: unknown): CreativeStudioMessage | null {
  if (!data || typeof data !== "object") return null;
  const message = data as Record<string, unknown>;
  if (message.protocol !== CREATIVE_BRIDGE_PROTOCOL) return null;
  if (message.type === "ready") return { type: "ready" };
  if (message.type === "title" && typeof message.title === "string") return { type: "title", title: message.title };
  if (message.type === "location") {
    const location = locationOf(message.location);
    return location && { type: "location", location, replace: message.replace === true };
  }
  if (message.type === "navigate" && message.target && typeof message.target === "object") {
    const { kind, id, hash, location } = message.target as Record<string, unknown>;
    const newTab = message.newTab === true;
    if ((kind === "issue" || kind === "project") && typeof id === "string" && id) {
      return { type: "navigate", target: { kind, id, hash: hashOf(hash) }, newTab };
    }
    const manuscript = kind === "manuscript" ? locationOf(location) : null;
    if (manuscript) return { type: "navigate", target: { kind: "manuscript", location: manuscript }, newTab };
  }
  return null;
}
