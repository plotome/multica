#!/usr/bin/env node
// Automatically retries failed CI runs when failure is caused exclusively by
// GitHub-hosted macOS runner queue starvation (cancelled with no runner and
// zero executed steps). Real test failures are never retried.
import { appendFileSync } from "node:fs";
import { realpathSync } from "node:fs";
import { fileURLToPath } from "node:url";

export const PASSING_CONCLUSIONS = new Set(["success", "skipped", "neutral"]);
export const ALLOWED_AGGREGATE_GATES = new Set(["backend"]);

export function isMacosJob(job) {
  return Array.isArray(job?.labels)
    && job.labels.some((label) => typeof label === "string" && label.toLowerCase().startsWith("macos"));
}

export function isStarvedMacosJob(job) {
  if (!isMacosJob(job)) return false;
  if (job.status !== "completed" || job.conclusion !== "cancelled") return false;
  const hasRunnerName = typeof job.runner_name === "string" && job.runner_name.trim().length > 0;
  const hasRunnerId = typeof job.runner_id === "number" && job.runner_id > 0;
  const hasSteps = Array.isArray(job.steps) && job.steps.length > 0;
  return !hasRunnerName && !hasRunnerId && !hasSteps;
}

export function classifyAttemptJobs(jobs, {
  allowedAggregateGates = ALLOWED_AGGREGATE_GATES,
  requireBackendRan = false,
} = {}) {
  if (!Array.isArray(jobs) || jobs.length === 0) {
    return {
      retryable: false,
      reason: "no_jobs",
      starvedMacos: [],
      aggregateGates: [],
      otherFailures: [],
    };
  }

  const incomplete = jobs.filter((job) => job?.status !== "completed");
  if (incomplete.length > 0) {
    return {
      retryable: false,
      reason: "jobs_incomplete",
      starvedMacos: [],
      aggregateGates: [],
      otherFailures: incomplete.map((job) => `${job?.name ?? "unknown"} (${job?.status ?? "unknown"})`),
    };
  }

  if (requireBackendRan) {
    const backendJob = jobs.find((job) => job?.name === "backend");
    const backendRan = Boolean(
      backendJob
      && backendJob.status === "completed"
      && (backendJob.conclusion === "success" || backendJob.conclusion === "failure")
      && typeof backendJob.runner_id === "number"
      && backendJob.runner_id > 0,
    );
    if (!backendRan) {
      return {
        retryable: false,
        reason: "workflow_cancelled_before_gate",
        starvedMacos: [],
        aggregateGates: [],
        otherFailures: [
          backendJob
            ? `backend (${backendJob.conclusion ?? "unknown"})`
            : "backend (missing)",
        ],
      };
    }
  }

  const starvedMacos = [];
  const aggregateGates = [];
  const otherFailures = [];

  for (const job of jobs) {
    if (PASSING_CONCLUSIONS.has(job.conclusion)) {
      continue;
    }
    if (isStarvedMacosJob(job)) {
      starvedMacos.push(job.name);
      continue;
    }
    if (allowedAggregateGates.has(job.name) && job.conclusion === "failure") {
      aggregateGates.push(job.name);
      continue;
    }
    otherFailures.push(`${job.name} (${job.conclusion ?? "unknown"})`);
  }

  if (otherFailures.length > 0) {
    return {
      retryable: false,
      reason: "non_starvation_failures",
      starvedMacos,
      aggregateGates,
      otherFailures,
    };
  }

  if (starvedMacos.length === 0) {
    return {
      retryable: false,
      reason: "no_starved_macos_jobs",
      starvedMacos,
      aggregateGates,
      otherFailures,
    };
  }

  return {
    retryable: true,
    reason: "macos_starvation_only",
    starvedMacos,
    aggregateGates,
    otherFailures,
  };
}

export function parseNonNegativeInt(raw, name, { min = 0 } = {}) {
  const text = String(raw ?? "").trim();
  if (!/^\d+$/.test(text)) {
    throw new Error(`Invalid integer for ${name}: ${JSON.stringify(raw)}`);
  }
  const value = Number.parseInt(text, 10);
  if (!Number.isSafeInteger(value) || value < min) {
    throw new Error(`${name} must be >= ${min}, got ${value}`);
  }
  return value;
}

