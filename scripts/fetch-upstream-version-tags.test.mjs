import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

const script = fileURLToPath(new URL("./fetch-upstream-version-tags.sh", import.meta.url));

function setup(t) {
  const root = mkdtempSync(join(tmpdir(), "upstream-tags-"));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  const repo = (name) => {
    const dir = join(root, name);
    const git = (...args) =>
      execFileSync(
        "git",
        ["-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", ...args],
        { encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] },
      ).trim();
    return { dir, git, commit: (m) => (git("commit", "-q", "--allow-empty", "-m", m), git("rev-parse", "HEAD")) };
  };
  const upstream = repo("upstream");
  execFileSync("git", ["init", "-q", "-b", "main", upstream.dir]);
  upstream.commit("base");
  upstream.git("tag", "-a", "v0.1.0", "-m", "v0.1.0");
  const fork = repo("fork");
  execFileSync("git", ["clone", "-q", "--no-tags", upstream.dir, fork.dir]);
  const run = () => spawnSync("bash", [script, upstream.dir], { cwd: fork.dir, encoding: "utf8" });
  return { upstream, fork, run };
}

test("a version released by both sides keeps the fork's tag and still adds the rest", (t) => {
  const { upstream, fork, run } = setup(t);
  const forkRelease = fork.commit("fork release");
  fork.git("tag", "v0.1.1");
  upstream.commit("upstream release");
  upstream.git("tag", "v0.1.1");
  upstream.git("tag", "v0.2.0");

  for (let attempt = 0; attempt < 2; attempt++) {
    const result = run();
    assert.equal(result.status, 0, result.stderr);
    assert.match(result.stdout, /keeping this repository's v0\.1\.1/);
  }
  assert.equal(fork.git("rev-parse", "v0.1.1"), forkRelease);
  assert.equal(fork.git("rev-parse", "v0.2.0"), upstream.git("rev-parse", "v0.2.0"));
  // Annotated tags stay tag objects, which `git describe` ranks higher.
  assert.equal(fork.git("cat-file", "-t", "v0.1.0"), "tag");
});

test("an upstream tag that moved does not change the one already here", (t) => {
  const { upstream, fork, run } = setup(t);
  assert.equal(run().status, 0);
  const before = fork.git("rev-parse", "v0.1.0");
  upstream.commit("moved");
  upstream.git("tag", "-f", "v0.1.0");
  assert.equal(run().status, 0);
  assert.equal(fork.git("rev-parse", "v0.1.0"), before);
});
