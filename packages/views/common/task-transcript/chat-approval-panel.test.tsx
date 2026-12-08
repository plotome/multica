import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { api } from "@multica/core/api";
import { renderWithI18n } from "../../test/i18n";
import { ChatApprovalPanel } from "./task-approval-panel";
vi.mock("@multica/core/hooks", () => ({ useWorkspaceId: () => "workspace" }));
vi.mock("@multica/core/api", async (original) => ({ ...await original<typeof import("@multica/core/api")>(), api: { listChatSessionElicitations: vi.fn(), respondTaskElicitation: vi.fn() } }));
const request = { threadId: "thread", turnId: "turn", serverName: "lcu", message: "Allow Computer Use to use Finder?", _meta: { tool_params: { app: "com.apple.finder" }, persist: ["session"] } };
const pendingOnOlderRun = { id: "017fa8d2-51b5-4337-a440-1d024349c105", task_id: "017fa8d2-51b5-4337-a440-1d024349c106", status: "pending" as const, request };
function renderPanel(latestTaskId: string | null) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = (id: string | null) => <QueryClientProvider client={client}><ChatApprovalPanel sessionId="session" latestTaskId={id} /></QueryClientProvider>;
  const result = renderWithI18n(view(latestTaskId));
  return { rerender: (id: string | null) => result.rerender(view(id)) };
}
beforeEach(() => {
  vi.mocked(api.listChatSessionElicitations).mockReset().mockResolvedValue([pendingOnOlderRun]);
  vi.mocked(api.respondTaskElicitation).mockReset().mockResolvedValue();
});
describe("direct chat approval panel", () => {
  // MYA-2806 regression: the owner's follow-up message made a newer run the
  // latest reply, and a panel bound to that run showed nothing.
  it("keeps a request from an earlier run answerable and responds on its own run", async () => {
    renderPanel("newer-run");
    expect(await screen.findByText("Allow Computer Use to use Finder?")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Allow once" }));
    await waitFor(() => expect(api.respondTaskElicitation).toHaveBeenCalledWith(pendingOnOlderRun.task_id, pendingOnOlderRun.id, "once"));
  });
  it("shows the target and one refusal action", async () => {
    renderPanel("run");
    expect(await screen.findByText("com.apple.finder")).toBeVisible();
    expect(screen.queryByText(/lcu/)).toBeNull();
    expect(screen.getByRole("button", { name: "Decline" })).toBeVisible();
    expect(screen.queryByRole("button", { name: "Cancel request" })).toBeNull();
  });
  it("announces failures loading the session", async () => {
    vi.mocked(api.listChatSessionElicitations).mockRejectedValueOnce(new Error("offline"));
    renderPanel("run");
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load application approvals");
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    expect(await screen.findByRole("button", { name: "Allow once" })).toBeVisible();
  });
  it("re-reads when a newer reply lands instead of polling", async () => {
    const { rerender } = renderPanel("run-1");
    await screen.findByText("Allow Computer Use to use Finder?");
    expect(api.listChatSessionElicitations).toHaveBeenCalledTimes(1);
    rerender("run-2");
    await waitFor(() => expect(api.listChatSessionElicitations).toHaveBeenCalledTimes(2));
  });
});
