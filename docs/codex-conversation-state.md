# Codex conversation state

New Codex conversations on macOS/Linux use a dedicated `CODEX_HOME` per
profile, workspace, agent and issue/chat/doc, with separate generations for fresh
sessions. Execution roots keep their existing Prepare/Reuse lifecycle;
subprocesses and task credentials are refreshed per run.
The daemon holds the conversation's OS lock before configuration preparation
and until provider process cleanup and transcript collection finish. A follow-up
waits for a busy lease using the existing prior-workdir handoff budget and retry
cadence, because server-side cancellation can precede local cleanup. Cancellation
ends that wait; budget exhaustion is a setup error, never a redirect to another
home. Quarantined or corrupt state still fails immediately. Windows retains
task-local homes until process-tree cleanup has
equivalent confirmation.

## Ownership and compatibility

Codex owns its state files and database migrations. Multica does not enumerate,
copy, merge or reset its SQLite databases. Configuration, sandbox policy, shell
environment allowlist and bound skills are refreshed from current inputs before
each process starts. Configuration failure prevents launch. Shell snapshots
are execution artifacts and are cleared before a new run; native auto-memory
remains disabled by the existing policy. Authentication and plugin-cache links
retain their existing scope. Unchanged managed skill files retain identity and
timestamps; Codex retains ownership of `skills/.system`.

The state root is `CODEX_HOME/multica-homes-v1` under the daemon's shared Codex
home, not under task scratch. Its own home is then passed explicitly to the
provider. Profile names and composite identities are hashed or namespaced;
mutable titles and Task IDs do not change an enrolled resume's path. A fresh
run without a prior thread uses its Task ID to select a new generation. The
server's existing explicit session-reset operation therefore cannot inherit
another generation's hidden state. Runs without a stable workspace, agent and
conversation identity retain task-local state.

A durable thread binding is written before publishing an in-flight resume
pointer and again at terminal delivery. Missing/corrupt state for a known
binding fails closed. An actual resume requires its original workdir and
rollout to remain available; the provider must return the requested thread ID.
It cannot silently fall back to `thread/start`, nor can a catalog-refresh retry
discard the resumed thread inside the same home.

Legal environment changes retain upstream's cold-session path. Within the same
repository, a project directory change reuses the conversation checkout and
branch, removes the previous directory's runtime artifacts, and refreshes the
recorded working directory. Different repositories retain separate checkouts;
returning to an earlier repository reuses its checkout. Project membership is
not part of conversation ownership, and each run injects the current project's
context whether the provider resumes or starts fresh.

When the prepared working directory differs from the prior session's directory,
the daemon discloses the continuity gap and starts a fresh Home generation under
the continuously held conversation lock. Likewise, a positively identified
resume rejection can use upstream's single cold retry, but only before any tool
activity and after process-tree cleanup is confirmed. The new Home receives
current configuration, skills and task environment; old provider databases and
session bindings are never copied, reset or overwritten.
Once a session is positively retired, replacement-home preparation failure does
not erase that fact: the failure callback still carries the retired session ID.
Authentication, transport and unclassified failures do not prove a broken session. Missing
rollouts, corrupt ownership, unexpected thread IDs and unconfirmed process
cleanup still fail closed rather than being treated as an environment change.

These directories isolate normal executions, not malicious processes sharing
the same OS account. They do not make user-provided skills immutable. Codex
upgrades still require compatibility tests; a stable directory does not imply
database downgrade compatibility or guarantee that Codex stops injecting skill
catalogs. Measure native rollout deltas before claiming token/caching savings.

## Rollout and recovery

This is the new-conversation stage. Pre-upgrade thread IDs without a home
binding stay on the existing session-store path. There is no automatic search
through old task homes, live SQLite copy, bulk migration, or opt-in that can
mistake partial state for a complete migration. To use the new behavior for an
old conversation, explicitly start a fresh session; this does not restore lost
Goals or other state. Full old-home migration is not implemented by this stage.

The legacy path may be retired only after remaining old conversations have
ended/reset or a separately verified cold migration has enrolled them. Review
that cutover by 2026-10-09; do not call the overall old-state migration complete
until the old path is actually retired. No running Home is migrated during
deployment, and this change does not restart the daemon or publish a release.

`active.json` outside the provider home marks an execution until orderly
cleanup. On macOS, the daemon records a hardware identity digest and the
kernel boot-session UUID. On the next claim, the conversation lock protects
recovery. If the marker identifies this machine and an earlier boot, the daemon
moves it to `recovered-active-*/active.json` and proceeds with the existing
binding. The old boot's processes, including detached children, ended at
reboot. GC alone never clears a marker.

An older marker, a marker from the current boot or another machine, or a
missing or invalid boot identity requires operator recovery. A daemon-only
restart can leave a provider or detached tools alive. To recover:

1. Identify the exact conversation directory from the error. Confirm the
   recorded daemon, provider and tools from the interrupted task have exited.
   An open-file check such as `lsof +D "$conversation"` can identify current
   users of the directory. If you cannot account for the old process tree,
   drain active tasks and reboot the machine that ran it before proceeding.
2. Hold the existing `lease.lock` exclusively and take a cold backup of the
   conversation. With the lock still held, rename `active.json` into a unique
   recovery directory inside the conversation, keeping the original marker.
   The lock file must retain its inode. Set `conversation` to the directory
   from the error and `backup` to a new path outside it on a volume with room
   for the complete conversation. The command below performs both operations
   under the same lock.
3. Retry the original task so it can resolve the existing thread binding.

```sh
python3 - "$conversation" "$backup" <<'PYTHON'
import fcntl
import os
from pathlib import Path
import shutil
import sys
import tempfile

root = Path(sys.argv[1]).resolve(strict=True)
backup = Path(sys.argv[2]).resolve()
if backup.is_relative_to(root):
    raise SystemExit("Backup must be outside the conversation")
fd = os.open(root / "lease.lock", os.O_RDWR | os.O_NOFOLLOW)
with os.fdopen(fd, "rb+") as lock:
    fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
    marker = root / "active.json"
    if not marker.is_file() or marker.is_symlink():
        raise SystemExit("Expected a regular active.json marker")
    shutil.copytree(root, backup, symlinks=True)
    archive = Path(tempfile.mkdtemp(prefix="recovered-active-", dir=root))
    marker.rename(archive / marker.name)
    print(archive / marker.name)
PYTHON
```

Restoring after a Codex downgrade requires a matching cold snapshot. Keep
database main files with their corresponding WAL files.

The Codex-session TTL governs two GC passes, both under the conversation's OS
lock. Within a live conversation it prunes inactive, **unbound** Home
generations. It also retires whole conversations with the persistent worktree
lifecycle: the owning issue is done, cancelled or no longer visible, the chat is
archived or deleted, or (for docs, which have no terminal state) nothing beyond
idleness, and in every case the conversation has been idle for the TTL. Idleness
is read from daemon-written state only: the lock file, touched at every claim
and release, and the session bindings rewritten by every run. Provider files are
not a usage signal, since opening a Codex SQLite database from any process
refreshes them. A conversation that never bound a session is
retired on idleness alone, since nothing can resume from it. Server-side
`updated_at` is not an activity signal: edits to a closed issue do not use the
conversation, and a reopened issue fails the status check. Quarantined
conversations (`active.json` present) and unreadable, corrupt or linked binding
state are never reclaimed. The root is renamed away while the lock is held, so a
claimer racing the reclaim retries and starts a new conversation at the
canonical path; a crash after the rename leaves a detached `.reclaim-*`
directory that the next cycle removes.

Both passes delete conversation history, so neither deletes anything until an
operator-configured archive verifier (`MULTICA_GC_CODEX_ARCHIVE_VERIFY_COMMAND`)
confirms the conversation is preserved elsewhere. GC runs it while holding the
conversation lock, passing one of the conversation's history files (its
`session_index.jsonl`, `state_5.sqlite`, `thread_history_1.sqlite` or a
rollout) as a path relative to `multica-homes-v1` and as an absolute path. Only
exit 0 with a final JSON line carrying `"archived": true` and every field in
`MULTICA_GC_CODEX_ARCHIVE_VERIFY_EXPECT` counts; any other result, a timeout, or
no configured verifier keeps the conversation and counts it as
`codex_conversations_unverified` in the GC summary. Retired conversations are
processed largest first, and whole-conversation retirement runs before the
generation pass so a retired conversation is verified once.

Each conversation records its owner in `conversation.json`, because the
directory name is a one-way digest. Conversations enrolled before that file
existed are identified once from the head of their rollouts: candidate IDs are
accepted only when they reproduce the directory digest, and the result is then
recorded. Conversations that cannot be identified and still hold a binding are
kept and counted as `codex_conversations_unidentified` in the GC summary.

A task resuming a retired conversation finds no binding and takes the legacy
path, whose `thread/resume` failure falls back to `thread/start`. Retirement is
therefore the same outcome as an expired legacy session store; take a cold backup first if
a closed conversation must stay resumable beyond the TTL. Missing homes of a
surviving binding still fail closed.
Task-root GC cannot delete these homes, and
the new homes do not reference the old separately-pruned session stores. Cold
backups must include the bindings and the complete relevant generation, not
just `sessions/`. No current external backup policy is modified by this patch.

## Verification boundary

Default tests use generated fixtures, fake JSON-RPC providers and real
preparation subprocesses. They cover two-run process/credential separation,
Home continuity, opaque future-state preservation, skill updates/no-op refresh,
strict resume, cancellation cleanup evidence, generation reset, directory and
repository round trips, cold retries, current project context, isolation,
symlink rejection and GC. They do not prove native non-empty Goal/queue
semantics or skill-prompt deduplication. Those require an explicitly authorized
real-provider smoke after deployment, with no production queue replay.
