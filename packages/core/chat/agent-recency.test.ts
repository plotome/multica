// @vitest-environment node
import { describe, expect, it } from "vitest";
import type { Agent, ChatSession } from "../types";
import {
  buildAgentLastChatAt,
  groupAgentsByRecentChat,
  sortAgentsByRecentChat,
} from "./agent-recency";

function makeAgent(
  id: string,
  ownerId: string | null = "user-1",
): Pick<Agent, "id" | "owner_id"> {
  return { id, owner_id: ownerId };
}

function makeSession(
  overrides: Partial<ChatSession> & Pick<ChatSession, "id" | "agent_id">,
): ChatSession {
  return {
    workspace_id: "ws-1",
    creator_id: "user-1",
    title: "Chat",
    status: "active",
    has_unread: false,
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-01T00:00:00Z",
    ...overrides,
  };
}

describe("buildAgentLastChatAt", () => {
  it("picks the latest activity timestamp across multiple active and archived sessions per agent", () => {
    const sessions = [
      makeSession({
        id: "s-1",
        agent_id: "agent-a",
        updated_at: "2026-06-01T00:00:00Z",
        last_message: {
          content: "older",
          role: "user",
          created_at: "2026-06-01T10:00:00Z",
        },
      }),
      makeSession({
        id: "s-2",
        agent_id: "agent-a",
        status: "archived",
        updated_at: "2026-06-02T00:00:00Z",
        last_message: {
          content: "newest archived",
          role: "assistant",
          created_at: "2026-06-03T12:00:00Z",
        },
      }),
      makeSession({
        id: "s-3",
        agent_id: "agent-b",
        updated_at: "2026-06-02T08:00:00Z",
      }),
      makeSession({
        id: "s-4",
        agent_id: "agent-c",
        updated_at: "not-a-date",
      }),
    ];

    const map = buildAgentLastChatAt(sessions);

    expect(map.get("agent-a")).toBe(Date.parse("2026-06-03T12:00:00Z"));
    expect(map.get("agent-b")).toBe(Date.parse("2026-06-02T08:00:00Z"));
    expect(map.has("agent-c")).toBe(false);
  });

  it("falls back to updated_at when last_message is absent", () => {
    const sessions = [
      makeSession({
        id: "s-1",
        agent_id: "agent-a",
        updated_at: "2026-06-05T09:30:00Z",
      }),
    ];

    expect(buildAgentLastChatAt(sessions).get("agent-a")).toBe(
      Date.parse("2026-06-05T09:30:00Z"),
    );
  });
});

describe("sortAgentsByRecentChat", () => {
  it("orders chatted agents by most recent activity descending and keeps never-chatted agents in original order", () => {
    const agents = [
      makeAgent("never-1"),
      makeAgent("older"),
      makeAgent("never-2"),
      makeAgent("newest"),
      makeAgent("middle"),
      makeAgent("never-3"),
    ];
    const sessions = [
      makeSession({
        id: "s-older",
        agent_id: "older",
        updated_at: "2026-06-01T00:00:00Z",
      }),
      makeSession({
        id: "s-middle-old",
        agent_id: "middle",
        updated_at: "2026-06-01T00:00:00Z",
      }),
      makeSession({
        id: "s-middle-new",
        agent_id: "middle",
        status: "archived",
        updated_at: "2026-06-01T00:00:00Z",
        last_message: {
          content: "hi",
          role: "assistant",
          created_at: "2026-06-02T00:00:00Z",
        },
      }),
      makeSession({
        id: "s-newest",
        agent_id: "newest",
        updated_at: "2026-06-03T00:00:00Z",
      }),
    ];

    const snapshot = agents.map((a) => a.id);
    const sorted = sortAgentsByRecentChat(agents, sessions);

    expect(sorted.map((a) => a.id)).toEqual([
      "newest",
      "middle",
      "older",
      "never-1",
      "never-2",
      "never-3",
    ]);
    // Input array is not mutated.
    expect(agents.map((a) => a.id)).toEqual(snapshot);
  });

  it("preserves original order when agents have equal latest activity timestamps", () => {
    const agents = [makeAgent("first"), makeAgent("second"), makeAgent("third")];
    const sessions = [
      makeSession({ id: "s-2", agent_id: "second", updated_at: "2026-06-01T00:00:00Z" }),
      makeSession({ id: "s-1", agent_id: "first", updated_at: "2026-06-01T00:00:00Z" }),
    ];

    expect(sortAgentsByRecentChat(agents, sessions).map((a) => a.id)).toEqual([
      "first",
      "second",
      "third",
    ]);
  });
});

describe("groupAgentsByRecentChat", () => {
  it("sorts My agents and Others independently by recent chat activity", () => {
    const agents = [
      makeAgent("mine-never", "user-1"),
      makeAgent("mine-older", "user-1"),
      makeAgent("mine-newest", "user-1"),
      makeAgent("other-never", "user-2"),
      makeAgent("other-older", "user-2"),
      makeAgent("other-newest", "user-2"),
    ];
    const sessions = [
      makeSession({ id: "s-1", agent_id: "mine-older", updated_at: "2026-06-01T00:00:00Z" }),
      makeSession({ id: "s-2", agent_id: "mine-newest", updated_at: "2026-06-03T00:00:00Z" }),
      // Even though other-newest is more recent than every "mine" agent, it stays in Others.
      makeSession({ id: "s-3", agent_id: "other-older", updated_at: "2026-06-02T00:00:00Z" }),
      makeSession({ id: "s-4", agent_id: "other-newest", updated_at: "2026-06-10T00:00:00Z" }),
    ];

    const grouped = groupAgentsByRecentChat(agents, "user-1", sessions);

    expect(grouped.mine.map((a) => a.id)).toEqual([
      "mine-newest",
      "mine-older",
      "mine-never",
    ]);
    expect(grouped.others.map((a) => a.id)).toEqual([
      "other-newest",
      "other-older",
      "other-never",
    ]);
  });

  it("places all agents in others when userId is undefined while still sorting by recency", () => {
    const agents = [makeAgent("a", null), makeAgent("b", "user-1")];
    const sessions = [
      makeSession({ id: "s-b", agent_id: "b", updated_at: "2026-06-05T00:00:00Z" }),
    ];

    const grouped = groupAgentsByRecentChat(agents, undefined, sessions);

    expect(grouped.mine).toEqual([]);
    expect(grouped.others.map((a) => a.id)).toEqual(["b", "a"]);
  });
});
