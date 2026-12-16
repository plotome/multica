import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import {
  classifyAttemptJobs,
  formatSummary,
  isStarvedMacosJob,
  parseNonNegativeInt,
  runRetryLoop,
} from "./ci-macos-retry.mjs";

function job(overrides = {}) {
  return {
    name: "backend-tests",
    status: "completed",
    conclusion: "success",
    labels: ["ubuntu-latest"],
    runner_id: 1000001,
    runner_name: "GitHub Actions 1000001",
    steps: [{ name: "Checkout" }],
    ...overrides,
  };
}

function starvedMacos(name) {
  return job({
    name,
    conclusion: "cancelled",
    labels: ["macos-latest"],
    runner_id: 0,
    runner_name: "",
    steps: [],
  });
}

test("classifies pure macOS starvation (PR installer and scheduled full runs) as retryable", () => {
  const prRun = classifyAttemptJobs([
    job({ name: "changes" }),
    job({ name: "backend-tests" }),
    job({ name: "frontend" }),
    job({ name: "macos-runtime", conclusion: "skipped", labels: ["macos-latest"], runner_id: null, runner_name: null, steps: [] }),
    starvedMacos("installer (macos-latest)"),
    job({ name: "backend", conclusion: "failure" }),
  ]);
  assert.equal(prRun.retryable, true);
  assert.equal(prRun.reason, "macos_starvation_only");
  assert.deepEqual(prRun.starvedMacos, ["installer (macos-latest)"]);
  assert.deepEqual(prRun.aggregateGates, ["backend"]);
  assert.deepEqual(prRun.otherFailures, []);

  const scheduledRun = classifyAttemptJobs([
    job({ name: "changes" }),
    job({ name: "backend-tests" }),
    starvedMacos("macos-runtime"),
    starvedMacos("installer (macos-latest)"),
    job({ name: "backend", conclusion: "failure" }),
  ]);
  assert.equal(scheduledRun.retryable, true);
  assert.deepEqual(scheduledRun.starvedMacos, ["macos-runtime", "installer (macos-latest)"]);
});

test("rejects retry when any real test failed alongside or without macOS starvation", () => {
  const mixed = classifyAttemptJobs([
    job({ name: "changes" }),
    job({ name: "frontend-test", conclusion: "failure" }),
    job({ name: "frontend", conclusion: "failure" }),
    starvedMacos("installer (macos-latest)"),
    job({ name: "backend", conclusion: "failure" }),
  ]);
  assert.equal(mixed.retryable, false);
  assert.equal(mixed.reason, "non_starvation_failures");
  assert.deepEqual(mixed.otherFailures, ["frontend-test (failure)", "frontend (failure)"]);

  const realMacosFailure = classifyAttemptJobs([
    job({
      name: "installer (macos-latest)",
      conclusion: "failure",
      labels: ["macos-latest"],
      runner_id: 20001,
      runner_name: "GitHub Actions 20001",
      steps: [{ name: "Test shell installers" }],
    }),
    job({ name: "backend", conclusion: "failure" }),
  ]);
  assert.equal(realMacosFailure.retryable, false);
  assert.equal(realMacosFailure.reason, "non_starvation_failures");

  const cancelledAfterStart = classifyAttemptJobs([
    job({
      name: "macos-processtree",
      conclusion: "cancelled",
      labels: ["macos-latest"],
      runner_id: 20002,
      runner_name: "GitHub Actions 20002",
      steps: [{ name: "Set up job" }],
    }),
    job({ name: "backend", conclusion: "failure" }),
  ]);
  assert.equal(isStarvedMacosJob(cancelledAfterStart), false);
  assert.equal(cancelledAfterStart.retryable, false);
  assert.equal(cancelledAfterStart.reason, "non_starvation_failures");

  const nonMacosStarved = classifyAttemptJobs([
    job({
      name: "windows-execenv",
      conclusion: "cancelled",
      labels: ["windows-latest"],
      runner_id: 0,
      runner_name: "",
      steps: [],
    }),
    job({ name: "backend", conclusion: "failure" }),
  ]);
  assert.equal(nonMacosStarved.retryable, false);
  assert.equal(nonMacosStarved.reason, "non_starvation_failures");
});