export async function checkPullRequestFreshness(api, run) {
  if (run.event !== "pull_request") {
    return { fresh: true, reason: "non_pr_event" };
  }

  const prNumbers = Array.isArray(run.pull_requests)
    ? run.pull_requests.map((pr) => pr?.number).filter((n) => Number.isInteger(n) && n > 0)
    : [];

  if (prNumbers.length > 0) {
    let sawOpen = false;
    for (const number of prNumbers) {
      const pr = await api.getPullRequest(number);
      if (pr.state === "open") {
        sawOpen = true;
        if (pr.head?.sha === run.head_sha) {
          return { fresh: true, reason: "pr_head_matches", prNumber: number };
        }
      }
    }
    return {
      fresh: false,
      reason: sawOpen ? "pr_head_changed" : "pr_not_open",
      prNumbers,
    };
  }

  const headOwner = run.head_repository?.owner?.login;
  if (!headOwner || !run.head_branch) {
    return { fresh: false, reason: "pr_metadata_missing" };
  }

  const openPrs = await api.listOpenPullRequestsByHead(headOwner, run.head_branch);
  const matching = openPrs.find((pr) => pr.head?.sha === run.head_sha);
  if (matching) {
    return { fresh: true, reason: "pr_head_matches", prNumber: matching.number };
  }
  return {
    fresh: false,
    reason: openPrs.length > 0 ? "pr_head_changed" : "pr_not_open",
  };
}

export async function runRetryLoop({
  api,
  runId,
  expectedAttempt = null,
  maxRetries,
  retryDelaySeconds,
  pollIntervalSeconds = 60,
  maxWaitForAttemptSeconds = 600,
  dryRun = false,
  sleep = (seconds) => new Promise((resolve) => setTimeout(resolve, seconds * 1000)),
  now = () => Date.now(),
  log = (message) => console.log(message),
}) {
  let run = await api.getWorkflowRun(runId);
  const initialAttempt = run.run_attempt;
  const attempts = [];
  let retriesTriggered = 0;

  const finish = (outcome, reason, extra = {}) => ({
    runId,
    event: run.event,
    headBranch: run.head_branch,
    headSha: run.head_sha,
    initialAttempt,
    finalAttempt: run.run_attempt,
    maxRetries,
    retryDelaySeconds,
    retriesTriggered,
    outcome,
    reason,
    attempts,
    ...extra,
  });

  if (expectedAttempt !== null && run.run_attempt > expectedAttempt) {
    log(`Run ${runId} already at attempt ${run.run_attempt} (expected ${expectedAttempt}); skipping.`);
    return finish("superseded", "attempt_already_advanced");
  }

  while (true) {
    if (run.status !== "completed") {
      log(`Run ${runId} attempt ${run.run_attempt} is ${run.status}, not completed; stopping.`);
      return finish("skipped", "run_not_completed");
    }

    if (run.conclusion === "success") {
      log(`Run ${runId} attempt ${run.run_attempt} succeeded after ${retriesTriggered} auto-retry(s).`);
      return finish("succeeded", "run_succeeded");
    }

    if (run.conclusion !== "failure" && run.conclusion !== "cancelled") {
      log(`Run ${runId} attempt ${run.run_attempt} concluded with ${run.conclusion}; stopping.`);
      return finish("skipped", `conclusion_${run.conclusion ?? "unknown"}`);
    }

    const jobs = await api.listAttemptJobs(runId, run.run_attempt);
    const classification = classifyAttemptJobs(jobs, {
      requireBackendRan: run.conclusion === "cancelled",
    });
    attempts.push({
      attempt: run.run_attempt,
      conclusion: run.conclusion,
      retryable: classification.retryable,
      reason: classification.reason,
      starvedMacos: classification.starvedMacos,
      aggregateGates: classification.aggregateGates,
      otherFailures: classification.otherFailures,
    });

    if (!classification.retryable) {
      log(
        `Run ${runId} attempt ${run.run_attempt} is NOT retryable (${classification.reason}): `
        + `otherFailures=${JSON.stringify(classification.otherFailures)}, `
        + `starvedMacos=${JSON.stringify(classification.starvedMacos)}`,
      );
      return finish("not_retryable", classification.reason);
    }

    const retriesUsed = Math.max(0, run.run_attempt - 1);
    if (retriesUsed >= maxRetries) {
      log(
        `Run ${runId} attempt ${run.run_attempt} exhausted retry budget `
        + `(retriesUsed=${retriesUsed}, maxRetries=${maxRetries}). Leaving run failed.`,
      );
      return finish("exhausted", "max_retries_reached");
    }

    const freshnessBefore = await checkPullRequestFreshness(api, run);
    if (!freshnessBefore.fresh) {
      log(`Run ${runId} skipped before delay: ${freshnessBefore.reason}.`);
      return finish("superseded", freshnessBefore.reason);
    }

    if (dryRun) {
      log(
        `[dry-run] Would wait ${retryDelaySeconds}s and trigger retry `
        + `${retriesUsed + 1}/${maxRetries} (attempt ${run.run_attempt + 1}) for run ${runId}.`,
      );
      return finish("dry_run", "would_retry", { nextAttempt: run.run_attempt + 1 });
    }

    log(
      `Run ${runId} attempt ${run.run_attempt} failed solely due to macOS starvation `
      + `(${classification.starvedMacos.join(", ")}). Waiting ${retryDelaySeconds}s before retry `
      + `${retriesUsed + 1}/${maxRetries} (attempt ${run.run_attempt + 1}).`,
    );
    if (retryDelaySeconds > 0) {
      await sleep(retryDelaySeconds);
    }

    const refreshed = await api.getWorkflowRun(runId);
    if (refreshed.run_attempt !== run.run_attempt) {
      run = refreshed;
      log(`Run ${runId} advanced to attempt ${run.run_attempt} during delay; stopping.`);
      return finish("superseded", "attempt_changed_during_delay");
    }
    if (refreshed.status !== "completed" || (refreshed.conclusion !== "failure" && refreshed.conclusion !== "cancelled")) {
      run = refreshed;
      log(`Run ${runId} status changed to ${run.status}/${run.conclusion} during delay; stopping.`);
      return finish("superseded", "status_changed_during_delay");
    }

    const freshnessAfter = await checkPullRequestFreshness(api, refreshed);
    if (!freshnessAfter.fresh) {
      run = refreshed;
      log(`Run ${runId} skipped after delay: ${freshnessAfter.reason}.`);
      return finish("superseded", freshnessAfter.reason);
    }

    const targetAttempt = run.run_attempt + 1;
    await api.rerunFailedJobs(runId);
    retriesTriggered += 1;
    log(`Triggered rerun-failed-jobs for run ${runId} (expecting attempt ${targetAttempt}).`);

    const waitStartedAt = now();
    while (true) {
      if (pollIntervalSeconds > 0) {
        await sleep(pollIntervalSeconds);
      }
      const polled = await api.getWorkflowRun(runId);
      if (polled.run_attempt >= targetAttempt && polled.status === "completed") {
        run = polled;
        break;
      }
      if (polled.run_attempt < targetAttempt && (now() - waitStartedAt) >= maxWaitForAttemptSeconds * 1000) {
        run = polled;
        log(`Run ${runId} did not start attempt ${targetAttempt} within ${maxWaitForAttemptSeconds}s.`);
        return finish("error", "rerun_did_not_start");
      }
    }
  }
}

