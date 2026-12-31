# Fork update contract

This fork has an integration line, not a collection of independently deployed
feature branches. A commit id is build provenance, not the owner's update UI.

## Sources of truth

- `upstream/main`: upstream input, never a push target.
- `origin/main`: the only selfhost integration line and source of deployment candidates.
- `selfhost/patches.json`: accepted local capabilities which every candidate must retain.
- `selfhost/review-paths.json`: literal path-to-capability and supporting-change registrations for fork review.
- `Selfhost integration integrity`: ancestry, regression-test presence, and focused behavioral checks.

The persistent physical worktree patch was previously deployed from a feature
branch but omitted from the integration line. Compiling that line did not detect
the lost capability. The manifest explicitly retains that original commit;
copying its files without preserving ancestry is not the repair.

Claude SDK hook reply write failures report `source=runtime` and the request ID
at the failing write. The provider preserves the transport cause and fails the
task as an input/control protocol error, rather than a user cancellation.
Tool-result wording alone does not establish a cancellation's source.

## Update procedure

1. Read the deployed build identity and lifecycle configuration. Do not assume
   the installed build is the current main branch. Obtain the commit from build
   metadata, not from a human remembering it.
2. Start a `selfhost/*` branch from `origin/main`. Merge upstream and every
   accepted local patch with non-rewriting merges. Do not deploy feature branches,
   rebase shared history, or omit a patch because an upstream update builds.
3. Run `bash scripts/check-selfhost-integration.sh --current <deployed-commit>`.
   Any deployed commit missing from the candidate blocks promotion. Add the
   missing history through a merge; do not weaken the check to hide the omission.
   The manifest also detects omission after a bad intermediate build has already
   replaced the previously good installation. For a batch review, append
   `--upstream <upstream-commit> --coverage <ledger.json>` to generate the
   coverage ledger for HEAD and block on any unregistered fork path. Register
   both ends of a rename and include deleted paths. The checker maps identical
   migration renumbers by logical name. Register paths with edited SQL or
   other nonidentical contents explicitly. Review the initial fork ledger and
   the candidate ledger with the retained, changed and retired capabilities.
4. The same entry point runs in CI: static patch retention plus complete daemon,
   execution-environment, repository-cache and provider regression packages with
   the race detector and real-agent CLI guard. Run additional tests warranted
   by the change. Verify default configuration, not only an opt-in test setup.
   Record baseline failures explicitly; do not call a failing suite green.
   On macOS, the entry point gives its test subprocess tree application
   scheduling with `taskpolicy -a`. A launchd Background daemon otherwise
   passes timer coalescing to fixtures, invalidating subsecond timing checks.
   This does not change the running daemon's policy or the test deadlines.
5. Open the fork PR with the retained/changed/retired capability list and test
   evidence. Merge normally with the reviewed head pinned; do not bypass branch
   protection. Verify the merged tree matches the tested tree and rerun the
   integrity check against the merged commit.
6. Prepare the owner handoff: a human-readable candidate label (PR title/number),
   machine-resolved immutable build identity, retained capabilities, test result,
   and the host's existing atomic-upgrade command. Do not create public tags or
   Releases unless separately authorized. Never choose `latest` at execution time.
7. The owner runs the atomic upgrader outside daemon tasks. It owns backup,
   build/artifact checks, service/CLI switching and restart. The agent must not
   restart the daemon hosting its own task.
8. After the owner reports restart complete, the agent verifies the running build
   and performs the two-turn real smoke below. Only then mark delivery complete.
   If it fails, retain the evidence and keep the integration issue open.

## Two-turn acceptance

Routine upgrades do not require repeating a full code audit. Review merge
conflicts and changes to worktree identity/locking, home preparation, task
credentials, process cleanup and resume behavior. Add a regression for changed
interactions the existing suite does not cover. Tests are the repeatable gate;
they do not prove compatibility with the installed native CLI, authentication,
sandbox or deployed wiring. Keep the post-upgrade smoke for that boundary.

Use one agent and issue with `local_directory` in worktree mode. Finish the first
run before starting the second. Check:

