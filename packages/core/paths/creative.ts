/**
 * Address of the creative studio page. `/{slug}/creative` alone opens the
 * studio where it was; `?topic=…&file=…[&mode=edit][#heading]` names what is
 * open in it, so links, tabs and back/forward can tell manuscripts apart.
 */
export interface CreativeLocation {
  topic: string;
  /** Path inside the topic; null shows the topic itself. */
  file: string | null;
  mode: "read" | "edit";
  /** Heading anchor with its leading `#`, or "". */
  hash: string;
}

/** What a studio address names, or null when it names no topic. */
export function parseCreativeLocation(
  query: URLSearchParams,
  hash = "",
): CreativeLocation | null {
  const topic = query.get("topic");
  if (!topic) return null;
  return {
    topic,
    file: query.get("file") || null,
    mode: query.get("mode") === "edit" ? "edit" : "read",
    hash: hash.length > 1 ? hash : "",
  };
}

/** `?topic=…` and hash for a location; "" for none. */
export function creativeSearch(location: CreativeLocation | null): string {
  if (!location) return "";
  const query = new URLSearchParams({ topic: location.topic });
  if (location.file) query.set("file", location.file);
  if (location.mode === "edit") query.set("mode", "edit");
  return `?${query}${location.hash}`;
}

/** Path of the creative studio page inside a workspace. */
export function creativePath(slug: string, location: CreativeLocation | null = null): string {
  return `/${encodeURIComponent(slug)}/creative${creativeSearch(location)}`;
}
