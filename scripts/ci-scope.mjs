#!/usr/bin/env node
// Path filtering and aggregate gates share this fail-closed decision contract.
// On plotome/multica the aggregate `backend` and `frontend` jobs that run
// `gate`, plus `accepted-patches`, are main's required status checks. Renaming
// one needs the branch protection updated, or auto-merge waits on a check that
// never reports.
import { execFileSync } from "node:child_process";
import { appendFileSync, readFileSync, realpathSync } from "node:fs";
import { matchesGlob } from "node:path";
import { fileURLToPath } from "node:url";
import { createGitHubApi, isStarvedMacosJob, parseNonNegativeInt } from "./ci-macos-retry.mjs";

export const filters = JSON.parse(
  readFileSync(new URL("../.github/ci-paths.json", import.meta.url), "utf8"),
);

// Only macOS-bearing jobs may be waived when GitHub cancels them before
// assigning a runner (empty runner_name, runner_id 0, zero steps). Matrix jobs
// must still prove every non-macOS leg succeeded.
export const MACOS_STARVATION_WAIVER_JOBS = {
  "macos-runtime": { requiredNonMacos: [] },
  "macos-processtree": { requiredNonMacos: [] },
  installer: { requiredNonMacos: ["installer (ubuntu-latest)", "installer (windows-latest)"] },
};

// Non-server paths (daemon, CLI, backfill tools, testutil) excluded from
// PR-side browser E2E once Merge Queue guards main. Verified against
// `go list -deps ./cmd/server ./cmd/migrate` by server/internal/extension/e2e_scope_test.go.
export const e2ePrExcludes = JSON.parse(
  readFileSync(new URL("../.github/ci-e2e-exclude.json", import.meta.url), "utf8"),
);

export function decideScopes(event, filtered, changedFiles = null) {
  const full = event === "schedule" || event === "workflow_dispatch";
  const allScopes = full || event === "merge_group";
  if (!allScopes && event !== "push" && event !== "pull_request") {
    throw new Error(`Unsupported CI event: ${event}`);
  }
  const outputs = { full: String(full) };
  for (const scope of Object.keys(filters)) {
    if (!allScopes && filtered[scope] !== "true" && filtered[scope] !== "false") {
      throw new Error(`Missing or invalid path-filter result: ${scope}`);
    }
    outputs[scope] = allScopes ? "true" : filtered[scope];
  }
  // Narrow PR-side E2E only when we have the exact PR file list and every
  // changed file matching `e2e` lives under an excluded non-server directory.
  // Any missing/empty list fails closed to `filtered.e2e`. Merge queue and
  // main pushes always keep the full `e2e` filter.
  if (event === "pull_request" && outputs.e2e === "true" && Array.isArray(changedFiles) && changedFiles.length > 0) {
    const remaining = changedFiles.filter(
      (file) => !e2ePrExcludes.some((pattern) => matchesGlob(file, pattern)),
    );
    const triggersE2E = remaining.some(
      (file) => filters.e2e.some((pattern) => matchesGlob(file, pattern)),
    );
    if (!triggersE2E) {
      outputs.e2e = "false";
    }
  }
  // Product builds already install dependencies and run the shared checks.
  // Only allocate a separate runner when quality is the sole frontend work.
  outputs.quality_only = String(outputs.quality === "true" && outputs.frontend === "false");
  return outputs;
}

function readPullRequestChangedFiles() {
  try {
    const out = execFileSync("git", ["diff", "--name-only", "HEAD^1", "HEAD"], {
      encoding: "utf8",
      stdio: ["ignore", "pipe", "ignore"],
    });
    const files = out.split("\n").map((line) => line.trim()).filter(Boolean);
    return files.length > 0 ? files : null;
  } catch {
    return null;
  }
}

function collectGateMismatches(needs, jobScopes) {
  if (needs.changes?.result !== "success") {
    throw new Error("Path filtering did not succeed");
  }
  const mismatches = [];
  for (const [job, scope] of Object.entries(jobScopes)) {
    const selected = needs.changes.outputs?.[scope];
    if (selected !== "true" && selected !== "false") {
      throw new Error(`Missing or invalid scope: ${scope}`);
    }
    const expected = selected === "true" ? "success" : "skipped";
    const actual = needs[job]?.result;
    if (actual !== expected) {
      mismatches.push({ job, expected, actual });
    }
  }
  // A newly added dependency must have a declared scope before the gate can pass.
  for (const job of Object.keys(needs)) {
    if (job !== "changes" && !Object.hasOwn(jobScopes, job)) {
      throw new Error(`Unchecked dependency: ${job}`);
    }
  }
  return mismatches;
}

export function checkGate(needs, jobScopes) {
  const mismatches = collectGateMismatches(needs, jobScopes);
  if (mismatches.length > 0) {
    const { job, expected, actual } = mismatches[0];
    throw new Error(`${job}: expected ${expected}, got ${actual ?? "missing"}`);
  }
}

function matchingAttemptJobs(jobs, logicalJob) {
  if (logicalJob === "installer") {
    return jobs.filter((job) => job?.name === "installer" || job?.name?.startsWith("installer ("));
  }
  return jobs.filter((job) => job?.name === logicalJob);
}

// GitHub reports a job cancelled before any runner picked it up as
// `abandoned` in the `needs` context, while the jobs API still says
// `cancelled`. The attempt-job check below is the actual starvation proof.
const UNSCHEDULED_NEEDS_RESULTS = new Set(["cancelled", "abandoned"]);

function assertWaivableMismatches(mismatches) {
  for (const { job, expected, actual } of mismatches) {
    if (!(expected === "success" && UNSCHEDULED_NEEDS_RESULTS.has(actual)
      && Object.hasOwn(MACOS_STARVATION_WAIVER_JOBS, job))) {
      throw new Error(`${job}: expected ${expected}, got ${actual ?? "missing"}`);
    }
  }
}

