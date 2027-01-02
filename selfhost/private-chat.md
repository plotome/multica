# Private chat on a self-hosted server

This optional integration is off by default. The backend reads
`MULTICA_PRIVATE_CHAT` as one JSON object at startup. Configure it on the
server only. Leave it unset to disable it. Missing or malformed bindings
deny access.

| Field | Meaning |
| --- | --- |
| `workspace_id` | Workspace UUID |
| `owner_id` | User UUID of the member who owns the chat, agent and runtime |
| `agent_id` | Dedicated agent UUID |
| `service_id` | User UUID of a separate scheduler account |
| `service_token_id` | Database ID of that account's REST personal access token. Never put the bearer secret here. |
| `instruction` | Fixed text to deliver on each wake |

Treat the scheduler credential and dedicated runtime as readers of private
messages. Keep them isolated from other agents. The scheduler must be a
member of the configured workspace. Use the usual CLI workspace selector.

Before binding, have a person issue the scheduler's REST PAT through the
normal UI and configure a dedicated profile. Outside an agent task, with
no environment overrides, run `multica --profile <profile> auth pat-self`.
The command takes no secret or target argument. It always prints JSON on
success. Check `user_id` against the intended service account and
`workspace_id` against the selected workspace before mapping `user_id` to
`service_id` and `token_id` to `service_token_id`. A token prefix cannot
substitute for this ID. This read cannot issue, renew or bind a credential.
It works before private chat is enabled and grants no chat access.

All three private chat commands print JSON.

* `chat private wake --key DIGEST` accepts only the scheduler. One key
  returns the same `session_id` and `task_id` while the chat exists.
  `replayed` distinguishes retries. This acknowledges enqueue only.
  An empty result or the exact standalone output `MULTICA_PRIVATE_SILENT`
  with no attachments ends the wake without a reply. Other text follows
  the ordinary assistant reply path. Archiving prevents further wakes.
  Deleting the session also deletes its receipts.
* `chat private identity` requires the running dedicated turn's task token.
  It returns `owner_id`, `workspace_id`, `agent_id`, `session_id` and
  `task_id`. No IDs are supplied by the caller.
* `chat private source --since START --until END` accepts the scheduler
  or that running turn. RFC3339 bounds include START and exclude END.
  The `messages` array has `id`, `session_id`, `agent_id`, `role`, `text`
  and `ts`, ordered by timestamp then ID. Use a stored assistant message
  ID as a reply receipt. It does not prove that a person read it.

The first successful wake creates the dedicated chat for the configured
workspace, member and agent. No pre-existing conversation is adopted.
The original response has `replayed: false`. A retry with the same key
has `replayed: true` and the same two IDs, including after silent completion.

The source response also includes `coverage`. Each agent with direct user
inputs in the window has one entry with `agent_id`, `observed` (raw native
user rows excluding known machine and forwarded inputs) and `eligible`
(the subset with verified origin). Missing proofs count as gaps without
returning any unverified text. An empty window gives two empty arrays.

Only signed browser login cookies and separate Desktop login sessions
receive native receipts while enabled. After enabling, sign in again on
an updated Desktop client. The server signs that channel at fresh sign-in
or during a browser login cookie handoff. This identifies the login flow,
not the physical device. Generic bearer tokens, including old Desktop and
CLI grants, cannot upgrade by renewal or by requesting a handoff.
There is no historical backfill. A direct chat
may have project context. Shared project chats, IM routes, quoted messages,
machine input, question cards and unverified content are excluded.
Replies require a trusted input batch, including for retries. Source reads
return stored text only. They do not fetch attachments or emit notifications.

## Independent review and silent recovery

Upgrade the server, scheduler CLI and built-in local Codex daemon before
using recovery. Wait for the bound runtime to register and come online.
Leave the daemon-wide subagent setting alone. Only a verified task in the
dedicated chat receives the per-task grant. The daemon rechecks the grant
at start and rebuilds its managed policy even on a resumed or reset home.
Use isolated built-in reviewers and collect all results before returning.
A missing review is incomplete.

1. Replay `chat private wake --key DIGEST`. The original receipt is stable.
   Only `review_ready: true` signals support. This is a live capability
   check, not permission to resume an arbitrary task. Older servers and
   runtimes do not advertise readiness.
2. For a completed silent wake that still needs review, use
   `chat private wake --key DIGEST --resume-after TASK_ID`. Supply the
   original task ID and the same key. The server requires the latest
   turn, the same runtime and an idle chat. It uses the fixed instruction.
   A successful response includes `session_id`, `task_id`, `replayed` and
   `review_of` (the original ID). Retry a lost response with exactly the
   same pair. Never use the continuation ID as the original ID.
3. During that turn, `chat private identity` additionally returns
   `review_of` after checking both receipts. The task token is read-only.
   No chat reply, question or attachment is delivered, even on failure.
   Verify completion separately. A receipt acknowledges acceptance only.

Stop new submissions and drain all pending reviews before rolling the
server back. An older server cannot enforce the silent output boundary.

## Personal highlights

A signed-in reader can export direct-chat highlights with
`multica chat highlights --from YYYY-MM-DD`. The date is optional.
`multica chat highlights --bound-service` is a separate read available only
to the configured scheduler PAT. It uses the configured owner and workspace,
rechecks membership and agent visibility, and excludes the dedicated private
session. The export contains selected excerpts, personal notes and source
metadata. It omits surrounding text. Treat exports as private user data.
Only reconcile a complete unfiltered result from the expected identity.
