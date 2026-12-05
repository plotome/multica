import type { ChatMessage } from "@multica/core/types";

/** Task of the newest persisted assistant reply, or null before the first one. */
export function latestAssistantTaskId(messages: readonly ChatMessage[]): string | null {
  for (let i = messages.length - 1; i >= 0; i--) {
    const m = messages[i];
    if (m?.role === "assistant" && m.task_id) return m.task_id;
  }
  return null;
}
