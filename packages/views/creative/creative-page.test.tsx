import { useSyncExternalStore } from "react";
import { act, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { renderWithI18n } from "../test/i18n";
import { CREATIVE_BRIDGE_PROTOCOL } from "./bridge";
import { useNavigation } from "../navigation";
import { CreativePage, CreativeStudioHost } from "./creative-page";

const state = vi.hoisted(() => ({
  token: null as string | null,
  issueCliToken: vi.fn(async () => ({ token: "web.session.jwt" })),
  push: vi.fn(),
  openInNewTab: undefined as undefined | ((path: string) => void),
  // One tab's history, the way both platforms keep it.
  stack: ["/acme/creative"],
  index: 0,
  changed: new Set<() => void>(),
}));

/** Go to the entry `index` of the tab's history. */
function visit(index: number) {
  state.index = index;
  state.changed.forEach((f) => f());
}
function push(path: string) {
  state.push(path);
  state.stack = [...state.stack.slice(0, state.index + 1), path];
  visit(state.index + 1);
}
function replace(path: string) {
  state.stack = state.stack.with(state.index, path);
  visit(state.index);
}

vi.mock("@multica/core/api", () => ({
  api: { getToken: () => state.token, issueCliToken: state.issueCliToken },
}));
vi.mock("../navigation", () => ({
  useNavigation: () => {
    const path = useSyncExternalStore(
      (f) => {
        state.changed.add(f);
        return () => state.changed.delete(f);
      },
      () => state.stack[state.index]!,
    );
    const url = new URL(path, "https://app.example.test");
    return {
      push,
      replace,
      openInNewTab: state.openInNewTab,
      pathname: url.pathname,
      searchParams: url.searchParams,
      hash: url.hash,
      getShareableUrl: (p: string) => `https://app.example.test${p}`,
    };
  },
}));
vi.mock("@multica/core/paths", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@multica/core/paths")>();
  return { ...actual, useWorkspacePaths: () => actual.paths.workspace("acme"), useWorkspaceSlug: () => "acme" };
});
vi.mock("@multica/ui/components/common/theme-provider", () => ({
  useTheme: () => ({ resolvedTheme: "dark" }),
}));

function Shell({ page }: { page?: boolean }) {
  const { pathname } = useNavigation();
  page ??= pathname === "/acme/creative";
  return (
    <>
      {page && <CreativePage />}
      <CreativeStudioHost />
    </>
  );
}

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrap = (page?: boolean) => (
    <QueryClientProvider client={client}>
      <Shell page={page} />
    </QueryClientProvider>
  );
  const view = renderWithI18n(wrap());
  const frame = screen.getByTitle("Creative studio") as HTMLIFrameElement;
  const studio = frame.contentWindow!;
  const posted = vi.spyOn(studio, "postMessage").mockImplementation(() => {});
  const send = (data: unknown, source: MessageEventSource | null = studio) =>
    act(() => {
      window.dispatchEvent(new MessageEvent("message", { data, source }));
    });
  return { frame, posted, send, setPage: (page: boolean) => view.rerender(wrap(page)) };
}

