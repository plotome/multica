import { execFileSync, spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { createReadStream } from "node:fs";
import { mkdtemp, readFile, rm, stat, writeFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { verifyFixedSignature } from "./sign-fork-desktop.mjs";

const require = createRequire(import.meta.url);
const { load } = createRequire(require.resolve("electron-updater"))("js-yaml");

function requireMatch(passed, message) {
  if (!passed) throw new Error(message);
}

async function digest(path, algorithm, encoding) {
  const hash = createHash(algorithm);
  for await (const bytes of createReadStream(path)) hash.update(bytes);
  return hash.digest(encoding);
}

const [directory, version, commit, team] = process.argv.slice(2);
const fixed = team === "fixed";
requireMatch(
  directory && /^(?:0|[1-9]\d{0,8})\.(?:0|[1-9]\d{0,8})\.(?:0|[1-9]\d{0,8})$/.test(version) &&
  /^[a-f0-9]{40}$/.test(commit) && (fixed || /^[A-Z0-9]{10}$/.test(team)),
  "Expected output directory, Desktop version, full source commit and a signing policy",
);
const dist = resolve(directory);
const metadataName = "latest-mac.yml";
const zipName = `multica-desktop-${version}-mac-arm64.zip`;
const zip = join(dist, zipName);
const metadataPath = join(dist, metadataName);
const metadata = load(await readFile(metadataPath, "utf8"));
const bytes = (await stat(zip)).size;
const sha512 = await digest(zip, "sha512", "base64");
requireMatch(
  metadata.version === version && metadata.path === zipName && metadata.sha512 === sha512 &&
  metadata.files.length === 1 && metadata.files[0].url === zipName &&
  metadata.files[0].size === bytes && metadata.files[0].sha512 === sha512 &&
  metadata.minimumSystemVersion === "22.0.0",
  "Updater metadata does not describe the exact release ZIP and supported macOS floor",
);

const staging = await mkdtemp(join(tmpdir(), "multica-release-"));
const run = (cmd, ...args) => execFileSync(cmd, args, { encoding: "utf8", timeout: 120_000 }).trim();
try {
  run("/usr/bin/ditto", "-x", "-k", zip, staging);
  const app = join(staging, "Multica.app");
  run("codesign", "--verify", "--deep", "--strict", app);
  const signature = fixed ? verifyFixedSignature(app) : null;
  if (!fixed) {
    run("spctl", "--assess", "--type", "execute", app);
    run("xcrun", "stapler", "validate", app);
  }
  // codesign writes its display output to stderr.
  const details = spawnSync("codesign", ["-dv", "--verbose=4", app], { encoding: "utf8" });
  requireMatch(fixed || (details.status === 0 &&
    details.stderr.split("\n").includes(`TeamIdentifier=${team}`) &&
    details.stderr.includes("Authority=Developer ID Application:")),
  "ZIP App must use the configured Developer ID Application team");
  const asar = join(app, "Contents/Resources/app.asar");
  const release = JSON.parse(await readFile(join(app, "Contents/Resources/app.asar.unpacked/resources/desktop-release.json"), "utf8"));
  requireMatch(release.commit === commit && release.source_clean === true, "Desktop source commit differs");
  const builderRequire = createRequire(require.resolve("electron-builder"));
  const { extractFile } = createRequire(builderRequire.resolve("app-builder-lib"))("@electron/asar");
  const manifest = JSON.parse(extractFile(asar, "package.json").toString("utf8"));
  requireMatch(manifest.version === version && manifest.forkNativeUpdate === "github", "Packaged updater or version differs");
  requireMatch(
    run("/usr/libexec/PlistBuddy", "-c", "Print :CFBundleShortVersionString", join(app, "Contents/Info.plist")) === version &&
    run("/usr/libexec/PlistBuddy", "-c", "Print :CFBundleIdentifier", join(app, "Contents/Info.plist")) === "ai.multica.desktop",
    "App bundle version or identity differs",
  );
  const cli = JSON.parse(run(join(app, "Contents/Resources/app.asar.unpacked/resources/bin/multica"), "version", "--output", "json"));
  requireMatch(cli.build_commit === commit && cli.os === "darwin" && cli.arch === "arm64", "Bundled CLI differs");
  requireMatch(!fixed || cli.version.replace(/^v/, "") === version, "Fixed Desktop and bundled CLI versions differ");
  const requirement = spawnSync("codesign", ["-d", "-r-", app], { encoding: "utf8" });
  const designated = `${requirement.stdout}\n${requirement.stderr}`
    .match(/^(?:# )?designated => (.+)$/m)?.[1];
  requireMatch(requirement.status === 0 && designated, "Missing designated requirement");
  const assets = {};
  for (const name of [zipName, metadataName]) {
    const path = join(dist, name);
    assets[name] = { bytes: (await stat(path)).size, sha256: await digest(path, "sha256", "hex") };
  }
  await writeFile(join(dist, "desktop-release-receipt.json"), JSON.stringify({
    commit, version, ...(fixed ? { signature } : { team }), cli,
    requirement: designated, assets,
  }, null, 2) + "\n");
} finally {
  await rm(staging, { recursive: true, force: true });
}
