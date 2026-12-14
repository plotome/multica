// @vitest-environment node
import { describe, expect, it } from "vitest";
import type { Agent, ChatSession } from "@multica/core/types";
import { sortAgentsByRecentChat } from "@multica/core/chat/agent-recency";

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

describe("mobile chat agent picker recency ordering", () => {
  it("orders recently chatted agents first while preserving original order for unchatted agents", () => {
    const agents = [
      { id: "agent-1", name: "Alpha" },
      { id: "agent-2", name: "Beta" },
      { id: "agent-3", name: "Gamma" },
      { id: "agent-4", name: "Delta" },
    ] as Agent[];

    const sessions = [
      makeSession({
        id: "s-1",
        agent_id: "agent-3",
        updated_at: "2026-11-01T00:00:00Z",
        last_message: {
          content: "latest",
          role: "assistant",
          created_at: "2026-11-03T12:00:00Z",
        },
      }),
      makeSession({
        id: "s-2",
        agent_id: "agent-2",
        updated_at: "2026-11-02T08:00:00Z",
      }),
    ];

    expect(sortAgentsByRecentChat(agents, sessions).map((a) => a.id)).toEqual([
      "agent-3",
      "agent-2",
      "agent-1",
      "agent-4",
    ]);
  });
});
