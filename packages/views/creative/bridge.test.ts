// @vitest-environment node
import { describe, expect, it } from "vitest";
import { CREATIVE_BRIDGE_PROTOCOL, creativeInit, parseStudioMessage } from "./bridge";

const P = CREATIVE_BRIDGE_PROTOCOL;

describe("creative bridge", () => {
  it("builds a v1 init", () => {
    expect(creativeInit({ multicaUrl: "https://m.example", token: "t", theme: "dark", locale: "en", location: null })).toEqual({
      protocol: P, type: "init", multicaUrl: "https://m.example", token: "t", theme: "dark", locale: "en", location: null,
    });
  });

  it("parses the studio's messages", () => {
    expect(parseStudioMessage({ protocol: P, type: "ready" })).toEqual({ type: "ready" });
    expect(parseStudioMessage({ protocol: P, type: "title", title: "Draft" })).toEqual({ type: "title", title: "Draft" });
    expect(parseStudioMessage({ protocol: P, type: "navigate", target: { kind: "issue", id: "MUL-1" } })).toEqual({
      type: "navigate", target: { kind: "issue", id: "MUL-1", hash: "" }, newTab: false,
    });
    expect(parseStudioMessage({ protocol: P, type: "navigate", target: { kind: "project", id: "p1" } })).toEqual({
      type: "navigate", target: { kind: "project", id: "p1", hash: "" }, newTab: false,
    });
    const location = { topic: "video", file: "a.md", mode: "edit", hash: "#intro" };
    expect(parseStudioMessage({ protocol: P, type: "location", location, replace: true })).toEqual({ type: "location", location, replace: true });
    expect(parseStudioMessage({ protocol: P, type: "location", location: { topic: "video", file: null } })).toEqual({
      type: "location", location: { topic: "video", file: null, mode: "read", hash: "" }, replace: false,
    });
    expect(parseStudioMessage({ protocol: P, type: "navigate", target: { kind: "manuscript", location }, newTab: true })).toEqual({
      type: "navigate", target: { kind: "manuscript", location }, newTab: true,
    });
  });

  it("ignores other traffic, other versions and malformed messages", () => {
    for (const data of [
      null, "ready", { type: "ready" }, { protocol: "creative-bridge/v2", type: "ready" },
      { protocol: P, type: "init" }, { protocol: P, type: "navigate", target: { kind: "user", id: "u" } },
      { protocol: P, type: "navigate", target: { kind: "issue", id: "" } }, { protocol: P, type: "title", title: 3 },
      { protocol: P, type: "location", location: { file: "a.md" } }, { protocol: P, type: "navigate", target: { kind: "manuscript" } },
    ]) expect(parseStudioMessage(data)).toBeNull();
  });
});