describe("CreativePage", () => {
  beforeEach(() => {
    state.token = null;
    state.issueCliToken.mockClear();
    state.push.mockClear();
    state.openInNewTab = undefined;
    state.stack = ["/acme/creative"];
    state.index = 0;
  });

  it("embeds the studio beside the app and sends init to its origin after ready", async () => {
    const { frame, posted, send } = renderPage();
    expect(frame.getAttribute("src")).toBe("https://app.example.test/creative/");
    send({ protocol: CREATIVE_BRIDGE_PROTOCOL, type: "ready" });
    await waitFor(() =>
      expect(posted).toHaveBeenCalledWith(
        {
          protocol: CREATIVE_BRIDGE_PROTOCOL,
          type: "init",
          multicaUrl: "https://app.example.test",
          token: "web.session.jwt",
          theme: "dark",
          locale: "en",
          location: null,
        },
        "https://app.example.test",
      ),
    );
  });

  it("uses the desktop bearer token without asking for a new one", async () => {
    state.token = "mul_desktop";
    const { posted, send } = renderPage();
    send({ protocol: CREATIVE_BRIDGE_PROTOCOL, type: "ready" });
    await waitFor(() => expect(posted).toHaveBeenCalledWith(expect.objectContaining({ token: "mul_desktop" }), expect.any(String)));
    expect(state.issueCliToken).not.toHaveBeenCalled();
  });

  it("sends init again when the studio reloads and says ready again", async () => {
    const { posted, send } = renderPage();
    send({ protocol: CREATIVE_BRIDGE_PROTOCOL, type: "ready" });
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
    send({ protocol: CREATIVE_BRIDGE_PROTOCOL, type: "ready" });
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(2));
  });

  it("opens issues and projects the studio asks for", () => {
    const { send } = renderPage();
    send({ protocol: CREATIVE_BRIDGE_PROTOCOL, type: "navigate", target: { kind: "issue", id: "MUL-7" } });
    send({ protocol: CREATIVE_BRIDGE_PROTOCOL, type: "navigate", target: { kind: "project", id: "p-1" } });
    expect(state.push.mock.calls).toEqual([["/acme/issues/MUL-7"], ["/acme/projects/p-1"]]);
  });

  it("keeps the studio loaded while the page is away and shows the same frame on return", () => {
    const { frame, setPage } = renderPage();
    const host = screen.getByTestId("creative-studio-host");
    expect(host.getAttribute("aria-hidden")).toBe("false");
    setPage(false);
    expect(screen.getByTestId("creative-studio-host").getAttribute("aria-hidden")).toBe("true");
    expect(screen.getByTestId("creative-studio-host").className).toContain("invisible");
    expect(frame.isConnected).toBe(true);
    setPage(true);
    expect(screen.getByTitle("Creative studio")).toBe(frame);
    expect(screen.getByTestId("creative-studio-host").getAttribute("aria-hidden")).toBe("false");
  });

  it("loads nothing until the studio is first opened", () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    renderWithI18n(
      <QueryClientProvider client={client}>
        <Shell page={false} />
      </QueryClientProvider>,
    );
    expect(screen.queryByTitle("Creative studio")).toBeNull();
    expect(state.issueCliToken).not.toHaveBeenCalled();
  });

  it("ignores messages that do not come from the studio frame", async () => {
    const { posted, send } = renderPage();
    send({ protocol: CREATIVE_BRIDGE_PROTOCOL, type: "ready" }, window);
    send({ protocol: CREATIVE_BRIDGE_PROTOCOL, type: "navigate", target: { kind: "issue", id: "MUL-7" } }, null);
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(posted).not.toHaveBeenCalled();
    expect(state.push).not.toHaveBeenCalled();
  });
});

