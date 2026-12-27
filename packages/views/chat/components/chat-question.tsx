"use client";

import { useEffect } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { api } from "@multica/core/api";
import { chatKeys } from "@multica/core/chat/queries";
import { useWorkspaceId } from "@multica/core/hooks";
import { questionDraftKey, useQuestionDraftStore } from "@multica/core/issues/stores/question-draft-store";
import type { ChatMessage } from "@multica/core/types";
import { ReadonlyContent } from "../../editor";
import { DismissedQuestion, QuestionForm, QuestionSummary } from "../../issues/components/agent-question-card";

export function ChatQuestion({ sessionId, id, agentId, card }: {
  sessionId: string;
  id: string;
  agentId: string;
  card: NonNullable<ChatMessage["question_card"]>;
}) {
  const qc = useQueryClient();
  const wsId = useWorkspaceId();
  const draftKey = questionDraftKey(`chat:${sessionId}`, id);
  const { question, answer, status } = card;
  const mutation = useMutation({
    mutationFn: (decision: Parameters<typeof api.respondChatQuestion>[2]) =>
      api.respondChatQuestion(sessionId, id, decision),
    onSettled: async () => {
      // A timeout may also mean the server committed before we disconnected.
      await Promise.all([
        chatKeys.messages(sessionId), chatKeys.messagesPage(sessionId),
        chatKeys.pendingTask(sessionId), chatKeys.questions(wsId),
      ].map((queryKey) => qc.invalidateQueries({ queryKey })));
    },
  });
  useEffect(() => {
    if (status !== "open") useQuestionDraftStore.getState().clearCard(draftKey);
  }, [status, draftKey]);

  return (
    <div className="min-w-0 space-y-2" data-chat-question={id}>
      {question.text && <ReadonlyContent content={question.text} />}
      {status === "dismissed" ? <DismissedQuestion question={question} />
        : status === "answered" ? <QuestionSummary question={question} answers={answer?.answers} note={answer?.note} />
        : <QuestionForm
            key={draftKey}
            draftKey={draftKey}
            entry={{ id, actor_id: agentId, actor_type: "agent" }}
            question={question}
            request={mutation.isPending ? mutation.variables.action : null}
            onAnswer={async ({ answers, note }) => {
              await mutation.mutateAsync({ action: "answer", answers, note });
              return undefined;
            }}
            onDismiss={() => mutation.mutateAsync({ action: "dismiss" })}
          />}
    </div>
  );
}