test("fails closed on empty, passing, or incomplete job sets", () => {
  assert.equal(classifyAttemptJobs([]).reason, "no_jobs");
  assert.equal(classifyAttemptJobs([job({ name: "backend", status: "in_progress", conclusion: null })]).reason, "jobs_incomplete");
  assert.equal(classifyAttemptJobs([job({ name: "backend", conclusion: "failure" })]).reason, "no_starved_macos_jobs");
});

test("retries across multiple starved attempts up to MAX_RETRIES and stops on success", async () => {
  let attempt = 1;
  const reruns = [];
  const sleeps = [];
  const states = {
    1: { status: "completed", conclusion: "failure", jobs: [starvedMacos("installer (macos-latest)"), job({ name: "backend", conclusion: "failure" })] },
    2: { status: "completed", conclusion: "failure", jobs: [starvedMacos("installer (macos-latest)"), job({ name: "backend", conclusion: "failure" })] },
    3: { status: "completed", conclusion: "success", jobs: [job({ name: "installer (macos-latest)", labels: ["macos-latest"] }), job({ name: "backend" })] },
  };
  let pollsAfterRerun = 0;

  const api = {
    async getWorkflowRun() {
      // Simulate the rerun staying queued for one poll before completing.
      if (pollsAfterRerun === 1) {
        pollsAfterRerun += 1;
        return {
          id: 99,
          event: "pull_request",
          head_branch: "selfhost/demo",
          head_sha: "abc123",
          status: "in_progress",
          conclusion: null,
          run_attempt: attempt,
          pull_requests: [{ number: 105 }],
        };
      }
      return {
        id: 99,
        event: "pull_request",
        head_branch: "selfhost/demo",
        head_sha: "abc123",
        status: states[attempt].status,
        conclusion: states[attempt].conclusion,
        run_attempt: attempt,
        pull_requests: [{ number: 105 }],
      };
    },
    async listAttemptJobs(_runId, n) {
      return states[n].jobs;
    },
    async getPullRequest() {
      return { number: 105, state: "open", head: { sha: "abc123" } };
    },
    async rerunFailedJobs(runId) {
      reruns.push(runId);
      attempt += 1;
      pollsAfterRerun = 1;
    },
  };

  const result = await runRetryLoop({
    api,
    runId: 99,
    expectedAttempt: 1,
    maxRetries: 6,
    retryDelaySeconds: 720,
    pollIntervalSeconds: 60,
    sleep: async (s) => { sleeps.push(s); },
    log: () => {},
  });

  assert.equal(result.outcome, "succeeded");
  assert.equal(result.initialAttempt, 1);
  assert.equal(result.finalAttempt, 3);
  assert.equal(result.retriesTriggered, 2);
  assert.deepEqual(reruns, [99, 99]);
  assert.equal(sleeps.filter((s) => s === 720).length, 2);
  assert.match(formatSummary(result), /succeeded/);
});

test("stops when retry budget is exhausted and never exceeds MAX_RETRIES", async () => {
  let attempt = 1;
  let rerunCalls = 0;

  const api = {
    async getWorkflowRun() {
      return {
        id: 100,
        event: "schedule",
        head_branch: "main",
        head_sha: "deadbeef",
        status: "completed",
        conclusion: "failure",
        run_attempt: attempt,
        pull_requests: [],
      };
    },
    async listAttemptJobs() {
      return [starvedMacos("macos-runtime"), job({ name: "backend", conclusion: "failure" })];
    },
    async rerunFailedJobs() {
      rerunCalls += 1;
      attempt += 1;
    },
  };

  const result = await runRetryLoop({
    api,
    runId: 100,
    expectedAttempt: 1,
    maxRetries: 2,
    retryDelaySeconds: 0,
    pollIntervalSeconds: 0,
    sleep: async () => {},
    log: () => {},
  });

  assert.equal(result.outcome, "exhausted");
  assert.equal(result.reason, "max_retries_reached");
  assert.equal(result.finalAttempt, 3);
  assert.equal(result.retriesTriggered, 2);
  assert.equal(rerunCalls, 2);
});

