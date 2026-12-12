import { act, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { renderWithI18n } from "../test/i18n";
import { CREATIVE_BRIDGE_PROTOCOL } from "./bridge";
import { CreativePage, CreativeStudioHost } from "./creative-page";

const state = vi.hoisted(() => ({
  token: null as string | null,
  issueCliToken: vi.fn(async () => ({ token: "web.session.jwt" })),
  push: vi.fn(),
}));

vi.mock("@multica/core/api", () => ({
  api: { getToken: () => state.token, issueCliToken: state.issueCliToken },
}));
vi.mock("../navigation", () => ({
  useNavigation: () => ({ push: state.push, getShareableUrl: (path: string) => `https://app.example.test${path}` }),
}));
vi.mock("@multica/core/paths", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@multica/core/paths")>();
  return { ...actual, useWorkspacePaths: () => actual.paths.workspace("acme") };
});
vi.mock("@multica/ui/components/common/theme-provider", () => ({
  useTheme: () => ({ resolvedTheme: "dark" }),
}));

function Shell({ page = true }: { page?: boolean }) {
  return (
    <>
      {page && <CreativePage />}
      <CreativeStudioHost />
    </>
  );
}

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrap = (page: boolean) => (
    <QueryClientProvider client={client}>
      <Shell page={page} />
    </QueryClientProvider>
  );
  const view = renderWithI18n(wrap(true));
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
