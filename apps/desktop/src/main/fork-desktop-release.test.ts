// @vitest-environment node
import { expect, it, vi } from "vitest";
import { findForkDesktopFeed } from "./fork-desktop-release";

function desktop(version: string) {
  return {
    tag_name: `desktop-v${version}`,
    draft: false,
    prerelease: true,
    assets: ["latest-mac.yml", `multica-desktop-${version}-mac-arm64.zip`]
      .map(name => ({ name, state: "uploaded" })),
  };
}

it("finds the newest complete desktop prerelease across mixed GitHub pages", async () => {
  const fetchPage = vi.fn()
    .mockResolvedValueOnce(Response.json([
      { tag_name: "v0.4.43-selfhost.1", draft: false, prerelease: false, assets: [] },
      desktop("0.13.9"),
      { ...desktop("0.99.0"), draft: true },
      { ...desktop("0.98.0"), assets: desktop("0.98.0").assets.slice(0, 1) },
      { ...desktop("0.97.0"), prerelease: false },
      { ...desktop("0.96.0"), assets: desktop("0.96.0").assets.map(asset => ({ ...asset, state: "starter" })) },
    ], { headers: { link: '<https://api.github.com/example?page=2>; rel="next"' } }))
    .mockResolvedValueOnce(Response.json([desktop("0.13.10"), desktop("0.12.50")]));
  expect(await findForkDesktopFeed(fetchPage))
    .toBe("https://github.com/plotome/multica/releases/download/desktop-v0.13.10/");
  expect(fetchPage.mock.calls.map(([url]) => url)).toEqual([
    "https://api.github.com/repos/plotome/multica/releases?per_page=100&page=1",
    "https://api.github.com/repos/plotome/multica/releases?per_page=100&page=2",
  ]);
});

it("returns no feed for the current CLI-only catalog and reports network errors", async () => {
  const cli = { tag_name: "v0.4.43-selfhost.1", draft: false, prerelease: false, assets: [] };
  expect(await findForkDesktopFeed(async () => Response.json([cli]))).toBeNull();
  await expect(findForkDesktopFeed(async () => new Response(null, { status: 403 })))
    .rejects.toThrow("403");
});