export function formatSummary(result) {
  const lines = [
    "### CI macOS Starvation Retry",
    "",
    `- **Run**: \`${result.runId}\` (\`${result.event}\`, branch \`${result.headBranch}\`, head \`${(result.headSha ?? "").slice(0, 12)}\`)`,
    `- **Outcome**: \`${result.outcome}\` (\`${result.reason}\`)`,
    `- **Attempts**: initial \`${result.initialAttempt}\` → final \`${result.finalAttempt}\` (retries triggered: \`${result.retriesTriggered}\`, cap: \`${result.maxRetries}\`, delay: \`${result.retryDelaySeconds}s\`)`,
    "",
  ];
  if (result.attempts.length > 0) {
    lines.push("| Attempt | Conclusion | Retryable | Reason | Starved macOS jobs | Other failures |");
    lines.push("|---|---|---|---|---|---|");
    for (const entry of result.attempts) {
      lines.push(
        `| ${entry.attempt} | ${entry.conclusion} | ${entry.retryable} | ${entry.reason} | `
        + `${entry.starvedMacos.join(", ") || "-"} | ${entry.otherFailures.join(", ") || "-"} |`,
      );
    }
    lines.push("");
  }
  return `${lines.join("\n")}\n`;
}

export function createGitHubApi({
  token,
  repository,
  apiBase = "https://api.github.com",
  fetchImpl = globalThis.fetch,
}) {
  if (!token) throw new Error("GITHUB_TOKEN is required");
  if (!repository || !repository.includes("/")) {
    throw new Error(`Invalid GITHUB_REPOSITORY: ${JSON.stringify(repository)}`);
  }

  async function request(method, path, { expectJson = true } = {}) {
    const url = `${apiBase.replace(/\/$/, "")}${path}`;
    const maxAttempts = method === "GET" ? 3 : 1;
    let lastError;

    for (let attempt = 1; attempt <= maxAttempts; attempt += 1) {
      const response = await fetchImpl(url, {
        method,
        headers: {
          Accept: "application/vnd.github+json",
          Authorization: `Bearer ${token}`,
          "User-Agent": "plotome-multica-ci-macos-retry",
          "X-GitHub-Api-Version": "2022-11-28",
        },
      });
      if (response.ok) {
        if (!expectJson || response.status === 204) return null;
        return response.json();
      }
      const body = await response.text().catch(() => "");
      lastError = new Error(`GitHub API ${method} ${path} failed (${response.status}): ${body.slice(0, 300)}`);
      if (attempt < maxAttempts && (response.status >= 500 || response.status === 429)) {
        await new Promise((resolve) => setTimeout(resolve, attempt * 2000));
        continue;
      }
      throw lastError;
    }
    throw lastError;
  }

  return {
    getWorkflowRun(runId) {
      return request("GET", `/repos/${repository}/actions/runs/${runId}`);
    },
    async getLatestWorkflowRun(workflowFile, filters) {
      const query = new URLSearchParams({ ...filters, per_page: "1" });
      const data = await request("GET", `/repos/${repository}/actions/workflows/${workflowFile}/runs?${query}`);
      return data?.workflow_runs?.[0] ?? null;
    },
    async listAttemptJobs(runId, attemptNumber) {
      const jobs = [];
      for (let page = 1; page <= 20; page += 1) {
        const data = await request(
          "GET",
          `/repos/${repository}/actions/runs/${runId}/attempts/${attemptNumber}/jobs?per_page=100&page=${page}`,
        );
        const batch = Array.isArray(data?.jobs) ? data.jobs : [];
        jobs.push(...batch);
        if (batch.length < 100 || (typeof data?.total_count === "number" && jobs.length >= data.total_count)) {
          break;
        }
      }
      return jobs;
    },
    getPullRequest(prNumber) {
      return request("GET", `/repos/${repository}/pulls/${prNumber}`);
    },
    async listOpenPullRequestsByHead(headOwner, headBranch) {
      const head = encodeURIComponent(`${headOwner}:${headBranch}`);
      const data = await request("GET", `/repos/${repository}/pulls?state=open&head=${head}&per_page=20`);
      return Array.isArray(data) ? data : [];
    },
    rerunFailedJobs(runId) {
      return request("POST", `/repos/${repository}/actions/runs/${runId}/rerun-failed-jobs`, { expectJson: false });
    },
  };
}

