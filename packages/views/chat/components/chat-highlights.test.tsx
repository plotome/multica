import { fireEvent, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, expect, it, vi } from "vitest";
import { renderWithI18n } from "../../test/i18n";
import { captureCommentSelection } from "../../issues/components/comment-annotation-selection";
import { HighlightActions, HighlightLayer } from "./chat-highlights";

const { write, list } = vi.hoisted(() => ({ write: vi.fn(), list: vi.fn() }));
vi.mock("@multica/core/api", async (original) => ({
  ...await original<typeof import("@multica/core/api")>(),
  api: { writeChatHighlight: write, listChatHighlights: list },
}));

afterEach(() => vi.unstubAllGlobals());

it("saves only the selected words and restores them across virtual row remounts", async () => {
  const card = document.createElement("div");
  card.dataset.annotationThread = "chat:one";
  card.innerHTML = '<div data-comment-content="msg">before <strong>重点</strong> after</div>';
  document.body.append(card);
  const range = document.createRange();
  range.selectNodeContents(card.querySelector("strong")!);
  const sel = window.getSelection()!;
  sel.removeAllRanges();
  sel.addRange(range);
  const selection = captureCommentSelection(card, sel)!;
  const dismiss = vi.fn();
  const cache = new QueryClient();
  const scope = { workspaceId: "ws", sessionId: "one" };
  const highlights = new Map<string, Range[]>();
  vi.stubGlobal("CSS", { ...CSS, highlights });
  vi.stubGlobal("Highlight", class extends Array<Range> {});
  write.mockResolvedValue(undefined);
  list.mockResolvedValueOnce([]).mockResolvedValue([{ id: "saved", message_id: "msg", quote: "重点", prefix: "before ", suffix: " after", start_offset: 7 }]);
  const view = renderWithI18n(<QueryClientProvider client={cache}>
    <HighlightActions {...scope} selection={selection} dismiss={dismiss} onNote={vi.fn()} />
    <HighlightLayer {...scope} card={card} draft={null} clear={vi.fn()} />
  </QueryClientProvider>);
  await waitFor(() => expect(list).toHaveBeenCalledWith({ workspaceId: "ws" }, "one"));
  fireEvent.click(screen.getByRole("button", { name: "Highlight" }));
  await waitFor(() => expect(dismiss).toHaveBeenCalled());
  expect(write).toHaveBeenCalledWith({ workspaceId: "ws" }, "one", {
    method: "POST", message_id: "msg", quote: "重点", prefix: "before ", suffix: " after", start_offset: 7, note: "",
  });
  const selected = () => [...highlights.values()].flat().map((r) => r.toString());
  await waitFor(() => expect(selected()).toEqual(["重点"]));
  const markup = card.innerHTML;
  card.replaceChildren();
  await waitFor(() => expect(selected()).toEqual([]));
  card.innerHTML = markup;
  await waitFor(() => expect(selected()).toEqual(["重点"]));
  view.unmount();
  expect(highlights.size).toBe(0);
  card.remove();
});
