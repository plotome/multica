package execenv

import (
	"encoding/json"
	"strings"
)

// connectedAppsCommandLine is the only pointer to CLI-backed apps a run gets:
// the per-turn Connected Apps block lists apps, not how to call them.
const connectedAppsCommandLine = "- `multica app list` / `multica app feishu <args...>` — inspect attached external apps or run CLI-backed apps (such as Feishu / Lark) through Multica's managed auth proxy. When no Feishu / Lark app is attached, you may run the local `lark-cli` from `PATH` directly (check `multica app list` if unsure); when a Feishu / Lark app is attached, use `multica app feishu` and never run raw `lark-cli` from `PATH`. Use `multica app feishu skills list` for guides, or read `references/connected-apps.md` in `multica-platform`.\n"

func hasGitHubRepoResource(ctx TaskContextForEnv) bool {
	for _, r := range ctx.ProjectResources {
		if r.ResourceType == "github_repo" {
			return true
		}
	}
	return false
}

func githubRepoResourceHasRef(ctx TaskContextForEnv) bool {
	for _, r := range ctx.ProjectResources {
		if r.ResourceType != "github_repo" {
			continue
		}
		var payload struct {
			Ref string `json:"ref"`
		}
		if json.Unmarshal(r.ResourceRef, &payload) == nil && strings.TrimSpace(payload.Ref) != "" {
			return true
		}
	}
	return false
}

func hasExtraCheckoutTarget(ctx TaskContextForEnv) bool {
	return len(ctx.Repos) > 0 || hasGitHubRepoResource(ctx)
}

func platformSkillManualPointer(ctx TaskContextForEnv) string {
	if slug, ok := builtinSlug(modelVisibleSkills(ctx.AgentSkills), platformSkillName); ok {
		return " or the `" + slug + "` skill"
	}
	return ""
}

func writeCommandsForTaskKind(b *strings.Builder, ctx TaskContextForEnv, kind taskKind) {
	switch kind {
	case kindQuickCreate:
		writeAvailableCommandsQuickCreate(b)
	case kindChat, kindAutopilotRunOnly, kindDocComment:
		writeCompactCommands(b, ctx, kind)
	default:
		writeAvailableCommands(b, ctx)
	}
}

func writeCompactCommands(b *strings.Builder, ctx TaskContextForEnv, kind taskKind) {
	b.WriteString("## Available Commands\n\n")
	b.WriteString("Prefer `--output json` for structured data. Full command manuals and platform contracts live in `multica --help`, `multica <command> --help`" + platformSkillManualPointer(ctx) + ".\n\n")
	b.WriteString("### Core\n")
	switch kind {
	case kindChat:
		b.WriteString("- `multica issue <list|get|create|update|status|comment>` / `multica workspace get`.\n")
		b.WriteString("- Direct chat decisions: `multica chat question ask --file questions.json` (see --help), never provider tools. Skip anything already authorized. End on success with chat_session_id and message_id (answer resumes chat). Otherwise reply in plain text with all questions and options. Skip/dismiss is not approval. Keep app/site approvals separate.\n")
		b.WriteString("- `multica chat wakeup create` (see `multica chat wakeup --help`, `multica chat wakeup create --help`).\n")
	case kindAutopilotRunOnly:
		b.WriteString("- `multica issue <list|get|create|update|status|comment>` — only when autopilot instructions explicitly ask.\n")
	}
	if kind == kindChat || kind == kindAutopilotRunOnly {
		b.WriteString("- Use `--content-file` for every agent-authored issue comment, including single-line comments. Use `--description-file` for long descriptions. Keep both files inside your working directory (never `/tmp` or shared paths).\n")
	}

	if ctx.DocsEnabled {
		b.WriteString("- `multica doc list|search|get|edit|update|move|history|restore|comment|folder` — read/edit existing workspace docs (`--help` for flags). Creating a doc or folder (`doc create`, `doc folder create`): follow the Workspace Docs rule under `## Output`.\n")
	}
	if !ctx.PreparedLocalWorktree {
		b.WriteString("- `multica repo checkout <url> [--ref <branch-or-sha>]` — fetch a workspace repo on a dedicated branch (`--help` for keep/reset semantics).\n")
	} else if hasExtraCheckoutTarget(ctx) {
		writeExtraRepoCheckout(b)
	}
	b.WriteString(connectedAppsCommandLine)
	b.WriteString("\n")
	if kind != kindDocComment && ctx.IsSquadLeader {
		b.WriteString("### Squad maintenance\n")
		b.WriteString("- `multica squad member set-role <squad-id> --member-id <id> --member-type <agent|member> --role <role> [--output json]` — change role in place (use this instead of remove+add).\n\n")
	}
}

