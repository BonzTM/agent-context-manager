package summarize

import "slices"

// Models used for headless calls. They are recorded with every summary.
const (
	ClaudeModel = "haiku"
	CodexModel  = "gpt-5.4-mini"
)

// A headless call runs the same program that acm is installed into. Without
// isolation the nested session fires acm's own global hooks and is captured as a
// new conversation. These flags are shared by every nested call so that no call
// site can leave one out.

// ClaudeIsolation returns the Claude Code flags that start a session without
// user hooks, plugins, skills, MCP servers, or CLAUDE.md files, and that leave no
// transcript behind. Hooks set by an administrator's managed policy still run; no
// flag turns those off. Callers add their own tool restriction.
func ClaudeIsolation() []string {
	return []string{
		"--safe-mode", "--strict-mcp-config",
		"--mcp-config", `{"mcpServers":{}}`, "--disable-slash-commands", "--no-chrome",
		"--no-session-persistence",
	}
}

// CodexIsolation returns the Codex flags that start an ephemeral read-only
// session without user configuration, rules, or hooks. Codex documents
// --ignore-user-config as skipping config.toml only, and acm's Codex hooks are in
// hooks.json, so hooks are turned off by feature as well.
func CodexIsolation() []string {
	return []string{
		"--sandbox", "read-only", "--ephemeral", "--color", "never",
		"--strict-config", "--ignore-user-config", "--ignore-rules", "--skip-git-repo-check",
		"--disable", "hooks",
	}
}

// ClaudeCommand is a single-response Claude Code call. It has no tools at all, so
// it cannot read or change anything. The prompt goes to stdin.
func ClaudeCommand() []string {
	return slices.Concat(
		[]string{"claude", "-p", "--model", ClaudeModel, "--output-format", "text"},
		ClaudeIsolation(), []string{"--tools", ""})
}

// CodexCommand is a single-response Codex call. The trailing "-" makes Codex read
// the prompt from stdin, which keeps it out of the process list and clear of the
// kernel's limit on argument size.
func CodexCommand() []string {
	return slices.Concat([]string{"codex", "exec"}, CodexIsolation(), []string{"-m", CodexModel, "-"})
}
