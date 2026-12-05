import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import { lstatSync, mkdtempSync, readFileSync, rmSync } from "node:fs";
import { createRequire } from "node:module";
import { tmpdir } from "node:os";
import { dirname, isAbsolute, join } from "node:path";

export const forkLeafSHA256 = "bc5a9e206134ff6425be7b585d2834e74c18297b0adb9e85a002b5e7e5e23527";
const forkLeafSHA1 = "9f026094b83c25e9f2374bcc8a90eea3eec4741b";
export const forkRequirement = `identifier "ai.multica.desktop" and certificate leaf = H"${forkLeafSHA1}"`;
const codesign = "/usr/bin/codesign";

export function verifyFixedSignature(app) {
  const options = { encoding: "utf8", timeout: 60_000 };
  execFileSync(codesign, ["--verify", "--deep", "--strict", "-R", `=${forkRequirement}`, app], options);
  const info = execFileSync("/bin/sh", ["-c", 'exec /usr/bin/codesign -dvv -r- "$1" 2>&1', "codesign", app], options);
  const requirement = info.split("\n").find(line => line.startsWith("designated => "));
  if (requirement !== `designated => ${forkRequirement}` ||
      !/^CodeDirectory .*flags=0x[0-9a-f]+\([^)]*\bruntime\b/m.test(info)) {
    throw new Error("Fork Desktop must use its pinned designated requirement and hardened runtime");
  }
  const entitlements = execFileSync(codesign, ["-d", "--entitlements", ":-", app], {
    ...options, stdio: ["ignore", "pipe", "ignore"],
  });
  if (!/<key>com\.apple\.security\.cs\.disable-library-validation<\/key>\s*<true\s*\/>/.test(entitlements)) {
    throw new Error("Fork Desktop requires its existing library validation entitlement");
  }
  const staging = mkdtempSync(join(tmpdir(), "fork-leaf-"));
  try {
    execFileSync(codesign, ["-d", "--extract-certificates", app], {
      ...options, cwd: staging, stdio: "ignore",
    });
    const leaf = createHash("sha256").update(readFileSync(join(staging, "codesign0"))).digest("hex");
    if (leaf !== forkLeafSHA256) throw new Error("Fork Desktop leaf certificate differs from the pinned identity");
  } finally {
    rmSync(staging, { recursive: true, force: true });
  }
  return { leaf_sha256: forkLeafSHA256, hardened_runtime: true, disable_library_validation: true };
}

export default async function signForkDesktop(options) {
  const keychain = process.env.MULTICA_FORK_DESKTOP_KEYCHAIN;
  if (!keychain || !isAbsolute(keychain)) throw new Error("An absolute local signing keychain is required");
  const passwordFile = join(dirname(keychain), "keychain-password");
  for (const path of [keychain, passwordFile]) {
    const file = lstatSync(path);
    if (!file.isFile() || file.uid !== process.getuid() || (file.mode & 0o077)) {
      throw new Error("Signing files must be private regular files owned by the build user");
    }
  }
  const password = readFileSync(passwordFile, "utf8").trim();
  if (!/^[a-f0-9]{64}$/.test(password) || !/^[A-Za-z0-9/._-]+$/.test(keychain)) {
    throw new Error("Invalid local keychain credentials");
  }
  const require = createRequire(import.meta.url);
  const builder = createRequire(require.resolve("electron-builder"));
  const { signAsync } = createRequire(builder.resolve("app-builder-lib"))("@electron/osx-sign");
  const security = "/usr/bin/security";
  try {
    // Read the password through stdin. Never put it in the process arguments.
    execFileSync(security, ["-i"], {
      input: `unlock-keychain -p ${password} ${keychain}\n`, stdio: ["pipe", "ignore", "ignore"], timeout: 15_000,
    });
    await signAsync({
      ...options,
      keychain,
      identity: forkLeafSHA1,
      identityValidation: false,
      preAutoEntitlements: false,
      optionsForFile: path => ({
        ...options.optionsForFile(path),
        timestamp: "none",
        requirements: path === options.app ? `=designated => ${forkRequirement}` : undefined,
      }),
    });
  } finally {
    execFileSync(security, ["lock-keychain", keychain], { timeout: 15_000 });
  }
}