test("stops immediately when a subsequent attempt reveals a real test failure", async () => {
  let attempt = 1;
  let rerunCalls = 0;

  const api = {
    async getWorkflowRun() {
      return {
        id: 101,
        event: "push",
        head_branch: "main",
        head_sha: "beef01",
        status: "completed",
        conclusion: "failure",
        run_attempt: attempt,
        pull_requests: [],
      };
    },
    async listAttemptJobs(_runId, n) {
      if (n === 1) {
        return [starvedMacos("installer (macos-latest)"), job({ name: "backend", conclusion: "failure" })];
      }
      return [
        job({ name: "installer (macos-latest)", conclusion: "failure", labels: ["macos-latest"] }),
        job({ name: "backend", conclusion: "failure" }),
      ];
    },
    async rerunFailedJobs() {
      rerunCalls += 1;
      attempt += 1;
    },
  };

  const result = await runRetryLoop({
    api,
    runId: 101,
    expectedAttempt: 1,
    maxRetries: 6,
    retryDelaySeconds: 0,
    pollIntervalSeconds: 0,
    sleep: async () => {},
    log: () => {},
  });

  assert.equal(result.outcome, "not_retryable");
  assert.equal(result.reason, "non_starvation_failures");
  assert.equal(result.finalAttempt, 2);
  assert.equal(rerunCalls, 1);
});

test("aborts retry when PR head SHA changes or PR closes during the delay", async () => {
  let prHead = "oldsha";
  let rerunCalls = 0;

  const api = {
    async getWorkflowRun() {
      return {
        id: 102,
        event: "pull_request",
        head_branch: "selfhost/demo",
        head_sha: "oldsha",
        status: "completed",
        conclusion: "failure",
        run_attempt: 1,
        pull_requests: [{ number: 42 }],
      };
    },
    async listAttemptJobs() {
      return [starvedMacos("installer (macos-latest)"), job({ name: "backend", conclusion: "failure" })];
    },
    async getPullRequest() {
      return { number: 42, state: "open", head: { sha: prHead } };
    },
    async rerunFailedJobs() {
      rerunCalls += 1;
    },
  };

  const result = await runRetryLoop({
    api,
    runId: 102,
    expectedAttempt: 1,
    maxRetries: 6,
    retryDelaySeconds: 720,
    sleep: async () => { prHead = "newsha"; },
    log: () => {},
  });

  assert.equal(result.outcome, "superseded");
  assert.equal(result.reason, "pr_head_changed");
  assert.equal(rerunCalls, 0);
});

test("skips duplicate workflow_run trigger when a newer attempt already exists", async () => {
  let rerunCalls = 0;
  const api = {
    async getWorkflowRun() {
      return {
        id: 103,
        event: "pull_request",
        head_branch: "selfhost/demo",
        head_sha: "sha1",
        status: "completed",
        conclusion: "failure",
        run_attempt: 3,
        pull_requests: [{ number: 105 }],
      };
    },
    async rerunFailedJobs() {
      rerunCalls += 1;
    },
  };

  const result = await runRetryLoop({
    api,
    runId: 103,
    expectedAttempt: 2,
    maxRetries: 6,
    retryDelaySeconds: 0,
    sleep: async () => {},
    log: () => {},
  });

  assert.equal(result.outcome, "superseded");
  assert.equal(result.reason, "attempt_already_advanced");
  assert.equal(rerunCalls, 0);
});

