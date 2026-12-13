import type { Agent, ChatSession } from "../types";

type SessionRecencyInput = Pick<ChatSession, "agent_id" | "updated_at" | "last_message">;

/**
 * Resolves a chat session's latest activity timestamp in epoch milliseconds.
 * Prefers `last_message.created_at` over `updated_at`, matching `sortChatSessions`.
 */
function sessionActivityMs(session: Pick<ChatSession, "updated_at" | "last_message">): number {
  const lastMessageAt = session.last_message?.created_at;
  if (lastMessageAt) {
    const parsed = Date.parse(lastMessageAt);
    if (Number.isFinite(parsed)) return parsed;
  }
  return Date.parse(session.updated_at);
}

/**
 * Computes `agent_id -> latestActivityMs` across all provided sessions (active
 * and archived). Sessions with unparseable timestamps are ignored.
 */
export function buildAgentLastChatAt(
  sessions: readonly SessionRecencyInput[],
): Map<string, number> {
  const latestByAgent = new Map<string, number>();
  for (const session of sessions) {
    const ms = sessionActivityMs(session);
    if (!Number.isFinite(ms)) continue;
    const prev = latestByAgent.get(session.agent_id);
    if (prev === undefined || ms > prev) {
      latestByAgent.set(session.agent_id, ms);
    }
  }
  return latestByAgent;
}

function sortAgentsWithActivityMap<T extends Pick<Agent, "id">>(
  agents: readonly T[],
  latestByAgent: ReadonlyMap<string, number>,
): T[] {
  if (agents.length <= 1 || latestByAgent.size === 0) {
    return [...agents];
  }
  return agents
    .map((agent, index) => ({
      agent,
      index,
      activity: latestByAgent.get(agent.id),
    }))
    .sort((a, b) => {
      if (a.activity !== undefined && b.activity !== undefined) {
        if (b.activity !== a.activity) return b.activity - a.activity;
        return a.index - b.index;
      }
      if (a.activity !== undefined) return -1;
      if (b.activity !== undefined) return 1;
      return a.index - b.index;
    })
    .map(({ agent }) => agent);
}

/**
 * Returns a new agent list stably sorted so agents with chat history appear
 * first in descending order of latest chat activity, followed by agents with
 * no chat history in their original relative order.
 */
export function sortAgentsByRecentChat<T extends Pick<Agent, "id">>(
  agents: readonly T[],
  sessions: readonly SessionRecencyInput[],
): T[] {
  if (agents.length <= 1 || sessions.length === 0) {
    return [...agents];
  }
  const latestByAgent = buildAgentLastChatAt(sessions);
  return sortAgentsWithActivityMap(agents, latestByAgent);
}

/**
 * Splits agents into `mine` (`owner_id === userId`) and `others`, then stably
 * sorts each group independently by most recent chat activity (descending),
 * preserving original order for agents without chat history.
 */
export function groupAgentsByRecentChat<T extends Pick<Agent, "id" | "owner_id">>(
  agents: readonly T[],
  userId: string | undefined,
  sessions: readonly SessionRecencyInput[] = [],
): { mine: T[]; others: T[] } {
  const mine: T[] = [];
  const others: T[] = [];
  for (const agent of agents) {
    if (userId !== undefined && agent.owner_id === userId) {
      mine.push(agent);
    } else {
      others.push(agent);
    }
  }
  if (sessions.length === 0) {
    return { mine, others };
  }
  const latestByAgent = buildAgentLastChatAt(sessions);
  return {
    mine: sortAgentsWithActivityMap(mine, latestByAgent),
    others: sortAgentsWithActivityMap(others, latestByAgent),
  };
}
