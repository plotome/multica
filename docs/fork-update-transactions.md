# Fork update transaction core

The coordinated Fork update path includes a signed catalog publisher, an
authenticated rollout ledger, a host-local worker that delegates to release
adapters, and Desktop approval and status UI. See the
[coordinated update deployment contract](../selfhost/docs/coordinated-updates.md)
for supervisor bootstrap and recovery requirements.

## Trust contract

A locally pinned Ed25519 public key, exact channel and artifact origin
are required. A feed cannot supply its own trust root. The envelope contains
base64 `payload` and `signature`; the signature covers the decoded payload bytes.
Payload schema 1 carries a monotonically increasing `sequence` and the complete
artifact inventory. Each artifact binds its component ID, host, kind, platform,
architecture, version, full source commit, URL, byte length and SHA-256.

An installed inventory is required for **every** target. Planning rejects a
missing component, a replay/older sequence, a host or platform mismatch. The
inventory must ultimately come from the lifecycle adapter's actual observation;
the preparatory CLI accepts an explicit operator-provided inventory file.
Signed sequence ordering does not itself prove source ancestry. The publisher
must retain the existing selfhost integration and merged-source gates.

`VerifyArtifact` validates already-opened bytes. `DownloadArtifact` enforces the
pinned origin, refuses redirects and exposes only verified cache entries.
Remote origins require HTTPS. An explicitly pinned loopback HTTP origin is
supported for local selfhost deployments.
Release adapters must also verify before extraction and reuse existing archive,
codesign and provenance checks.
No signing key or private deployment information belongs in this repository.

## Local commands

Run `multica fork-update --help` for available commands.

- `verify` and `plan` require an explicit catalog file, pinned public key file,
  channel and origin. `plan` also takes the installed inventory and writes an
  unapproved receipt. `status` reads that receipt and reports whether all
  targets are complete.
- `keygen` creates a local channel key pair. `publish` signs a complete
  candidate inventory and requires a clean checkout and full selfhost gate
  evidence for that exact source. The normal channel requires source merged
  into `origin/main`. Unmerged packages are restricted to `selfhost-test`.
- `worker` reconciles one tick under an explicit host policy. The external
  supervisor invokes it to prepare artifacts and reconcile approved operations.

## Durable lifecycle boundary

The journal lives outside the application bundle, daemon worktree and temporary
directory. It is a host-local technical transaction receipt, not a distributed
queue or business datastore. Writes use fsync plus atomic replacement; an OS
file lock excludes concurrent installers and releases on process death.

Approval binds the exact catalog payload digest, never `latest`. Offline and
busy states retain approval without a TTL. Each target independently traverses
prepared → waiting → installing → verifying → succeeded. Installation is
checkpointed before side effects. A restarted worker reconciles installation
through the existing idempotent release receipt; a verifying checkpoint does
not reinstall. Failures remain visible and require an explicit retry. Rollback
has its own durable direction, including after rollback failure. Unknown states,
empty inventories, partial success and rolled-back targets cannot be complete.

`Driver` is the integration boundary for existing release tools. It must:

- Probe actual host availability and busy state. Transport failure must not be
  treated as success or an idle machine.
- Acquire the existing lifecycle/claim gate immediately before stopping work;
  this package's preliminary busy probe does not close the probe/stop race.
- Install and roll back idempotently using the established package transactions.
- Verify actual running source identity, preserved profile/workspace/daemon
  identity, configuration and data, not merely files or successful process spawn.
- Run under a durable process supervisor outside the daemon/app it replaces.
  Never clear task environment variables to bypass managed-task protection.

## Coordinated rollout

`Artifact.component_versions` now enumerates every expected component of an
update unit. An observation must include a timestamp, nonempty actual version
and the expected full source revision for every running component. Desktop
contains Desktop/CLI/daemon; server-web contains server/web; cli-daemon contains
CLI/daemon. A failed or rolled-back unit never counts as overall success.

The PostgreSQL `fork_update_rollout` ledger stores the unchanged signed envelope,
receipt and revision. Workspace advisory locking serializes sequence creation;
revision compare-and-swap and per-target attempt fencing reject stale commands
and results. The private host policy binds one owner and explicit runtime IDs.
User actions use existing native user authentication and membership; machine
actors cannot approve. Daemon requests use native runtime authorization plus the
policy binding. The policy is an absolute, non-symlink, non-writable-by-others
local file selected with `MULTICA_FORK_UPDATE_CONFIG`; feed data cannot configure
it. It is not enabled by default.

`Consumer.Tick` automatically downloads from the pinned HTTPS origin without
redirects and only exposes an atomic cache entry after length and digest checks.
Preparation never approves installation. The install boundary revalidates a
prepared cache. A control outage does not interrupt a previously started local
operation, including worker restart; cached approval cannot begin a new offline
installation. Results remain in the journal for later delivery. The worker
delegates installation and verification to a pinned release adapter. If an
installation fails after switching packages, the worker can recover a verified,
compatible baseline locally even while the approval API is unavailable.

Failed operations retain `operation`, `failure_stage`, and `resume_phase`.
Retry restores that checkpoint and increments the attempt; it never turns a
rollback into installation. Rollback availability must be explicitly attested by
the lifecycle adapter. Rollback verification has a separate durable checkpoint.
The host lock directory is explicit local policy shared across all transaction
files, closing the different-receipt concurrency bypass.

The daemon adds a profile-local durable maintenance lease. `daemon
prepare-update --lease <uuid> --digest <sha256> --expected-commit <full-sha>`
atomically refuses busy tasks/in-flight claims, persists the lease and pauses
new claims without stopping the process. A KeepAlive relaunch retains the pause.
`daemon resume-update` requires the same lease and verified process identity.
Corrupt state pauses claims and reports an error; it is not silently deleted.
A transient barrier release cannot remove the durable gate. Both commands keep
the existing managed-task prohibition. The release-tool adapter must obtain this
gate, verify its exact managed service PID, and keep the lease until all host
units have passed runtime verification. The simpler `stop --when-idle` API alone
does not protect a host whose launchd job has KeepAlive enabled.

## Desktop delivery and acceptance

Packaged Desktop builds with a configured coordinated update policy expose
discovery, owner approval and per-target status in Settings → Updates. The
renderer, preload and main process connect that UI to the authenticated control
API and the host-local worker. Status reports observed component versions,
failure stages, and available retry and rollback actions.

The macOS arm64 Fork Release updater is a separate Desktop delivery path. Builds
configured for that channel discover updates from Fork GitHub Releases and gate
installation on atomic idle shutdown of the local daemon. Other packaged builds
keep manual maintenance available when no coordinated updater is configured.

The coordinated path has automated and isolated acceptance evidence, including
authenticated backend restart and baseline recovery. The signed Desktop release
path has separate package and signature rehearsal evidence. Full coordinated
acceptance still requires the independently supervised workers on their target
hosts and an end-to-end rollout that verifies the running server, web, CLI,
daemon and Desktop components. Isolated checks and a successful Desktop-only
update do not establish that all targets upgraded together.
