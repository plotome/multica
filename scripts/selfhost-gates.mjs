#!/usr/bin/env node
// Reads the checks a main commit already has, for the three workflows that
// depend on them:
//   wait    mini-selfhost.yml: block until the aggregate checks pass.
//   rebuild mini-selfhost-rebuild.yml: rerun a Mini build that stopped at those
//           checks, once a CI rerun has made them pass.
//   adopt   release.yml: whether CI already ran the whole Go suite on a commit.
import { appendFileSync, realpathSync } from "node:fs";
import { fileURLToPath } from "node:url";

import { createGitHubApi } from "./ci-macos-retry.mjs";

// The checks branch protection requires, not whole-run conclusions: a run also
// fails when GitHub never assigns a macOS runner, which `backend` already waives.
export const GATES = {
  ci: ["backend", "frontend"],
  "selfhost-integrity": ["accepted-patches"],
};
export const MINI_WORKFLOW = "mini-selfhost";
const MINI_CHECKS_JOB = "checks";

// Together these jobs run what `test-go.sh --race` runs. `backend` alone is not
// enough: it also passes when a commit touched no Go code and they were skipped.
export const GO_SUITE_JOBS = ["backend-tests", "backend-agent-tests", "backend-migrate-tests"];
const HANDLER_SHARD = /^backend-handler-tests \((\d+)\/(\d+)\)$/;

export function gateState(run, jobs, names) {
  const waiting = [];
  for (const name of names) {
    const job = jobs.find((entry) => entry.name === name);
    if (job?.status === "completed") {
      if (job.conclusion !== "success") return { state: "failed", detail: `${name}: ${job.conclusion}` };
    } else if (run.status === "completed") {
      return { state: "failed", detail: `${name}: ${job ? job.status : "missing"} in a finished run` };
    } else {
      waiting.push(name);
    }
  }
  return waiting.length > 0
    ? { state: "pending", detail: `waiting for ${waiting.join(", ")}` }
    : { state: "passed", detail: names.join(", ") };
}

export async function readGate(api, sha, workflow) {
  const run = await api.getMainPushRun(workflow, sha);
  if (!run) return { state: "pending", detail: `no ${workflow} run yet`, run: null };
  const jobs = await api.listAttemptJobs(run.id, run.run_attempt);
  return { ...gateState(run, jobs, GATES[workflow]), run };
}

export async function waitForGates(api, sha, {
  pollSeconds = 30,
  sleep = (seconds) => new Promise((resolve) => setTimeout(resolve, seconds * 1000)),
  log = console.log,
} = {}) {
  const runs = {};
  for (const workflow of Object.keys(GATES)) {
    let last = "";
    while (true) {
      const gate = await readGate(api, sha, workflow);
      const line = `${workflow}: ${gate.state} (${gate.detail}) ${gate.run?.html_url ?? ""}`.trim();
      if (line !== last) log(line);
      last = line;
      if (gate.state === "failed") throw new Error(line);
      if (gate.state === "passed") {
        runs[workflow] = gate.run.id;
        break;
      }
      await sleep(pollSeconds);
    }
  }
  return runs;
}

export async function rebuildMini(api, sha) {
  const mini = await api.getMainPushRun(MINI_WORKFLOW, sha);
  if (!mini) return { rerun: false, reason: "no Mini build for this commit" };
  // A build still waiting at its checks picks the new result up by itself.
  if (mini.status !== "completed" || mini.conclusion !== "failure") {
    return { rerun: false, reason: `Mini build is ${mini.conclusion ?? mini.status}` };
  }
  const jobs = await api.listAttemptJobs(mini.id, mini.run_attempt);
  // Only a build that never started. A broken image or CLI build needs a fix.
  if (jobs.find((job) => job.name === MINI_CHECKS_JOB)?.conclusion !== "failure") {
    return { rerun: false, reason: "Mini build failed after its checks" };
  }
  for (const workflow of Object.keys(GATES)) {
    const gate = await readGate(api, sha, workflow);
    if (gate.state !== "passed") {
      return { rerun: false, reason: `${workflow} is ${gate.state} (${gate.detail})` };
    }
  }
  await api.rerunFailedJobs(mini.id);
  return { rerun: true, reason: `checks pass now; rerunning ${mini.html_url}` };
}

export async function adoptGoSuite(api, sha) {
  const run = await api.getMainPushRun("ci", sha);
  if (!run) return { adopted: false, reason: "no main CI run for this commit" };
  const jobs = await api.listAttemptJobs(run.id, run.run_attempt);
  const passed = (name) => jobs.some((job) => job.name === name && job.conclusion === "success");
  const missing = ["backend", ...GO_SUITE_JOBS].filter((name) => !passed(name));
  const shards = jobs.map((job) => HANDLER_SHARD.exec(job.name)).filter(Boolean);
  const total = shards.length > 0 ? Number(shards[0][2]) : 1;
  for (let index = 1; index <= total; index += 1) {
    const name = `backend-handler-tests (${index}/${total})`;
    if (!passed(name)) missing.push(name);
  }
  return missing.length > 0
    ? { adopted: false, reason: `not passed in ${run.html_url}: ${missing.join(", ")}` }
    : { adopted: true, reason: `Go suite passed in ${run.html_url}` };
}

export function createGateApi(options) {
  const api = createGitHubApi(options);
  return {
    ...api,
    async getMainPushRun(workflow, sha) {
      const run = await api.getLatestWorkflowRun(`${workflow}.yml`, {
        branch: "main", event: "push", head_sha: sha,
      });
      if (run && (run.head_sha !== sha || run.head_branch !== "main" || run.event !== "push")) {
        throw new Error(`${run.html_url} is not the main push run of ${sha}`);
      }
      return run;
    },
  };
}

function output(values) {
  for (const [key, value] of Object.entries(values)) {
    console.log(`${key}=${value}`);
    if (process.env.GITHUB_OUTPUT) appendFileSync(process.env.GITHUB_OUTPUT, `${key}=${value}\n`);
  }
}

async function main([mode, sha]) {
  if (!/^[0-9a-f]{40}$/.test(sha ?? "")) throw new Error("usage: selfhost-gates.mjs wait|rebuild|adopt <full sha>");
  const api = createGateApi({ token: process.env.GITHUB_TOKEN, repository: process.env.GITHUB_REPOSITORY });
  if (mode === "wait") output(await waitForGates(api, sha));
  else if (mode === "rebuild") output(await rebuildMini(api, sha));
  else if (mode === "adopt") output(await adoptGoSuite(api, sha));
  else throw new Error(`unknown mode: ${mode}`);
}

if (process.argv[1] && realpathSync(process.argv[1]) === realpathSync(fileURLToPath(import.meta.url))) {
  main(process.argv.slice(2)).catch((error) => {
    console.error(error?.message ?? String(error));
    process.exitCode = 1;
  });
}
