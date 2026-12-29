package execenv

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRuntimeBriefSlimLengthAndKeyRulesByKind(t *testing.T) {
	t.Parallel()

	skills := []SkillContextForEnv{
		{Name: "multica-platform", BuiltinName: "multica-platform", Description: "Multica platform contracts"},
		{Name: "myai-multica", Description: "Workspace workflow"},
	}
	worktreeOnly := []ProjectResourceForEnv{
		{
			ID:           "res-wt",
			ResourceType: "local_directory",
			ResourceRef:  []byte(`{"daemon_id":"d-1","local_path":"/work/demo","execution_mode":"worktree"}`),
		},
	}
	worktreeAndRepo := []ProjectResourceForEnv{
		worktreeOnly[0],
		{
			ID:           "res-gh",
			ResourceType: "github_repo",
			ResourceRef:  []byte(`{"url":"https://github.com/plotome/multica"}`),
		},
	}
	repos := []RepoContextForEnv{{URL: "https://github.com/plotome/multica"}}

	fixtures := map[string]TaskContextForEnv{
		"chat": {
			ChatSessionID: "c-1", AgentName: "Astra", AgentID: "a-1",
			DocsEnabled: true, AgentSkills: skills,
			ProjectID: "p-1", ProjectTitle: "Demo", PreparedLocalWorktree: true, ProjectResources: worktreeOnly,
		},
		"issue": {
			IssueID: "i-1", AgentName: "Fixer", AgentID: "a-2",
			DocsEnabled: true, AgentSkills: skills, Repos: repos,
			ProjectID: "p-1", ProjectTitle: "Demo", PreparedLocalWorktree: true, ProjectResources: worktreeAndRepo,
		},
		"doc_comment": {
			DocID: "d-1", AgentName: "Doc", AgentID: "a-5",
			DocsEnabled: true, AgentSkills: skills,
			ProjectID: "p-1", ProjectTitle: "Demo", PreparedLocalWorktree: true, ProjectResources: worktreeOnly,
		},
		"run_only": {
			AutopilotRunID: "r-1", AgentName: "Auto", AgentID: "a-3",
			DocsEnabled: true, AgentSkills: skills, Repos: repos,
			ProjectID: "p-1", ProjectTitle: "Demo", PreparedLocalWorktree: true, ProjectResources: worktreeAndRepo,
		},
		"quick-create": {
			QuickCreatePrompt: "create an issue", AgentName: "Helper", AgentID: "a-4",
			DocsEnabled: true, AgentSkills: skills,
			ProjectID: "p-1", ProjectTitle: "Demo", PreparedLocalWorktree: true, ProjectResources: worktreeOnly,
		},
	}

	rendered := make(map[string]string, len(fixtures))
	for name, ctx := range fixtures {
		out := buildMetaSkillContent("claude", ctx)
		rendered[name] = out
		t.Logf("%-14s bytes=%5d runes=%5d", name, len(out), utf8.RuneCountInString(out))
	}

	// Length ceilings: non-issue kinds stay substantially smaller than issue
	// because detailed issue manuals are deferred to --help / multica-platform.
	// Chat has a little more room for upstream's notes on resumed copies of these
	// instructions (#13552) and on searching stored messages (#13592). Every kind
	// that lists skills also says where their files are installed (#13103), and
	// when the local lark-cli may be used (#14020).
	if len(rendered["chat"]) >= 10600 {
		t.Errorf("chat brief grew too large: %d bytes (want < 10600)", len(rendered["chat"]))
	}
	if !strings.Contains(rendered["chat"], "multica chat search") {
		t.Error("chat brief does not say how to search earlier messages")
	}
	if len(rendered["doc_comment"]) >= 10350 {
		t.Errorf("doc discussion brief grew too large: %d bytes (want < 10350)", len(rendered["doc_comment"]))
	}
	if len(rendered["run_only"]) >= 10450 {
		t.Errorf("run_only brief grew too large: %d bytes (want < 10450)", len(rendered["run_only"]))
	}
	if len(rendered["quick-create"]) >= 7000 {
		t.Errorf("quick-create brief grew too large: %d bytes (want < 7000)", len(rendered["quick-create"]))
	}
	if len(rendered["chat"]) >= len(rendered["issue"])/2 {
		t.Errorf("chat brief (%d bytes) should stay under half of issue brief (%d bytes)", len(rendered["chat"]), len(rendered["issue"]))
	}

	// CLI and delivery invariants also apply to isolated quick-create runs.
	for name, out := range rendered {
		for _, want := range []string{
			"MULTICA_CLI_PATH",
			"## Available Commands",
			"`multica --help`",
			"## Shell Safety",
			"Do not merge them (`2>&1`)",
			"## Important: Always Use the `multica` CLI",
			"never `curl` / `wget`",
			"## Output",
			"Runtime-local paths are never deliverables",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("%s brief missing invariant %q", name, want)
			}
		}
	}

	for _, name := range []string{"chat", "issue", "doc_comment", "run_only"} {
		for _, want := range []string{"## Background Task Safety", "multica issue wakeup create",
			"multica chat wakeup create", "multica daemon status --output json", "## Agent Identity"} {
			if !strings.Contains(rendered[name], want) {
				t.Errorf("%s brief missing lifecycle invariant %q", name, want)
			}
		}
	}

	// Kind-specific rules remain intact.
	for _, want := range []string{
		"`multica-platform` skill",
		"`multica chat wakeup create --help`",
		"`multica attachment upload <local-path>`",
		"Workspace Docs are the shared knowledge base (SSOT)",
	} {
		if !strings.Contains(rendered["chat"], want) {
			t.Errorf("chat brief missing %q", want)
		}
	}
	for _, want := range []string{
		"## Instruction Precedence",
		"## Sub-issue Creation",
		"## Comment Formatting",
		"## Mentions",
		"## Attachments",
		"`multica issue wakeup create --help`",
		"`--attachment <path>` to `multica issue comment add`",
	} {
		if !strings.Contains(rendered["issue"], want) {
			t.Errorf("issue brief missing %q", want)
		}
	}
	if !strings.Contains(rendered["run_only"], AutopilotIssueCommandsGuard) {
		t.Errorf("run_only brief missing AutopilotIssueCommandsGuard")
	}
	for _, want := range []string{
		"Hard guardrails:",
		"Created <identifier-or-id>: <title>",
		"--description-file <path>",
	} {
		if !strings.Contains(rendered["quick-create"], want) {
			t.Errorf("quick-create brief missing %q", want)
		}
	}
	// Quick-create skips irrelevant CI/persistent-service paragraphs.
	for _, banned := range []string{
		"gh pr checks --watch",
		"persistent service handoff",
	} {
		if strings.Contains(rendered["quick-create"], banned) {
			t.Errorf("quick-create brief should omit irrelevant lifecycle rule %q", banned)
		}
	}
}