async function main() {
  const runId = parseNonNegativeInt(process.env.RUN_ID, "RUN_ID", { min: 1 });
  const expectedAttempt = process.env.EXPECTED_ATTEMPT?.trim()
    ? parseNonNegativeInt(process.env.EXPECTED_ATTEMPT, "EXPECTED_ATTEMPT", { min: 1 })
    : null;
  const maxRetriesRaw = process.env.OVERRIDE_MAX_RETRIES?.trim() || process.env.MAX_RETRIES;
  const retryDelayRaw = process.env.OVERRIDE_RETRY_DELAY_SECONDS?.trim() || process.env.RETRY_DELAY_SECONDS;
  const maxRetries = parseNonNegativeInt(maxRetriesRaw, "MAX_RETRIES", { min: 0 });
  const retryDelaySeconds = parseNonNegativeInt(retryDelayRaw, "RETRY_DELAY_SECONDS", { min: 0 });
  const pollIntervalSeconds = parseNonNegativeInt(process.env.POLL_INTERVAL_SECONDS ?? "60", "POLL_INTERVAL_SECONDS", { min: 1 });
  const dryRun = String(process.env.DRY_RUN ?? "").trim().toLowerCase() === "true";

  const api = createGitHubApi({
    token: process.env.GITHUB_TOKEN,
    repository: process.env.GITHUB_REPOSITORY,
  });

  const result = await runRetryLoop({
    api,
    runId,
    expectedAttempt,
    maxRetries,
    retryDelaySeconds,
    pollIntervalSeconds,
    dryRun,
  });

  const summary = formatSummary(result);
  if (process.env.GITHUB_STEP_SUMMARY) {
    appendFileSync(process.env.GITHUB_STEP_SUMMARY, summary);
  }
  console.log(JSON.stringify(result, null, 2));

  if (result.outcome === "error") {
    process.exitCode = 1;
  }
}

if (process.argv[1] && realpathSync(process.argv[1]) === realpathSync(fileURLToPath(import.meta.url))) {
  main().catch((error) => {
    console.error(error?.stack || error?.message || String(error));
    process.exitCode = 1;
  });
}