describe("CreativePage address", () => {
  const A = { topic: "video", file: "drafts/a.md", mode: "read", hash: "" };
  const B = { ...A, file: "drafts/b.md" };
  const page = (file: string, rest = "") => `/acme/creative?topic=video&file=drafts%2F${file}${rest}`;
  const protocol = CREATIVE_BRIDGE_PROTOCOL;

  beforeEach(() => {
    state.token = "mul_desktop";
    state.openInNewTab = undefined;
    state.stack = ["/acme/issues/MUL-1"];
    state.index = 0;
  });

  /** Follow a link from the issue, with the studio loaded and listening. */
  async function follow(path: string) {
    state.stack.push(path);
    state.index = 1;
    const view = renderPage();
    view.send({ protocol, type: "ready" });
    await waitFor(() => expect(view.posted).toHaveBeenCalled());
    const opened = () => view.posted.mock.calls.map(([m]) => m as { type: string; location: unknown }).filter((m) => m.type === "open").map((m) => m.location);
    const moved = (location: unknown, replaced = false) => view.send({ protocol, type: "location", location, replace: replaced });
    return { ...view, opened, moved };
  }

  it("loads the studio on the linked manuscript", async () => {
    const { frame, posted } = await follow(page("a.md", "&mode=edit#intro"));
    expect(frame.getAttribute("src")).toBe("https://app.example.test/creative/?topic=video&file=drafts%2Fa.md&mode=edit#intro");
    expect(posted.mock.calls[0]![0]).toMatchObject({ type: "init", location: { ...A, mode: "edit", hash: "#intro" } });
  });

  it("goes back through the manuscripts to the issue", async () => {
    const { frame, moved, opened } = await follow(page("a.md"));
    const src = frame.getAttribute("src");
    moved(B);
    moved({ ...B, mode: "edit" }, true);
    expect(state.stack).toEqual(["/acme/issues/MUL-1", page("a.md"), page("b.md", "&mode=edit")]);
    expect(opened()).toEqual([]);
    act(() => visit(1));
    expect(opened()).toEqual([A]);
    act(() => visit(0));
    expect(screen.getByTestId("creative-studio-host").getAttribute("aria-hidden")).toBe("true");
    expect(opened()).toEqual([A]);
    // The same studio throughout, never reloaded.
    expect(frame.getAttribute("src")).toBe(src);
  });

  it("follows back when the page never rendered the studio's own move", async () => {
    const { moved, opened } = await follow(page("a.md"));
    // The URL moves at once; React has not rendered it when back is pressed.
    const listeners = [...state.changed];
    state.changed.clear();
    moved(B);
    expect(state.stack[state.index]).toBe(page("b.md"));
    state.index = 1;
    listeners.forEach((f) => state.changed.add(f));
    window.history.replaceState(null, "", page("a.md"));
    act(() => {
      window.dispatchEvent(new PopStateEvent("popstate"));
      visit(1);
    });
    expect(opened()).toEqual([A]);
    // The abandoned move is forgotten: a later link to it is followed.
    act(() => push(page("b.md")));
    expect(opened()).toEqual([A, B]);
  });

  it("puts the address back when the studio could not save and stayed", async () => {
    const { moved, opened } = await follow(page("a.md"));
    moved(B);
    act(() => visit(1));
    expect(opened()).toEqual([A]);
    moved(B);
    expect(state.stack).toEqual(["/acme/issues/MUL-1", page("a.md"), page("b.md")]);
    expect(state.index).toBe(2);
    act(() => visit(1));
    expect(opened()).toEqual([A, A]);
  });

  it("keeps a late report away from another page's address", async () => {
    const { moved, opened } = await follow(page("a.md"));
    act(() => visit(0));
    moved(B);
    expect(state.stack[0]).toBe("/acme/issues/MUL-1");
    expect(state.index).toBe(0);
    // Back on the page, its address wins.
    act(() => visit(1));
    expect(opened()).toEqual([A]);
  });

  it("gives the bare rail address the place the studio is at", async () => {
    const { moved } = await follow("/acme/creative");
    moved(A, true);
    expect(state.stack).toEqual(["/acme/issues/MUL-1", page("a.md")]);
    act(() => visit(0));
    act(() => push("/acme/creative"));
    expect(state.stack).toEqual(["/acme/issues/MUL-1", page("a.md")]);
  });

  it("ignores a restored place once a link named another manuscript", async () => {
    const { moved, opened } = await follow("/acme/creative");
    act(() => push(page("b.md")));
    expect(opened()).toEqual([B]);
    moved(A, true);
    expect(state.stack.at(-1)).toBe(page("b.md"));
  });

  it("opens links from the studio in place, or in a new tab when asked", async () => {
    const tabs = vi.fn();
    state.openInNewTab = tabs;
    const { send } = await follow(page("a.md"));
    send({ protocol, type: "navigate", target: { kind: "manuscript", location: B }, newTab: true });
    send({ protocol, type: "navigate", target: { kind: "issue", id: "MUL-7", hash: "#comment-1" } });
    expect(tabs.mock.calls).toEqual([[page("b.md")]]);
    expect(state.stack.at(-1)).toBe("/acme/issues/MUL-7#comment-1");
  });
});
