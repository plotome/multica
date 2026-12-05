import { execFileSync } from "node:child_process";
import { join } from "node:path";
import { verifyFixedSignature } from "./sign-fork-desktop.mjs";

export function verifyMacRelease(context, execute = execFileSync) {
  if (context.electronPlatformName !== "darwin") return;
  const policy = context.packager.info.options.publish;
  // The Fork release must pass the same checks, even when
  // artifacts are staged without electron-builder publishing them.
  const forkRelease = context.packager.config?.extraMetadata?.forkNativeUpdate === "github";
  if (!forkRelease && (!policy || policy === "never")) return;
  // afterSign runs after built-in notarization, before ZIP/DMG creation and
  // publication. Checking in the skill after upload would race CI promotion.
  const app = join(context.appOutDir, `${context.packager.appInfo.productFilename}.app`);
  if (forkRelease && process.env.MULTICA_FORK_DESKTOP_KEYCHAIN) {
    verifyFixedSignature(app);
    return;
  }
  const options = { stdio: "inherit", timeout: 60_000 };
  execute("spctl", ["--assess", "--type", "execute", "--verbose", app], options);
  execute("xcrun", ["stapler", "validate", app], options);
}

export default verifyMacRelease;