export function evaluateMacosStarvationWaiver({ needs, jobScopes, jobs }) {
  const mismatches = collectGateMismatches(needs, jobScopes);
  if (mismatches.length === 0) {
    return { waivedJobs: [] };
  }

  assertWaivableMismatches(mismatches);

  if (!Array.isArray(jobs) || jobs.length === 0) {
    throw new Error("macOS starvation waiver requires non-empty GitHub attempt jobs");
  }

  const waivedJobs = [];
  for (const { job: logicalJob } of mismatches) {
    const matched = matchingAttemptJobs(jobs, logicalJob);
    if (matched.length === 0) {
      throw new Error(`${logicalJob}: no matching jobs found in attempt to verify macOS starvation`);
    }

    const incomplete = matched.filter((entry) => entry?.status !== "completed");
    if (incomplete.length > 0) {
      throw new Error(`${logicalJob}: matching job not completed (${incomplete.map((j) => j.name).join(", ")})`);
    }

    const requiredNonMacos = MACOS_STARVATION_WAIVER_JOBS[logicalJob].requiredNonMacos;
    for (const requiredName of requiredNonMacos) {
      const leg = matched.find((entry) => entry.name === requiredName);
      if (!leg || leg.conclusion !== "success") {
        throw new Error(`${logicalJob}: non-macOS matrix leg ${requiredName} did not succeed (got ${leg?.conclusion ?? "missing"})`);
      }
    }

    const starvedInGroup = [];
    for (const entry of matched) {
      if (entry.conclusion === "success") {
        continue;
      }
      if (!isStarvedMacosJob(entry)) {
        throw new Error(
          `${logicalJob}: ${entry.name} is not unscheduled macOS starvation `
          + `(conclusion=${entry.conclusion ?? "unknown"}, runner=${entry.runner_name || "none"}, `
          + `steps=${Array.isArray(entry.steps) ? entry.steps.length : 0})`,
        );
      }
      starvedInGroup.push(entry.name);
    }

    if (starvedInGroup.length === 0) {
      throw new Error(`${logicalJob}: expected at least one starved macOS job`);
    }
    waivedJobs.push(...starvedInGroup);
  }

  return { waivedJobs };
}

export async function runGate({
  needs,
  jobScopes,
  allowMacosWaiver = false,
  fetchAttemptJobs = null,
  summaryPath = null,
  log = (message) => console.log(message),
}) {
  const mismatches = collectGateMismatches(needs, jobScopes);
  if (mismatches.length === 0) {
    log("All selected CI jobs succeeded; only unselected jobs were skipped.");
    return { waivedJobs: [] };
  }

  if (!allowMacosWaiver) {
    const { job, expected, actual } = mismatches[0];
    throw new Error(`${job}: expected ${expected}, got ${actual ?? "missing"}`);
  }

  assertWaivableMismatches(mismatches);

  if (typeof fetchAttemptJobs !== "function") {
    throw new Error("macOS starvation waiver enabled without attempt-jobs fetcher");
  }

  const jobs = await fetchAttemptJobs();
  const { waivedJobs } = evaluateMacosStarvationWaiver({ needs, jobScopes, jobs });
  const zhNotice = `macOS 未执行：排不上机器（已豁免：${waivedJobs.join(", ")}；runner_name 为空且 0 steps，其余必需检查均已通过）`;
  const enNotice = `macOS skipped (unscheduled runner starvation waived): ${waivedJobs.join(", ")}`;
  log(zhNotice);
  log(enNotice);
  if (summaryPath) {
    appendFileSync(summaryPath, `> **${zhNotice}**\n>\n> ${enNotice}\n\n`);
  }
  return { waivedJobs };
}

async function main() {
  switch (process.argv[2]) {
    case "decide": {
      const changedFiles = process.env.EVENT_NAME === "pull_request" ? readPullRequestChangedFiles() : null;
      const outputs = decideScopes(process.env.EVENT_NAME, JSON.parse(process.env.FILTER_RESULTS), changedFiles);
      appendFileSync(process.env.GITHUB_OUTPUT,
        Object.entries(outputs).map(([key, value]) => `${key}=${value}\n`).join(""));
      break;
    }
    case "gate": {
      const needs = JSON.parse(process.env.NEEDS_JSON);
      const jobScopes = JSON.parse(process.env.JOB_SCOPES);
      const allowMacosWaiver = String(process.env.ALLOW_MACOS_STARVATION_WAIVER ?? "").trim().toLowerCase() === "true";
      const fetchAttemptJobs = allowMacosWaiver
        ? async () => {
          const runId = parseNonNegativeInt(process.env.GITHUB_RUN_ID, "GITHUB_RUN_ID", { min: 1 });
          const attempt = parseNonNegativeInt(process.env.GITHUB_RUN_ATTEMPT ?? "1", "GITHUB_RUN_ATTEMPT", { min: 1 });
          const api = createGitHubApi({
            token: process.env.GITHUB_TOKEN,
            repository: process.env.GITHUB_REPOSITORY,
          });
          return api.listAttemptJobs(runId, attempt);
        }
        : null;
      await runGate({
        needs,
        jobScopes,
        allowMacosWaiver,
        fetchAttemptJobs,
        summaryPath: process.env.GITHUB_STEP_SUMMARY || null,
      });
      break;
    }
    default:
      throw new Error("Usage: node scripts/ci-scope.mjs decide|gate");
  }
}

if (process.argv[1] && realpathSync(process.argv[1]) === realpathSync(fileURLToPath(import.meta.url))) {
  main().catch((error) => {
    console.error(error.message);
    process.exitCode = 1;
  });
}