- Both runs read and write the issue using their own task credentials.
- Task IDs and provider process PIDs differ; credentials are never printed.
- The physical worktree and Codex session IDs remain the same.
- A random nonsecret marker created only in the first turn's tool output is
  recovered from resumed context and hashed again in the second turn. Do not
  retrieve the marker through external history, files, or issue comments.
- A different agent is isolated by the persistent worktree identity; the focused
  tests cover this without spending another inference run.

The first run after migrating a disposable worktree may start fresh. Establish
the two-turn baseline after the upgrade; do not claim history from an already
lost disposable session was restored.

Persistent worktrees are enabled by default in this fork. An explicit
`MULTICA_LOCAL_WORKTREE_LIFECYCLE=task` disables them and cannot satisfy this
acceptance; report such an override before deployment rather than silently
changing the host's configuration.

Local worktree preparation queues behind other snapshots or in-place writers
before starting its preparation deadline. Cancellation and prepare leases stay
active while queued; agent execution releases the snapshot queue.
If preparation is killed before publishing `state.json`, the next attempt moves
the unrecorded checkout to a hidden `.interrupted-<key>-*/entry` directory under
the persistent worktree registry and repairs its Git registration, then creates
a fresh checkout. Recovery directories retain commits and dirty files and are
excluded from automatic GC; inspect them before manually removing them. Invalid
published state still fails closed rather than being treated as an interruption.

## Run log tool details

Agent owners and workspace owners/admins can restrict an agent's tool details
in its access settings. The default remains everyone who can read the run.
Restricted readers still see tool names and timing, while inputs and outputs
are available only to the agent owner and workspace owners/admins. Only human
credentials can change this setting; task and plugin credentials cannot.
The restriction applies to historical reads, live events and channel progress.
Prose and reasoning remain visible to the run's existing audience.
Migration 774 adds the visibility field without rewriting transcript history.

## Task token self-inspection

A task token can request its own identity by sending
`X-Include-Task-Identity: 1` to `GET /api/me`. The additional `task_identity`
object includes `id`, `agent_id`, `workspace_id`, `status` and `issue_id` (null
for a task without an issue). The response is not cacheable. The server uses
the authenticated task and its bound workspace. Other credentials and requests
without the opt-in header retain the usual user response. Consumers must check
the current status and binding before granting access.

## Recording a fork change

Add or extend the capability in `selfhost/patches.json`. Give its user-facing
reason in `reason`, the issue or source PRs in `issue`, and classify its
purpose as `feature`, `bugfix` or `environment` in `kind`. In `merge_notes`,
describe what must survive a conflict and when an upstream replacement is
acceptable. Pin the implementation commit in `introduced_by`. List retained
paths and regression tests. Go tests use the function name. For a named
Vitest case use an object with `file` and `name`, matching its double-quoted
`it(...)` declaration. Run the tests as well as the static check.

## Retiring or replacing a patch

Keep the old commit in history. Use an explicit revert or replacement commit,
explain the decision in the same PR, and update the manifest and behavioral
acceptance together. An upstream equivalent must pass the same acceptance before
the local implementation is removed. Manifest edits are contract changes, not a
way to make a red build green.

## Remaining automation boundary

This repository provides the integration contract and CI gate, not the host's
deployment controller. The existing host updater still accepts an explicit
commit. A complete no-SHA owner interface requires that controller to consume a
reviewed candidate record, resolve and pin its identity once, enforce this gate,
and retain the prior deployment receipt. Until that is implemented, the operator
must generate the exact existing upgrade command; the owner is not asked to
select or compare commit ids. Do not represent this runbook as an automatic
promotion/deployment gate or as already enforced branch protection.

Runtime application approvals and owner-managed late environment names follow
[the runtime application approval contract](runtime-application-approval.md).
Promote server, daemon and the Web/Desktop approval UI together; a CLI-only
upgrade cannot supply human approval UI or database endpoints. Native adapter
hooks and real consumer acceptance remain separate deployment prerequisites.

