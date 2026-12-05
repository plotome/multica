import { GenericProvider } from "electron-updater/out/providers/GenericProvider";

const repository = "plotome/multica";
const releasesAPI = `https://api.github.com/repos/${repository}/releases`;
const tagPattern = /^desktop-v((?:0|[1-9]\d{0,8})\.(?:0|[1-9]\d{0,8})\.(?:0|[1-9]\d{0,8}))$/;
const releaseDownload = `https://github.com/${repository}/releases/download/`;

export class ForkDesktopProvider extends GenericProvider {
  private readonly version: string;

  constructor(options: object, updater: ConstructorParameters<typeof GenericProvider>[1],
    runtime: ConstructorParameters<typeof GenericProvider>[2]) {
    const url = "url" in options && typeof options.url === "string" ? options.url : "";
    const version = url.startsWith(releaseDownload) && url.endsWith("/")
      ? tagPattern.exec(url.slice(releaseDownload.length, -1))?.[1]
      : undefined;
    if (!version) throw new Error("Invalid Fork desktop feed");
    super({ provider: "generic", url, channel: "latest" }, updater, runtime);
    this.version = version;
  }

  override async getLatestVersion() {
    const metadata = await super.getLatestVersion();
    validateForkDesktopMetadata(this.version, metadata);
    return metadata;
  }
}

export function validateForkDesktopMetadata(
  version: string, metadata: Pick<Awaited<ReturnType<GenericProvider["getLatestVersion"]>>,
    "version" | "path" | "files" | "sha512">,
): void {
  const zip = `multica-desktop-${version}-mac-arm64.zip`;
  const file = metadata.files?.[0];
  if (metadata.version !== version || metadata.path !== zip || metadata.files?.length !== 1 ||
      file?.url !== zip || typeof file.size !== "number" || !Number.isSafeInteger(file.size) || file.size <= 0 ||
      !/^[A-Za-z0-9+/]{86}==$/.test(file.sha512) || metadata.sha512 !== file.sha512) {
    throw new Error("Fork desktop update metadata does not match the pinned release asset");
  }
}

type GitHubRelease = {
  tag_name: string;
  draft: boolean;
  prerelease: boolean;
  assets: { name: string; state: string }[];
};

function compareTags(left: string, right: string): number {
  const a = left.slice("desktop-v".length).split(".").map(Number);
  const b = right.slice("desktop-v".length).split(".").map(Number);
  return a[0] - b[0] || a[1] - b[1] || a[2] - b[2];
}

export async function findForkDesktopFeed(fetchReleasePage: (url: string, init: RequestInit) => Promise<Response>): Promise<string | null> {
  let newest: string | undefined;
  const perPage = 100;
  const signal = AbortSignal.timeout(15_000);
  for (let page = 1; ; page++) {
    const response = await fetchReleasePage(`${releasesAPI}?per_page=${perPage}&page=${page}`, {
      headers: { Accept: "application/vnd.github+json" },
      signal,
    });
    if (!response.ok) throw new Error(`Fork desktop release list returned ${response.status}`);
    const releases: GitHubRelease[] = await response.json();
    if (!Array.isArray(releases)) throw new Error("Invalid Fork desktop release list");
    for (const release of releases) {
      const version = tagPattern.exec(release.tag_name)?.[1];
      if (!version || release.draft || !release.prerelease) continue;
      const uploaded = new Set(release.assets.filter(asset => asset.state === "uploaded").map(asset => asset.name));
      if (!uploaded.has("latest-mac.yml") || !uploaded.has(`multica-desktop-${version}-mac-arm64.zip`)) continue;
      if (!newest || compareTags(release.tag_name, newest) > 0) newest = release.tag_name;
    }
    if (!response.headers.get("link")?.includes('rel="next"')) break;
  }
  return newest ? `${releaseDownload}${newest}/` : null;
}
