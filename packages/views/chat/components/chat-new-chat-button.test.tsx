import { describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { I18nProvider } from "@multica/core/i18n/react";
import type { Agent, ChatSession } from "@multica/core/types";
import enChat from "../../locales/en/chat.json";
import enIssues from "../../locales/en/issues.json";

vi.mock("../../common/actor-avatar", () => ({
  ActorAvatar: ({ actorId }: { actorId: string }) => (
    <span data-testid={`avatar-${actorId}`} />
  ),
}));

import { NewChatButton } from "./new-chat-button";

const TEST_RESOURCES = { en: { chat: enChat, issues: enIssues } };

function makeAgent(overrides: Partial<Agent> & Pick<Agent, "id" | "name" | "owner_id">): Agent {
  return {
    workspace_id: "ws-1",
    runtime_id: "runtime-1",
    description: "",
    instructions: "",
    avatar_url: null,
    runtime_mode: "local",
    runtime_config: {},
    custom_args: [],
    visibility: "workspace",
    permission_mode: "public_to",
    invocation_targets: [{ target_type: "workspace", target_id: null }],
    status: "idle",
    max_concurrent_tasks: 1,
    model: "sonnet",
    skills: [],
    created_at: new Date(0).toISOString(),
    updated_at: new Date(0).toISOString(),
    archived_at: null,
    archived_by: null,
    ...overrides,
    id: overrides.id,
    name: overrides.name,
    owner_id: overrides.owner_id,
  };
}

const agents = [
  makeAgent({ id: "mine-alpha", name: "Alpha", owner_id: "user-1" }),
  makeAgent({ id: "mine-zhang", name: "张三", owner_id: "user-1" }),
  makeAgent({ id: "other-beta", name: "Beta", owner_id: "user-2" }),
  makeAgent({ id: "other-gamma", name: "Gamma", owner_id: "user-2" }),
];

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

// The ⊕ button carries the localized "New chat" label as its accessible name.
const NEW_CHAT_LABEL = enChat.window.new_chat_tooltip;

function renderPicker(onStart = vi.fn(), sessions?: ChatSession[], list: Agent[] = agents) {
  render(
    <I18nProvider locale="en" resources={TEST_RESOURCES}>
      <NewChatButton agents={list} sessions={sessions} userId="user-1" onStart={onStart} />
    </I18nProvider>,
  );
  fireEvent.click(screen.getByRole("button", { name: NEW_CHAT_LABEL }));
  return { onStart };
}

function renderedOptionNames(dialog: HTMLElement): string[] {
  return within(dialog)
    .getAllByRole("button")
    .map((btn) => btn.textContent?.trim() ?? "")
    .filter(Boolean);
}

describe("NewChatButton", () => {
  it("opens the agent picker below the ⊕ trigger", async () => {
    renderPicker();

    const dialog = await screen.findByRole("dialog");
    expect(dialog).toHaveAttribute("data-side", "bottom");
  });

  it("filters both My agents and Others by agent name", async () => {
    renderPicker();

    const input = await screen.findByRole("textbox", { name: "Filter options" });
    fireEvent.change(input, { target: { value: "ta" } });
    const dialog = screen.getByRole("dialog");

    expect(within(dialog).queryByText("Alpha")).not.toBeInTheDocument();
    expect(within(dialog).queryByText("张三")).not.toBeInTheDocument();
    expect(within(dialog).getByText("Beta")).toBeInTheDocument();
    expect(within(dialog).queryByText("Gamma")).not.toBeInTheDocument();
    expect(within(dialog).getByText("Others")).toBeInTheDocument();
  });

  it("matches My agents by pinyin", async () => {
    renderPicker();

    const input = await screen.findByRole("textbox", { name: "Filter options" });
    fireEvent.change(input, { target: { value: "zhang" } });
    const dialog = screen.getByRole("dialog");

    expect(within(dialog).getByText("张三")).toBeInTheDocument();
    expect(within(dialog).getByText("My agents")).toBeInTheDocument();
    expect(within(dialog).queryByText("Alpha")).not.toBeInTheDocument();
    expect(within(dialog).queryByText("Beta")).not.toBeInTheDocument();
  });

  it("shows the shared empty state when no agents match", async () => {
    renderPicker();

    const input = await screen.findByRole("textbox", { name: "Filter options" });
    fireEvent.change(input, { target: { value: "missing" } });

    expect(screen.getByText("No results")).toBeInTheDocument();
    expect(screen.queryByText("My agents")).not.toBeInTheDocument();
    expect(screen.queryByText("Others")).not.toBeInTheDocument();
  });

  it("pre-checks no agent (a new chat has no current) and reports the chosen agent", async () => {
    const { onStart } = renderPicker();

    const dialog = screen.getByRole("dialog");
    // No agent should carry a visible check mark for a fresh new chat.
    const alphaRow = within(dialog).getByText("Alpha").closest("button");
    expect(alphaRow).not.toBeNull();
    expect(alphaRow!.querySelector("svg:not(.invisible)")).toBeNull();

    fireEvent.click(within(dialog).getByText("Beta"));

    expect(onStart).toHaveBeenCalledWith(agents[2]);
    await waitFor(() => {
      expect(screen.queryByRole("textbox", { name: "Filter options" })).not.toBeInTheDocument();
    });
  });

  it("starts immediately without a picker when only one agent exists", () => {
    const onStart = vi.fn();
    render(
      <I18nProvider locale="en" resources={TEST_RESOURCES}>
        <NewChatButton agents={[agents[0]!]} userId="user-1" onStart={onStart} />
      </I18nProvider>,
    );

    fireEvent.click(screen.getByRole("button", { name: NEW_CHAT_LABEL }));

    expect(onStart).toHaveBeenCalledWith(agents[0]);
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });

  it("sorts My agents and Others independently by most recent chat activity and keeps that order while filtering", async () => {
    const pickerAgents = [
      makeAgent({ id: "mine-a", name: "My Agent A", owner_id: "user-1" }),
      makeAgent({ id: "mine-b", name: "My Agent B", owner_id: "user-1" }),
      makeAgent({ id: "mine-c", name: "My Agent C", owner_id: "user-1" }),
      makeAgent({ id: "other-a", name: "Other Agent A", owner_id: "user-2" }),
      makeAgent({ id: "other-b", name: "Other Agent B", owner_id: "user-2" }),
      makeAgent({ id: "other-c", name: "Other Agent C", owner_id: "user-2" }),
    ];
    const sessions = [
      makeSession({
        id: "s-mine-b-old",
        agent_id: "mine-b",
        updated_at: "2026-06-01T00:00:00Z",
      }),
      makeSession({
        id: "s-mine-c-archived",
        agent_id: "mine-c",
        status: "archived",
        updated_at: "2026-06-01T00:00:00Z",
        last_message: {
          content: "latest",
          role: "assistant",
          created_at: "2026-06-04T00:00:00Z",
        },
      }),
      makeSession({
        id: "s-other-c",
        agent_id: "other-c",
        updated_at: "2026-06-02T00:00:00Z",
      }),
      makeSession({
        id: "s-other-b",
        agent_id: "other-b",
        updated_at: "2026-06-08T00:00:00Z",
      }),
    ];

    renderPicker(vi.fn(), sessions, pickerAgents);
    const dialog = await screen.findByRole("dialog");

    // My agents stay above Others; within each group chatted agents appear by
    // recency descending, followed by never-chatted agents in original order.
    expect(renderedOptionNames(dialog)).toEqual([
      "My Agent C",
      "My Agent B",
      "My Agent A",
      "Other Agent B",
      "Other Agent C",
      "Other Agent A",
    ]);

    // Search filtering preserves the recency order within both groups.
    const input = screen.getByRole("textbox", { name: "Filter options" });
    fireEvent.change(input, { target: { value: "agent" } });
    expect(renderedOptionNames(dialog)).toEqual([
      "My Agent C",
      "My Agent B",
      "My Agent A",
      "Other Agent B",
      "Other Agent C",
      "Other Agent A",
    ]);

    fireEvent.change(input, { target: { value: "other" } });
    expect(renderedOptionNames(dialog)).toEqual([
      "Other Agent B",
      "Other Agent C",
      "Other Agent A",
    ]);
  });
});
