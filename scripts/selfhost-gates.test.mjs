import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";

import { GO_SUITE_JOBS, adoptGoSuite, createGateApi, rebuildMini, waitForGates } from "./selfhost-gates.mjs";

const SHA = "a".repeat(40);
const done = (name, conclusion = "success") => ({ name, status: "completed", conclusion });
const running = (name) => ({ name, status: "in_progress", conclusion: null });
const run = (id, status, conclusion = null) => ({
  id, status, conclusion, run_attempt: 1, html_url: `https://github.test/runs/${id}`,
});

// Each workflow maps to the successive [run, jobs] answers it gives; the last repeats.
function fakeApi(answers) {
  const reruns = [];
  const current = {};
  return {
    reruns,
    async getMainPushRun(workflow) {
      const queue = answers[workflow] ?? [[null, []]];
      current[workflow] = queue.length > 1 ? queue.shift() : queue[0];
      return current[workflow][0];
    },
    async listAttemptJobs(id) {
      return Object.values(current).find(([entry]) => entry?.id === id)[1];
    },
    async rerunFailedJobs(id) { reruns.push(id); },
  };
}
const quiet = { log: () => {}, sleep: async () => {} };

// Main CI of b2c5bdc3d, 2026-12-23: the run failed only because no macOS runner came.
const starvedCi = [run(1, "completed", "failure"),
  [done("frontend"), done("backend"), done("installer (macos-latest)", "cancelled")]];
const greenIntegrity = [run(2, "completed", "success"), [done("accepted-patches")]];
const redCi = [run(1, "completed", "failure"), [done("frontend", "failure"), done("backend")]];

test("a starved macOS job does not hold the Mini build", async () => {
  const api = fakeApi({ ci: [starvedCi], "selfhost-integrity": [greenIntegrity] });
  assert.deepEqual(await waitForGates(api, SHA, quiet), { ci: 1, "selfhost-integrity": 2 });
});

test("the Mini build starts while CI still waits for a macOS runner", async () => {
  const api = fakeApi({
    ci: [
      [null, []],
      [run(1, "in_progress"), [done("frontend")]],
      [run(1, "in_progress"), [done("frontend"), running("backend")]],
      [run(1, "in_progress"), [done("frontend"), done("backend"), running("macos-runtime")]],
    ],
    "selfhost-integrity": [greenIntegrity],
  });
  let sleeps = 0;
  await waitForGates(api, SHA, { log: () => {}, sleep: async () => { sleeps += 1; } });
  assert.equal(sleeps, 3);
});

test("a failed, cancelled or missing check stops the Mini build", async () => {
  const integrity = { "selfhost-integrity": [greenIntegrity] };
  await assert.rejects(waitForGates(fakeApi({ ci: [redCi], ...integrity }), SHA, quiet), /frontend: failure/);
  const cancelled = [run(1, "completed", "cancelled"), [done("frontend"), done("backend", "cancelled")]];
  await assert.rejects(waitForGates(fakeApi({ ci: [cancelled], ...integrity }), SHA, quiet), /backend: cancelled/);
  const missing = [run(1, "completed", "cancelled"), [done("frontend")]];
  await assert.rejects(waitForGates(fakeApi({ ci: [missing], ...integrity }), SHA, quiet), /backend: missing/);
});

const stoppedMini = [run(9, "completed", "failure"), [done("checks", "failure"), done("images", "skipped")]];

test("a Mini build stopped by its checks reruns once they pass", async () => {
  const api = fakeApi({ "mini-selfhost": [stoppedMini], ci: [starvedCi], "selfhost-integrity": [greenIntegrity] });
  assert.equal((await rebuildMini(api, SHA)).rerun, true);
  assert.deepEqual(api.reruns, [9]);
});

test("a Mini build does not rerun without a reason to pass", async () => {
  const green = { ci: [starvedCi], "selfhost-integrity": [greenIntegrity] };
  const cases = {
    "checks still red": { "mini-selfhost": [stoppedMini], ...green, ci: [redCi] },
    "integrity still running": {
      "mini-selfhost": [stoppedMini], ...green,
      "selfhost-integrity": [[run(2, "in_progress"), [running("accepted-patches")]]],
    },
    "still waiting at its checks": { "mini-selfhost": [[run(9, "in_progress"), [running("checks")]]], ...green },
    "already built": { "mini-selfhost": [[run(9, "completed", "success"), [done("checks")]]], ...green },
    "cancelled by hand": { "mini-selfhost": [[run(9, "completed", "cancelled"), [done("checks", "cancelled")]]], ...green },
    "broken image": {
      "mini-selfhost": [[run(9, "completed", "failure"), [done("checks"), done("images", "failure")]]], ...green,
    },
    "never started": green,
  };
  for (const [name, answers] of Object.entries(cases)) {
    const api = fakeApi(answers);
    assert.equal((await rebuildMini(api, SHA)).rerun, false, name);
    assert.deepEqual(api.reruns, [], name);
  }
});

