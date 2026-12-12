package execenv

import (
	"encoding/json"
	"strings"
)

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
		b.WriteString("- `multica issue <list|get|create|update|status|comment>` / `multica workspace get` — query or act on issues and workspace state; put multi-line or rich agent-authored bodies in `--description-file` / `--content-file` inside your working directory (never `/tmp` or shared paths).\n")
		b.WriteString("- `multica chat wakeup <create|list|get|update|disable|delete>` — schedule a follow-up wakeup before replying when waiting on someone else (`multica chat wakeup create --help`).\n")
	case kindAutopilotRunOnly:
		b.WriteString("- `multica issue <list|get|create|update|status|comment>` — only when autopilot instructions explicitly ask; put multi-line or rich bodies in `--description-file` / `--content-file` inside your working directory (never `/tmp` or shared paths).\n")
	}

	if ctx.DocsEnabled {
		b.WriteString("- `multica doc list|search|get|edit|update|move|history|restore|comment|folder` — read/edit existing workspace docs (`--help` for flags). Creating a doc or folder (`doc create`, `doc folder create`): follow the Workspace Docs rule under `## Output`.\n")
	}
	if !ctx.PreparedLocalWorktree {
		b.WriteString("- `multica repo checkout <url> [--ref <branch-or-sha>] [--fresh]` — fetch a workspace repo on a dedicated branch (`--help` for keep/reset semantics).\n")
	} else if hasExtraCheckoutTarget(ctx) {
		writeExtraRepoCheckout(b)
	}
	b.WriteString("\n")
	if kind != kindDocComment && ctx.IsSquadLeader {
		b.WriteString("### Squad maintenance\n")
		b.WriteString("- `multica squad member set-role <squad-id> --member-id <id> --member-type <agent|member> --role <role> [--output json]` — change role in place (use this instead of remove+add).\n\n")
	}
}

func writeExtraRepoCheckout(b *strings.Builder) {
	b.WriteString("- `multica repo checkout <url> [--ref <branch-or-sha>] [--fresh]` — only for additional repositories beyond your current worktree (`--help` for semantics).\n")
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
	b.WriteString("**You are in chat mode.** Respond conversationally, concisely, and directly.\n\n")
	b.WriteString("- Use the `multica` CLI (`multica --help`" + platformSkillManualPointer(ctx) + ") for issues, workspace info, or requested actions.\n")
	if ctx.PreparedLocalWorktree {
		if hasExtraCheckoutTarget(ctx) {
			b.WriteString("- Your working directory is already a git worktree; only use `multica repo checkout <url> [--ref <branch-or-sha>]` when you need a separate repository.\n")
		}
	} else {
		b.WriteString("- If the task requires code changes, use `multica repo checkout <url> [--ref <branch-or-sha>]` to get the code first.\n")
	}
	b.WriteString("- When you act toward someone else for the user (ask a person or agent something, hand off work, request a review, send an email or message) and they want the outcome back (a decision, an answer, a review, work done), or whenever you promise to report back later, create a chat wakeup before you reply — read `multica chat wakeup create --help` first. If they only wanted someone told, don't; when unsure, ask in your reply.\n\n")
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