Doc discussions use the same conversation isolation and persistent physical
checkout contract as issue/chat runs. Doc checkout GC uses the configured
persistent-worktree idle retention, since documents have no terminal status;
active conversation locks protect them during execution. Delivered branches
survive checkout collection.

## Creative studio entry

The rail's Studio item (a sidebar row where the single-sidebar layout is on)
opens `/{workspace}/creative`, which embeds the creative
studio from `/creative/` on the web app's origin (the app URL on Desktop) in an
iframe. The host runs `creative-bridge/v1`: after the studio posts `ready`, it
sends `init` with the server URL, a bearer token, the resolved theme and the
locale, to the studio's origin only, and again on every `ready` or change.
Desktop passes its own token; the web app, which uses cookies, issues one with
`POST /api/cli-token`. The studio may post `navigate` to open an issue, a
project or another manuscript, in place or in a new tab.

`/{workspace}/creative?topic=…&file=…[&mode=edit][#heading]` names the open
manuscript, and the page's address is the only history. `init` carries it as
`location`. The studio posts `location` when the author moves, and the page
pushes an entry for another manuscript or replaces the current one for a view
change. The page posts `open` when its address changes for any other reason.
The studio saves before it leaves; when it cannot, it stays and reports its
place, which puts the address back. Reports that arrive while another page is
shown change nothing. A studio without `location` support keeps its own
history, and a host without it never sends the field.

Content links to a manuscript open on that page: `/creative/?topic=…` on the
app's origin, and `/?topic=…` on the origins in
`MULTICA_CREATIVE_LINK_ORIGINS`, which the server passes on in `/api/config`.
A Desktop issue or doc window hands them to the main window.

The studio checks the protocol version and shows an upgrade prompt on
a mismatch, so the host only changes when the version does. `creative` is a
reserved workspace slug because `/creative/` belongs to the studio.

## Runtime command brief

Route command guidance by task kind. Issue runs keep the issue workflow and
command contracts. Chat, run-only autopilots, and doc discussions get the
commands relevant to their work. Quick-create keeps its single-create workflow.

Use the execution environment's prepared worktree to decide whether checkout
guidance is needed. For a prepared local worktree, refer to checkout only for
additional repositories. A project resource on its own does not prove the
worktree exists. Keep the CLI identity, authorization boundaries, wakeups,
delivery rules, and provider lifecycle guidance.

The default issue brief distinguishes delivery from acceptance. The parent
wakeup and squad leader follow the same rule. A wakeup, assignment or child
approval alone grants no authority to close the parent. A reviewer with
explicit authority checks the criteria, records evidence and closes accepted
work in the same turn. Preserve human decisions, independent reviews,
project workflows and the separate permission needed for self-review.

Keep parent context on demand across first turns and resumes. Name the
current parent without quoting its title. An isolated review uses its
assigned inputs. Other runs can look up missing or stale context without
scanning unrelated discussions or siblings.

Before retiring this patch for an upstream equivalent, run the task-kind,
provider, and worktree regression cases against the replacement. Check the
rendered guidance and size using the same inputs.

## Desktop release

The macOS arm64 Desktop is built, signed and published from the maintainer's
Mac, not from Actions: hosted macOS runners are often not assigned, and the
signing key stays off GitHub. The release commit is a merged pull request whose
own `CI` and `Selfhost integration integrity` push runs succeeded. Packaging
with `MULTICA_FORK_DESKTOP_VERSION` and `MULTICA_FORK_DESKTOP_KEYCHAIN` set signs
with the pinned certificate and verifies the bundle, update manifest and bundled
CLI. The result is published as the `desktop-vX.Y.Z` prerelease that
Settings → Updates reads. The app downloads it in the background and installs it
only when asked, after the local daemon has stopped while idle; a busy daemon
refuses the install and keeps running. A packaged build without that feed is
updated by hand, and Settings says so.

The daemon lease an upgrade holds while it replaces a device's CLI is described
in [device maintenance](../selfhost/device-maintenance.md#daemon-maintenance-lease).