func TestRuntimeBriefSkipsDuplicateCheckoutWhenWorktreeExists(t *testing.T) {
	t.Parallel()

	worktreeRes := []ProjectResourceForEnv{
		{
			ID:           "res-wt",
			ResourceType: "local_directory",
			ResourceRef:  []byte(`{"daemon_id":"d-1","local_path":"/work/demo","execution_mode":"worktree"}`),
		},
	}

	// Worktree-only project (no separate github_repo or workspace Repos):
	// never prompt `multica repo checkout` across chat, issue, run_only, or doc_comment.
	for name, ctx := range map[string]TaskContextForEnv{
		"chat": {
			ChatSessionID: "c-1", ProjectID: "p-1", ProjectTitle: "Demo",
			PreparedLocalWorktree: true, ProjectResources: worktreeRes,
		},
		"issue": {
			IssueID: "i-1", ProjectID: "p-1", ProjectTitle: "Demo",
			PreparedLocalWorktree: true, ProjectResources: worktreeRes,
		},
		"run_only": {
			AutopilotRunID: "r-1", ProjectID: "p-1", ProjectTitle: "Demo",
			PreparedLocalWorktree: true, ProjectResources: worktreeRes,
		},
		"doc_comment": {
			DocID: "d-1", ProjectID: "p-1", ProjectTitle: "Demo",
			PreparedLocalWorktree: true, ProjectResources: worktreeRes,
		},
	} {
		out := buildMetaSkillContent("claude", ctx)
		if strings.Contains(out, "multica repo checkout") {
			t.Errorf("%s worktree-only brief must not prompt `multica repo checkout`\n---\n%s", name, out)
		}
		if !strings.Contains(out, "Your working directory is already a git worktree for this project.") {
			t.Errorf("%s worktree-only brief should state the existing worktree in Project Context\n---\n%s", name, out)
		}
	}

	unprepared := buildMetaSkillContent("claude", TaskContextForEnv{
		ChatSessionID: "c-1", ProjectID: "p-1", ProjectTitle: "Demo",
		ProjectResources: worktreeRes,
	})
	if !strings.Contains(unprepared, "multica repo checkout") || strings.Contains(unprepared, "already a git worktree") {
		t.Fatal("an attached worktree resource alone must not imply that a checkout was prepared")
	}

	// Worktree + additional github_repo: clarify that the workdir is already a
	// git worktree and repo checkout is only for separate repositories.
	mixedCtx := TaskContextForEnv{
		ChatSessionID:         "c-1",
		ProjectID:             "p-1",
		ProjectTitle:          "Demo",
		PreparedLocalWorktree: true,
		Repos:                 []RepoContextForEnv{{URL: "https://github.com/plotome/multica"}},
		ProjectResources: append(append([]ProjectResourceForEnv{}, worktreeRes...), ProjectResourceForEnv{
			ID:           "res-gh",
			ResourceType: "github_repo",
			ResourceRef:  []byte(`{"url":"https://github.com/plotome/multica"}`),
		}),
	}
	mixedOut := buildMetaSkillContent("claude", mixedCtx)
	if strings.Contains(mixedOut, "--fresh") {
		t.Error("mixed worktree+repo chat brief advertises destructive checkout")
	}
	for _, want := range []string{
		"only for additional repositories beyond your current worktree",
		"only use `multica repo checkout <url>` for separate `github_repo` resources",
		"only use `multica repo checkout <url> [--ref <branch-or-sha>]` when you need a separate repository",
	} {
		if !strings.Contains(mixedOut, want) {
			t.Errorf("mixed worktree+repo chat brief missing %q\n---\n%s", want, mixedOut)
		}
	}
	mixedCtx.ChatSessionID = ""
	mixedCtx.IssueID = "i-1"
	if strings.Contains(availableCommandsSection(t, buildMetaSkillContent("claude", mixedCtx)), "--fresh") {
		t.Error("mixed worktree+repo issue brief advertises destructive checkout")
	}
}

func TestRuntimeBriefPreservesProviderDifferencesAcrossKinds(t *testing.T) {
	t.Parallel()

	skills := []SkillContextForEnv{
		{Name: "multica-platform", BuiltinName: "multica-platform", Description: "Platform contracts"},
	}
	for name, ctx := range map[string]TaskContextForEnv{
		"chat":     {ChatSessionID: "c-1", AgentSkills: skills},
		"issue":    {IssueID: "i-1", AgentSkills: skills},
		"run_only": {AutopilotRunID: "r-1", AgentSkills: skills},
	} {
		agy := buildMetaSkillContent("antigravity", ctx)
		if !strings.Contains(agy, "yield the model subturn while waiting") {
			t.Errorf("%s/antigravity missing model-subturn rule", name)
		}
		claude := buildMetaSkillContent("claude", ctx)
		if !strings.Contains(claude, "Never background-and-yield") {
			t.Errorf("%s/claude missing Never background-and-yield rule", name)
		}
		trae := buildMetaSkillContent("traecli", ctx)
		if !strings.Contains(trae, "SKILL.md") {
			t.Errorf("%s/traecli missing explicit SKILL.md path index", name)
		}
	}
}
