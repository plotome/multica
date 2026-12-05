import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, ApiError } from "../api";
import type { ElicitationChoice } from "./elicitation-schema";

export const taskElicitationKey = (wsId: string, taskId: string) =>
  ["workspaces", wsId, "task-elicitations", taskId] as const;

// Deferred requests remain actionable after a run finishes.
const taskInputPollInterval = 5000;
export function useTaskElicitations(wsId: string, taskId: string, active: boolean) {
  const queryClient = useQueryClient();
  const queryKey = taskElicitationKey(wsId, taskId);
  const query = useQuery({
    queryKey,
    queryFn: () => api.listTaskElicitations(taskId),
    enabled: active && !!wsId && !!taskId,
    refetchInterval: (state) => state.state.error instanceof ApiError && [403, 404].includes(state.state.error.status) ? false : taskInputPollInterval,
    retry: false,
  });
  const respond = useMutation({
    mutationFn: ({ id, choice }: { id: string; choice: ElicitationChoice }) => api.respondTaskElicitation(taskId, id, choice),
    onSettled: () => queryClient.invalidateQueries({ queryKey }),
  });
  return { query, respond };
}

export const chatSessionElicitationKey = (wsId: string, sessionId: string, latestTaskId: string | null) =>
  ["workspaces", wsId, "chat-session-elicitations", sessionId, latestTaskId] as const;

// Requests are only created while a run is active, so a direct chat reads them
// again when a newer reply lands (`latestTaskId` changes) instead of polling.
export function useChatSessionElicitations(wsId: string, sessionId: string | null, latestTaskId: string | null) {
  const queryClient = useQueryClient();
  const queryKey = chatSessionElicitationKey(wsId, sessionId ?? "", latestTaskId);
  const query = useQuery({
    queryKey,
    queryFn: () => api.listChatSessionElicitations(sessionId ?? ""),
    enabled: !!wsId && !!sessionId,
    retry: false,
  });
  const respond = useMutation({
    mutationFn: ({ taskId, id, choice }: { taskId: string; id: string; choice: ElicitationChoice }) =>
      api.respondTaskElicitation(taskId, id, choice),
    onSettled: () => queryClient.invalidateQueries({ queryKey }),
  });
  return { query, respond };
}
