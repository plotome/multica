import { WorkspaceSlugProvider } from "@multica/core/paths";
import { beforeEach, expect, it, vi } from "vitest";
import { fireEvent, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { setCurrentWorkspace } from "@multica/core/platform";
import { api } from "@multica/core/api";
import { resetAllRegisteredDrafts } from "@multica/core/drafts";
import { chatKeys } from "@multica/core/chat/queries";
import { renderWithI18n } from "../../test/i18n";
import { useChatQuote } from "./chat-quote";
import { ChatQuestion } from "./chat-question";
import { PendingChatQuestions } from "./pending-chat-questions";

vi.mock("@multica/core/api", async (original) => ({
  ...(await original<typeof import("@multica/core/api")>()),
  api: { listChatMessagesPage: vi.fn(), listPendingChatQuestions: vi.fn(), respondChatQuestion: vi.fn() },
}));
vi.mock("@multica/core/hooks", () => ({ useWorkspaceId: () => "ws" }));
const push = vi.fn();
vi.mock("../../navigation", () => ({ useNavigation: () => ({ push }) }));
vi.mock("@multica/core/workspace/hooks", () => ({ useActorName: () => ({ getActorName: () => "Kit" }) }));
vi.mock("../../common/actor-avatar", () => ({ ActorAvatar: () => null }));
vi.mock("../../editor", () => ({ ReadonlyContent: ({ content }: { content: string }) => <div>{content}</div> }));

const question = { questions: [{
  id: "export", type: "single" as const, title: "Which format?", allow_other: true,
  options: [{ id: "a", label: "PDF", recommended: true }, { id: "b", label: "CSV" }],
}] };

beforeEach(() => {
  vi.restoreAllMocks();
  vi.clearAllMocks();
  setCurrentWorkspace("lab", "ws");
  resetAllRegisteredDrafts();
});

it("routes to the exact private message and removes it from the saved view on answer", async () => {
  const qc = new QueryClient();
  const list = vi.spyOn(api, "listPendingChatQuestions").mockResolvedValueOnce([
    { id: "msg", chat_session_id: "room", agent_id: "agent", title: "Reports", prompt: "Which format?" },
  ]).mockResolvedValue([]);
  const respond = vi.spyOn(api, "respondChatQuestion").mockResolvedValue();
  renderWithI18n(<QueryClientProvider client={qc}>
    <WorkspaceSlugProvider slug="lab"><PendingChatQuestions workspaceId="ws" /></WorkspaceSlugProvider>
    <ChatQuestion id="msg" sessionId="room" agentId="agent" card={{ question, status: "open" }} />
  </QueryClientProvider>);
  fireEvent.click(await screen.findByRole("button", { name: /Reports/ }));
  expect(list).toHaveBeenCalledWith({ workspaceId: "ws" });
  expect(push).toHaveBeenCalledWith("/lab/chat?session=room&message=msg");
  fireEvent.click(screen.getByRole("radio", { name: /CSV/ }));
  fireEvent.click(screen.getByTestId("agent-question-submit"));
  await waitFor(() => expect(list).toHaveBeenCalledTimes(2));
  expect(respond).toHaveBeenCalledWith("room", "msg", {
    action: "answer", answers: [{ question_id: "export", option_ids: ["b"] }],
  });
  expect(qc.getQueryData(chatKeys.questions("ws"))).toEqual([]);
  await waitFor(() => expect(screen.queryByText("Reports")).toBeNull());
});

it("dismisses without an answer and renders settled cards on reload", async () => {
  const respond = vi.spyOn(api, "respondChatQuestion").mockResolvedValue();
  renderWithI18n(<QueryClientProvider client={new QueryClient()}>
    <ChatQuestion id="msg" sessionId="room" agentId="agent" card={{ question, status: "open" }} />
    <ChatQuestion id="old" sessionId="room" agentId="agent" card={{ question, status: "answered",
      answer: { question_comment_id: "old", answers: [{ question_id: "export", option_ids: ["a"] }] } }} />
  </QueryClientProvider>);
  expect(screen.getByTestId("agent-question-answered")).toBeTruthy();
  fireEvent.click(screen.getByTestId("agent-question-dismiss"));
  await waitFor(() => expect(respond).toHaveBeenCalledWith("room", "msg", { action: "dismiss" }));
});

it("refreshes a short cached transcript before revealing a new question from another device", async () => {
  const client = new QueryClient();
  client.setQueryData(chatKeys.messagesPage("room"), { pages: [{ messages: [], limit: 50, has_more: false }], pageParams: [null] });
  const reveal = vi.fn(() => true);
  const fetchNextPage = vi.fn();
  const page = vi.spyOn(api, "listChatMessagesPage").mockResolvedValue({
    messages: [{ id: "late", chat_session_id: "room", role: "assistant", content: "PDF?", task_id: null, created_at: "" }],
    limit: 50, has_more: false, next_cursor: null,
  });
  function Target() {
    useChatQuote({
      enabled: false, canQuote: false, agentName: "Kit", sessionId: "room", targetMessageId: "late",
      messagePages: { pages: [{ messages: [], limit: 50, has_more: false, next_cursor: null }], hasNextPage: false, fetchNextPage },
      revealRef: { current: reveal }, inputRef: { current: null },
    });
    return null;
  }
  renderWithI18n(<QueryClientProvider client={client}><Target /></QueryClientProvider>);
  await waitFor(() => expect(reveal).toHaveBeenCalledWith("late"));
  expect(page).toHaveBeenCalledTimes(1);
  expect(fetchNextPage).not.toHaveBeenCalled();
});

it("reports a failed pending query and retries without treating it as an empty list", async () => {
  const qc = new QueryClient();
  const list = vi.spyOn(api, "listPendingChatQuestions").mockRejectedValueOnce(new Error("unavailable"))
    .mockResolvedValueOnce([{ id: "m", chat_session_id: "s", agent_id: "a", title: "Reports", prompt: "Which format?" }]);
  renderWithI18n(<QueryClientProvider client={qc}>
    <WorkspaceSlugProvider slug="lab"><PendingChatQuestions workspaceId="ws" /></WorkspaceSlugProvider>
  </QueryClientProvider>);
  expect((await screen.findByRole("alert")).textContent).toContain("pending chat questions");
  fireEvent.click(screen.getByRole("button", { name: "Retry" }));
  expect(await screen.findByRole("button", { name: /Reports/ })).toBeTruthy();
  expect(list).toHaveBeenCalledTimes(2);
  expect(screen.queryByRole("alert")).toBeNull();
});
