"use client";

import {
  useChatSessionElicitations,
  useTaskElicitations,
  type ElicitationChoice,
  type TaskElicitation,
} from "@multica/core/agents";
import { ApiError } from "@multica/core/api";
import { useWorkspaceId } from "@multica/core/hooks";
import { Button } from "@multica/ui/components/ui/button";
import { ShieldCheck } from "@multica/ui/icons";
import { CHAT_COLUMN, CHAT_GUTTER } from "../../chat/components/chat-column";
import { useT } from "../../i18n";

interface ApprovalRequestsProps {
  chat?: boolean;
  onRetry?: () => void;
  error: unknown;
  items: TaskElicitation[] | undefined;
  pending: boolean;
  respondFailed: boolean;
  onRespond: (item: TaskElicitation, choice: ElicitationChoice) => void;
}

function ApprovalRequests({ chat, onRetry, error, items, pending, respondFailed, onRespond }: ApprovalRequestsProps) {
  const { t } = useT("agents");
  if (error) {
    // Older servers have no route; other viewers cannot approve this device.
    if (!chat && error instanceof ApiError && [403, 404].includes(error.status)) return null;
    if (onRetry) return (
      <div role="alert" className="flex items-center justify-between gap-2 rounded-lg border border-surface-border bg-surface px-4 py-2">
        <span className="text-caption text-destructive">{t(($) => $.approval.chat_load_error)}</span>
        <Button size="sm" variant="outline" onClick={onRetry}>{t(($) => $.page.try_again)}</Button>
      </div>
    );
    return <p role="alert" className="px-4 py-3 text-caption text-destructive">{t(($) => $.approval.load_error)}</p>;
  }
  if (!items?.length) return null;
  const labels: Record<ElicitationChoice, string> = {
    once: t(($) => $.approval.once),
    session: t(($) => $.approval.session),
    always: t(($) => $.approval.always),
    decline: t(($) => $.approval.decline),
    cancel: t(($) => $.approval.cancel),
  };
  return (
    <section aria-label={t(($) => $.approval.title)} className={chat ? "max-h-96 overflow-y-auto rounded-lg border border-surface-border bg-surface px-4 py-3" : "max-h-80 shrink-0 overflow-y-auto border-b bg-muted/20 px-4 py-3"}>
      <h3 className="flex items-center gap-2 text-body font-medium">{chat && <ShieldCheck aria-hidden="true" className="size-4 text-muted-foreground" />}{t(($) => $.approval.title)}</h3>
      {items.map((item) => {
        const { id, request } = item;
        const { serverName, ...details } = request;
        const choices: ElicitationChoice[] = ["once"];
        if (request._meta.persist.includes("session")) choices.push("session");
        if (request._meta.persist.includes("always")) choices.push("always");
        choices.push("decline");
        if (!chat) choices.push("cancel");
        const warning = request._meta.warningSubtitle || request._meta.subtitle;
        return (
          <div key={id} className="mt-3 space-y-2">
            <p className="whitespace-pre-wrap break-words text-body">{request.message}</p>
            <p className="break-all text-caption text-muted-foreground">{!chat && `${serverName} · `}{request._meta.origin ?? request._meta.tool_params?.app}</p>
            {warning && <p className="whitespace-pre-wrap text-caption">{warning}</p>}
            <div className="flex flex-wrap items-center gap-2">
              {choices.map((choice) => <Button key={choice} size="sm" className={chat && choice === "decline" ? "ms-auto" : undefined} variant={choice === "once" ? "default" : chat && choice === "decline" ? "ghost" : "outline"} disabled={pending} aria-busy={pending} onClick={() => onRespond(item, choice)}>{labels[choice]}</Button>)}
            </div>
            <details className={chat ? "mt-3 border-t border-surface-border pt-1 text-caption text-muted-foreground" : "text-caption text-muted-foreground"}>
              <summary className="cursor-pointer rounded-sm py-1 hover:text-foreground">{t(($) => $.approval.details)}</summary>
              <pre className="mt-1 max-h-28 overflow-auto whitespace-pre-wrap break-all rounded-md bg-muted p-2">{JSON.stringify(chat ? details : request, null, 2)}</pre>
            </details>
          </div>
        );
      })}
      {respondFailed && <p role="alert" className="mt-2 text-caption text-destructive">{t(($) => $.approval.response_error)}</p>}
    </section>
  );
}

export function TaskApprovalPanel({ taskId, active }: { taskId: string; active: boolean }) {
  const { query, respond } = useTaskElicitations(useWorkspaceId(), taskId, active);
  if (!active) return null;
  return (
    <ApprovalRequests
      error={query.error}
      items={query.data}
      pending={respond.isPending}
      respondFailed={respond.isError}
      onRespond={({ id }, choice) => respond.mutate({ id, choice })}
    />
  );
}

/**
 * A direct chat has no issue to carry an owner card, so its pending
 * application approvals are answered in the chat, across all of its runs.
 */
export function ChatApprovalPanel({ sessionId, latestTaskId }: { sessionId: string | null; latestTaskId: string | null }) {
  const { query, respond } = useChatSessionElicitations(useWorkspaceId(), sessionId, latestTaskId);
  if (!query.error && !query.data?.some((item) => item.task_id)) return null;
  return (
    <div className={`${CHAT_GUTTER} shrink-0 py-1`}>
      <div className={CHAT_COLUMN}>
        <ApprovalRequests
          chat
          onRetry={() => void query.refetch()}
          error={query.error}
          items={query.data?.filter((item) => item.task_id)}
          pending={respond.isPending}
          respondFailed={respond.isError}
          onRespond={({ id, task_id }, choice) => {
            if (task_id) respond.mutate({ taskId: task_id, id, choice });
          }}
        />
      </div>
    </div>
  );
}