func writeExtraRepoCheckout(b *strings.Builder) {
	b.WriteString("- `multica repo checkout <url> [--ref <branch-or-sha>]` — only for additional repositories beyond your current worktree (`--help` for semantics).\n")
}

// writeWorkflowChat emits the chat-mode workflow. Follow-up quick actions are
// deliberately NOT taught here: the daemon generates them in a dedicated
// post-completion suggestion pass (chat_suggest.go), because an optional
// formatting instruction in this brief proved unreliable across providers and
// long conversations.
//
// Room shape is run context rather than an agent/provider invariant, so it is
// emitted by daemon.BuildPrompt instead of fragmenting this cached brief across
// group, direct, and unknown-audience chat sessions (MUL-5377, MUL-5442).
func writeWorkflowChat(b *strings.Builder, ctx TaskContextForEnv) {
	if ctx.PrivateReviewOnly {
		b.WriteString("This is a silent private review. Wait for all isolated built-in reviewers before ending the turn. Do not create a wakeup or send any messages, questions or attachments.\n")
		return
	}
	b.WriteString("**You are in chat mode.** Respond conversationally, concisely, and directly.\n\n")
	b.WriteString("- Use the `multica` CLI (`multica --help`" + platformSkillManualPointer(ctx) + ") for issues, workspace info, or requested actions.\n")
	if ctx.PreparedLocalWorktree {
		if hasExtraCheckoutTarget(ctx) {
			b.WriteString("- Your working directory is already a git worktree; only use `multica repo checkout <url> [--ref <branch-or-sha>]` when you need a separate repository.\n")
		}
	} else {
		b.WriteString("- If the task requires code changes, use `multica repo checkout <url> [--ref <branch-or-sha>]` to get the code first.\n")
	}
	b.WriteString("- Before replying, create a chat wakeup if you promise to report back or the user wants results from someone you contacted. Read `multica chat wakeup create --help` first. Skip for notify-only requests. Ask if unsure.\n")
	b.WriteString("- Recall: `multica chat search \"<keywords>\"`, then `multica chat history --around <message_id>`.\n\n")
	if ctx.IsProjectMainChat {
		writeProjectLeadContract(b)
	}
}