const goSuite = [done("backend"), ...GO_SUITE_JOBS.map((name) => done(name)),
  done("backend-handler-tests (1/2)"), done("backend-handler-tests (2/2)")];

test("a release adopts the Go suite main already ran", async () => {
  const starved = [...goSuite, done("installer (macos-latest)", "cancelled")];
  const api = fakeApi({ ci: [[run(1, "completed", "failure"), starved]] });
  assert.equal((await adoptGoSuite(api, SHA)).adopted, true);
});

test("a release runs the Go suite itself unless every part of it passed", async () => {
  for (const { name } of goSuite) {
    for (const conclusion of ["skipped", "failure", "cancelled"]) {
      const jobs = goSuite.map((job) => (job.name === name ? done(name, conclusion) : job));
      const result = await adoptGoSuite(fakeApi({ ci: [[run(1, "completed", "success"), jobs]] }), SHA);
      assert.equal(result.adopted, false, `${name} ${conclusion}`);
      assert.match(result.reason, new RegExp(name.replace(/[()/]/g, "\\$&")));
    }
    const absent = goSuite.filter((job) => job.name !== name);
    assert.equal((await adoptGoSuite(fakeApi({ ci: [[run(1, "completed", "success"), absent]] }), SHA)).adopted, false, name);
  }
  assert.equal((await adoptGoSuite(fakeApi({}), SHA)).adopted, false);
});

test("a run of another commit, branch or event is refused", async () => {
  const good = { ...run(1, "completed", "success"), head_sha: SHA, head_branch: "main", event: "push" };
  const answer = (entry) => createGateApi({
    token: "t", repository: "plotome/multica",
    fetchImpl: async (url) => {
      assert.match(url, /workflows\/ci\.yml\/runs\?branch=main&event=push&head_sha=a{40}&per_page=1$/);
      return new Response(JSON.stringify({ workflow_runs: entry ? [entry] : [] }));
    },
  }).getMainPushRun("ci", SHA);
  assert.equal((await answer(good)).id, 1);
  assert.equal(await answer(null), null);
  for (const change of [{ head_sha: "b".repeat(40) }, { head_branch: "x" }, { event: "schedule" }]) {
    await assert.rejects(answer({ ...good, ...change }), /not the main push run/);
  }
});

test("the workflows use these checks and the job names they rely on exist", () => {
  const read = (name) => readFileSync(new URL(`../.github/workflows/${name}`, import.meta.url), "utf8");
  const ci = read("ci.yml");
  for (const job of ["backend", "frontend", "backend-handler-tests", ...GO_SUITE_JOBS]) {
    assert.match(ci, new RegExp(`^  ${job}:$`, "m"), job);
  }
  assert.match(ci, /name: backend-handler-tests \(\$\{\{ matrix\.index \}\}\/\$\{\{ matrix\.total \}\}\)/);
  assert.match(read("selfhost-integrity.yml"), /^ {2}accepted-patches:$/m);
  assert.match(read("mini-selfhost.yml"), /^ {2}checks:$/m);
  assert.match(read("mini-selfhost.yml"), /selfhost-gates\.mjs wait "\$GITHUB_SHA"/);

  const rebuild = read("mini-selfhost-rebuild.yml");
  const watched = JSON.parse(/workflows: (\[.*\])/.exec(rebuild)[1]);
  const named = ["ci.yml", "selfhost-integrity.yml"].map((file) => /^name: (.+)$/m.exec(read(file))[1]);
  assert.deepEqual(watched, named);

  const release = read("release.yml");
  for (const step of ["Verify Go test wrapper", "Run migrations", "Run tests"]) {
    assert.match(release, new RegExp(`- name: ${step}\\n        if: steps\\.main_ci\\.outputs\\.adopted != 'true'`));
  }
  assert.doesNotMatch(/- name: Scan Go vulnerabilities[\s\S]*?run:/.exec(release)[0], /main_ci/);
});
