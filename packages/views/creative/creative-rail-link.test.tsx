import type { ReactNode } from "react";
import { fireEvent, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { renderWithI18n } from "../test/i18n";
import { CreativeRailLink, CreativeSidebarLink } from "./creative-rail-link";

const state = vi.hoisted(() => ({ pathname: "/acme/issues", slug: "acme" as string | null }));

vi.mock("@multica/core/paths", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@multica/core/paths")>()),
  useWorkspaceSlug: () => state.slug,
}));
vi.mock("../navigation", () => ({
  AppLink: ({ children, href, newTabTitle: _t, ...props }: { children: ReactNode; href: string; newTabTitle?: string } & React.ComponentProps<"a">) => (
    <a href={href} {...props}>
      {children}
    </a>
  ),
  useNavigation: () => ({ pathname: state.pathname }),
}));
vi.mock("@multica/ui/components/common/tooltip-hint", () => ({
  TooltipHint: ({ children }: { children: ReactNode }) => <>{children}</>,
}));

describe("CreativeRailLink", () => {
  it("links to the workspace's creative page and marks it current there", () => {
    state.pathname = "/acme/issues";
    const { unmount } = renderWithI18n(<CreativeRailLink />);
    const link = screen.getByRole("link", { name: "Creative studio" });
    expect(link.getAttribute("href")).toBe("/acme/creative");
    expect(link.getAttribute("aria-current")).toBeNull();
    unmount();
    state.pathname = "/acme/creative";
    renderWithI18n(<CreativeRailLink />);
    expect(screen.getByRole("link", { name: "Creative studio" }).getAttribute("aria-current")).toBe("page");
  });

  it("shows its short label only where the rail shows labels", () => {
    state.pathname = "/acme/issues";
    const { rerender } = renderWithI18n(<CreativeRailLink />);
    expect(screen.queryByText("Studio")).toBeNull();
    rerender(<CreativeRailLink showLabel />);
    expect(screen.getByText("Studio")).toBeTruthy();
  });

  it("leaves the open manuscript's address alone when clicked again", () => {
    state.pathname = "/acme/creative";
    renderWithI18n(<CreativeRailLink />);
    const link = screen.getByRole("link", { name: "Creative studio" });
    expect(fireEvent.click(link)).toBe(false);
    expect(fireEvent.click(link, { metaKey: true })).toBe(true);
  });

  it("renders nothing outside a workspace", () => {
    state.slug = null;
    const { container } = renderWithI18n(<CreativeRailLink />);
    expect(container.innerHTML).toBe("");
    state.slug = "acme";
  });
});

describe("CreativeSidebarLink", () => {
  it("opens the studio from the single sidebar and marks it current there", () => {
    state.pathname = "/acme/issues";
    const { unmount } = renderWithI18n(<CreativeSidebarLink />);
    const link = screen.getByRole("link", { name: "Creative studio" });
    expect(link.getAttribute("href")).toBe("/acme/creative");
    expect(link.getAttribute("aria-current")).toBeNull();
    unmount();
    state.pathname = "/acme/creative";
    renderWithI18n(<CreativeSidebarLink />);
    const current = screen.getByRole("link", { name: "Creative studio" });
    expect(current.getAttribute("aria-current")).toBe("page");
    expect(fireEvent.click(current)).toBe(false);
  });
});
