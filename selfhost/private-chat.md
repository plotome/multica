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
All three commands print JSON.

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

Only eligible browser sign-in cookie submissions made while enabled
receive an origin receipt. Bearer tokens also issued for CLI use, including
Desktop handoffs, lack unambiguous evidence. Use the signed-in web client
for the dedicated chat. There is no historical backfill. A direct chat
may have project context. Shared project chats, IM routes, quoted messages,
machine input, question cards and unverified content are excluded.
Replies require a trusted input batch, including for retries. Source reads
return stored text only. They do not fetch attachments or emit notifications.