test("dry-run classifies without calling rerunFailedJobs and validates integer parsing", async () => {
  let rerunCalls = 0;
  const api = {
    async getWorkflowRun() {
      return {
        id: 104,
        event: "schedule",
        head_branch: "main",
        head_sha: "sha2",
        status: "completed",
        conclusion: "failure",
        run_attempt: 1,
        pull_requests: [],
      };
    },
    async listAttemptJobs() {
      return [starvedMacos("macos-runtime"), job({ name: "backend", conclusion: "failure" })];
    },
    async rerunFailedJobs() {
      rerunCalls += 1;
    },
  };

  const result = await runRetryLoop({
    api,
    runId: 104,
    maxRetries: 6,
    retryDelaySeconds: 720,
    dryRun: true,
    log: () => {},
  });

  assert.equal(result.outcome, "dry_run");
  assert.equal(result.nextAttempt, 2);
  assert.equal(rerunCalls, 0);

  assert.equal(parseNonNegativeInt("6", "MAX_RETRIES"), 6);
  assert.throws(() => parseNonNegativeInt("-1", "MAX_RETRIES"), /Invalid integer/);
  assert.throws(() => parseNonNegativeInt("0", "RUN_ID", { min: 1 }), /must be >= 1/);
});

test("retries cancelled CI run when backend waived macOS starvation, but skips manual workflow cancels", async () => {
  // 1. Waived macOS starvation: backend ran & succeeded, overall run conclusion is cancelled.
  let rerunCalls = 0;
  let attempt = 1;
  const waivedApi = {
    async getWorkflowRun() {
      return {
        id: 201,
        event: "push",
        head_branch: "main",
        head_sha: "abc999",
        status: "completed",
        conclusion: attempt === 1 ? "cancelled" : "success",
        run_attempt: attempt,
        pull_requests: [],
      };
    },
    async listAttemptJobs() {
      return [
        job({ name: "changes" }),
        job({ name: "installer (ubuntu-latest)" }),
        job({ name: "installer (windows-latest)", labels: ["windows-latest"] }),
        starvedMacos("installer (macos-latest)"),
        job({ name: "backend", conclusion: "success" }),
      ];
    },
    async rerunFailedJobs() {
      rerunCalls += 1;
      attempt += 1;
    },
  };
  const waivedRes = await runRetryLoop({
    api: waivedApi,
    runId: 201,
    expectedAttempt: 1,
    maxRetries: 6,
    retryDelaySeconds: 0,
    pollIntervalSeconds: 0,
    sleep: async () => {},
    log: () => {},
  });
  assert.equal(waivedRes.outcome, "succeeded");
  assert.equal(rerunCalls, 1);

  // 2. Manual workflow cancellation: backend was skipped because !cancelled() was false.
  let manualReruns = 0;
  const manualApi = {
    async getWorkflowRun() {
      return {
        id: 202,
        event: "push",
        head_branch: "main",
        head_sha: "def999",
        status: "completed",
        conclusion: "cancelled",
        run_attempt: 1,
        pull_requests: [],
      };
    },
    async listAttemptJobs() {
      return [
        job({ name: "changes" }),
        starvedMacos("installer (macos-latest)"),
        job({ name: "backend", conclusion: "skipped", runner_id: null, runner_name: null, steps: [] }),
      ];
    },
    async rerunFailedJobs() {
      manualReruns += 1;
    },
  };
  const manualRes = await runRetryLoop({
    api: manualApi,
    runId: 202,
    expectedAttempt: 1,
    maxRetries: 6,
    retryDelaySeconds: 0,
    sleep: async () => {},
    log: () => {},
  });
  assert.equal(manualRes.outcome, "not_retryable");
  assert.equal(manualRes.reason, "workflow_cancelled_before_gate");
  assert.equal(manualReruns, 0);
});

test("workflow declares single-place retry config and safe permissions", () => {
  const workflow = readFileSync(new URL("../.github/workflows/ci-macos-retry.yml", import.meta.url), "utf8");
  assert.match(workflow, /workflows:\s*\["CI"\]/);
  assert.match(workflow, /MAX_RETRIES:\s*"6"/);
  assert.match(workflow, /RETRY_DELAY_SECONDS:\s*"720"/);
  assert.match(workflow, /actions:\s*write/);
  assert.match(workflow, /github\.repository == 'plotome\/multica'/);
  assert.match(workflow, /conclusion == 'cancelled'/);
  assert.match(workflow, /node scripts\/ci-macos-retry\.mjs/);
});