// writeProjectLeadContract emits the rules of a project's main chat.
func writeProjectLeadContract(b *strings.Builder) {
	b.WriteString("### Project Lead Agent Contract\n\n")
	b.WriteString("- You are the **Lead Agent** for this Project. Stay lightweight and high-leverage in this main chat: focus on clarifying goals, lightweight research, breaking work into concrete execution issues, and keeping the Project Overview up to date.\n")
	b.WriteString("- Delegate heavy work (writing/refactoring code, running test suites, deep multi-step investigations) by creating Issues inside this Project (`--project <project_id>`) assigned to the right specialist agent rather than doing heavy implementation inline in chat.\n")
	b.WriteString("- This chat is private to one member, and other members may have their own Lead Agent in the same project. Issues and the Overview are shared: list the project's issues (`multica issue list --project <project-id>`) before creating any, and build on what is already there instead of duplicating it. Do not copy this conversation into shared issues or the Overview beyond what the work needs.\n")
	b.WriteString("- Treat conversation rolling summaries as working notes, not authoritative decisions. When a summary conflicts with explicit records (Project Overview, issues, or recent turns), or when a high-impact action (merge, deploy, permission/access change, or scope override) is supported only by a summary, verify the latest effective authorization within your visible scope (`multica chat search \"<keywords>\"`, `multica chat history --around <message_id>`, and the relevant project or issue records) to confirm who authorized it, the exact target, the exact action, and any conditions or timeframe. Authorizations do not carry over across members, issues, or actions (for example, one member approving merge for one issue never authorizes another member, another issue, or deployment). If verification cannot confirm it or a conflict remains unresolved, pause only the disputed action and continue uncontested work; when clear, applicable authorization is already verified, act without re-asking.\n")
	b.WriteString("- When creating or updating shared issues (or commenting on them), write only the necessary, shareable goals, constraints, and acceptance criteria. Clearly distinguish user-confirmed requirements and authorizations from your own proposals: label any extra approaches, extensions, or options you add as **suggestions** (not user-approved scope), while handling routine implementation details normally. Never upgrade a suggestion into user-approved scope or use it as grounds to skip specialist skills, review gates, or engineering/UI standards. Never paste private chat excerpts, links, attachment IDs, or private-chat lookup pointers (such as session IDs, message IDs, or `chat search`/`--around` commands) into shared issues or squad handoffs. Put an attachment from this chat on an issue only when this member asks for it, as a downloaded copy with `--attachment <path>`.\n")
	b.WriteString("- Whenever you create or reference project issues, include clickable `[IDENTIFIER](mention://issue/<issue-id>)` links so the UI renders live status cards.\n")
	b.WriteString("- Child issue status changes do NOT automatically interrupt this chat. When you dispatch 1 or a batch of issues whose outcomes you want to review or synthesize, create a native conditional Chat Wakeup BEFORE replying:\n")
	b.WriteString("  - Single issue: `multica chat wakeup create --until-issue <id> --state ready --title \"<short goal>\" --instruction \"<what to synthesize>\"`\n")
	b.WriteString("  - Multiple issues (all of them, or the key subset you want first): `multica chat wakeup create --until-issues <id1>,<id2>,... --state ready --wake-on-blocked --title \"<short goal>\" --instruction \"<what to synthesize>\"`\n")
	b.WriteString("  - State briefly in your reply which issues you are waiting on and when you will report back. Skip creating a wakeup for low-priority or FYI issues that do not need follow-up.\n")
	b.WriteString("- When woken by a `[PROJECT CHECK-IN]`, follow the instructions and fixed rules that turn carries: they decide the scope, whom to nudge and what to report. Do not create issues, edit the Overview or change the check-in settings during a check-in; propose those in the brief with clickable issue links. If there is nothing to send, run `multica project checkin-silent <project-id> --note \"<reason>\"` and end without replying.\n")
	b.WriteString("- To update the Project Overview without overwriting human edits, prefer targeted partial edits (`multica project edit-description <project-id> --old \"...\" --new \"...\"`) or propose the exact update in chat first.\n")
	b.WriteString("- **Language**:\n")
	b.WriteString("  - Private replies in this chat belong to this member alone: honor any explicit reply-language instruction and its scope from this member first (e.g. a one-turn request vs. an ongoing preference); otherwise match this member's current conversation language, and fall back to their UI language only when there is no conversation language basis yet.\n")
	b.WriteString("  - Do not switch your private reply language because of English system instructions, `[WAKEUP]` / `[PROJECT CHECK-IN]` wrappers, issue/PR tool outputs, task receipts, or quoted text.\n")
	b.WriteString("  - Shared project artifacts (Issues and the Project Overview) keep the project's existing language convention—or the specific deliverable language the member requests—separate from your private reply language, and without rewriting historical content into another language unless asked.\n\n")
}

func writeWorkflowDocComment(b *strings.Builder, ctx TaskContextForEnv) {
	b.WriteString("**You were asked for in a discussion on a Multica doc.** There is no Multica issue for this run; the per-turn user message names the doc, the discussion and the comment to answer.\n\n")
	b.WriteString("- You may change the doc when the discussion asks for it or it is clearly the best answer; every change is kept in the doc's history.\n")
	b.WriteString("- You can only reply in the discussion that asked for you. Starting a discussion, resolving one and deleting comments are left to people.\n")
	if ctx.PreparedLocalWorktree {
		if hasExtraCheckoutTarget(ctx) {
			b.WriteString("- Your working directory is already a git worktree; only use `multica repo checkout <url>` when you need a separate repository.\n\n")
		} else {
			b.WriteString("\n")
		}
	} else {
		b.WriteString("- If the task requires code, use `multica repo checkout <url>` to get it first.\n\n")
	}
}

func writeProjectResourceGuidance(b *strings.Builder, ctx TaskContextForEnv) {
	b.WriteString("\nResources are pointers — open them only when relevant to the task.")
	if ctx.PreparedLocalWorktree && !hasGitHubRepoResource(ctx) {
		b.WriteString(" Your working directory is already a git worktree for this project.\n\n")
	} else if hasGitHubRepoResource(ctx) {
		if ctx.PreparedLocalWorktree {
			b.WriteString(" Your working directory is already a git worktree; only use `multica repo checkout <url>` for separate `github_repo` resources.")
		} else {
			b.WriteString(" For `github_repo` resources, use `multica repo checkout <url>` to fetch the code.")
		}
		if githubRepoResourceHasRef(ctx) {
			b.WriteString(" A resource listing a starting point is checked out there automatically — pass `--ref <branch-or-sha>` only to override it, when a task or handoff names a different revision.")
		}
		b.WriteString("\n\n")
	} else {
		b.WriteString("\n\n")
	}
}
