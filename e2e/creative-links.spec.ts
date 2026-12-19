import { expect, test, type Locator } from "@playwright/test";
import { createTestApi, loginAsDefault } from "./helpers";

/** An address the studio had before it moved into the app. */
const OLD_STUDIO = "https://studio.example";

/**
 * The studio is a separate app served beside this one. This stand-in speaks
 * its side of creative-bridge/v1: it shows the file it was told to open and
 * reports the one its button opens.
 */
const STUDIO = `<!doctype html><h1></h1><button>Open b.md</button><script>
  const post = (m) => parent.postMessage({ protocol: "creative-bridge/v1", ...m }, "*");
  const show = (l) => { document.querySelector("h1").textContent = l ? l.file : "nothing"; };
  let started = false;
  addEventListener("message", ({ data }) => {
    if (data.type === "init" && !started) { started = true; show(data.location); }
    if (data.type === "open") show(data.location);
  });
  document.querySelector("button").onclick = () => {
    const location = { topic: "video", file: "b.md", mode: "read", hash: "" };
    show(location);
    post({ type: "location", location, replace: false });
  };
  post({ type: "ready" });
</script>`;

const scrollTop = (container: Locator) => container.evaluate((el) => el.scrollTop);

test("a manuscript link opens inside the app and back returns to the issue where it was", async ({ page, context }) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  const api = await createTestApi();
  try {
    await page.route(/^https?:\/\/[^/]+\/creative\/(\?.*)?$/, (route) => route.fulfill({ contentType: "text/html", body: STUDIO }));
    await page.route("**/api/config", async (route) => {
      const response = await route.fetch();
      await route.fulfill({ response, json: { ...(await response.json()), creative_link_origins: [OLD_STUDIO] } });
    });
    const filler = Array.from({ length: 60 }, (_, i) => `Paragraph ${i} before the link.`).join("\n\n");
    const issue = await api.createIssue("Review the first draft", {
      description: `${filler}\n\n[First draft](${OLD_STUDIO}/?topic=video&file=a.md)\n\n${filler}`,
    });
    const slug = await loginAsDefault(page);
    await page.goto(`/${slug}/issues/${issue.identifier}`, { waitUntil: "domcontentloaded" });
    // The issue title also contains "first draft" and links back to the issue.
    const container = page.locator(`[data-tab-scroll-root="main:${issue.id}"]`);
    const link = container.getByRole("link", { name: "First draft", exact: true });
    await link.scrollIntoViewIfNeeded();
    await expect.poll(() => scrollTop(container)).toBeGreaterThan(200);
    const reading = await scrollTop(container);

    const opened: unknown[] = [];
    context.on("page", (p) => opened.push(p.url()));
    await link.click();
    const studio = page.frameLocator('iframe[title="Creative studio"]');
    await expect(page).toHaveURL(new RegExp(`/${slug}/creative\\?topic=video&file=a\\.md$`));
    await expect(studio.locator("h1")).toHaveText("a.md");

    await studio.getByRole("button", { name: "Open b.md" }).click();
    await expect(page).toHaveURL(/file=b\.md$/);
    await page.goBack();
    await expect(page).toHaveURL(/file=a\.md$/);
    await expect(studio.locator("h1")).toHaveText("a.md");
    await page.goBack();
    await expect(page).toHaveURL(new RegExp(`/${slug}/issues/${issue.identifier}$`));
    await expect(link).toBeInViewport();
    await expect.poll(async () => Math.abs((await scrollTop(container)) - reading)).toBeLessThan(40);
    expect(opened).toEqual([]);

    // Forward again: the kept studio follows the address without reloading.
    await page.goForward();
    await expect(studio.locator("h1")).toHaveText("a.md");
  } finally {
    await api.cleanup();
  }
});
