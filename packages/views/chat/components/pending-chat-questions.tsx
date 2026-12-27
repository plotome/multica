"use client";

import { useQuery } from "@tanstack/react-query";
import { api } from "@multica/core/api";
import { chatKeys } from "@multica/core/chat/queries";
import { useWorkspacePaths } from "@multica/core/paths";
import { MessageSquare } from "@multica/ui/icons";
import { Button } from "@multica/ui/components/ui/button";
import { useNavigation } from "../../navigation";
import { useT } from "../../i18n";

// This list is personal. Never persist its contents in a view definition.
export function PendingChatQuestions({ workspaceId }: { workspaceId: string }) {
  const paths = useWorkspacePaths();
  const { push } = useNavigation();
  const { t } = useT("chat");
  const { data } = useQuery({
    queryKey: chatKeys.questions(workspaceId),
    queryFn: () => api.listPendingChatQuestions({ workspaceId }),
    staleTime: 0,
    refetchOnReconnect: "always",
    refetchOnWindowFocus: "always",
  });
  if (!data?.length) return null;
  return (
    <section className="max-h-48 shrink-0 overflow-y-auto border-b px-3 py-2">
      <h2 className="flex items-center gap-2 px-2 pb-1 text-xs font-medium text-muted-foreground">
        <MessageSquare className="size-3.5" />{t(($) => $.page.title)} · {data.length}
      </h2>
      {data.map(({ id, chat_session_id, title, prompt }) => (
        <Button key={id} variant="ghost" size="sm" className="flex w-full justify-start gap-3"
          onClick={() => push(`${paths.chatSession(chat_session_id)}&message=${encodeURIComponent(id)}`)}>
          <span className="truncate">{prompt}</span>
          <span className="ml-auto max-w-1/3 truncate text-xs text-muted-foreground">{title}</span>
        </Button>
      ))}
    </section>
  );
}
