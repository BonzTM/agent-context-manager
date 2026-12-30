package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/BurntSushi/toml"

	"github.com/bonztm/agent-context-manager/internal/agents"
	"github.com/bonztm/agent-context-manager/internal/core"
	"github.com/bonztm/agent-context-manager/internal/install"
)

// hostHooks is the hook schema that Claude Code and Codex share.
type hostHooks map[string][]struct {
	Matcher string `json:"matcher"`
	Hooks   []struct {
		Command string `json:"command"`
	} `json:"hooks"`
}

func readHostHooks(path string) (hostHooks, error) {
	content, err := readBoundedConfig(path)
	if err != nil {
		return nil, err
	}
	var config struct {
		Hooks hostHooks `json:"hooks"`
	}
	if err := json.Unmarshal(content, &config); err != nil {
		return nil, fmt.Errorf("doctor: parse hooks in %s: %w", path, err)
	}
	return config.Hooks, nil
}

// find returns the position of acm's hook for spec: the entry and the command in it.
func (h hostHooks) find(agent core.Agent, spec agents.HookSpec) (entry, command int, found bool) {
	for i, group := range h[spec.Event] {
		for j, hook := range group.Hooks {
			if strings.Contains(hook.Command, spec.Command(agent)) && spec.Selects(group.Matcher) {
				return i, j, true
			}
		}
	}
	return 0, 0, false
}

// checkClaudeHooks reports the hooks that an acm installation for Claude Code
// lacks, for example because an older acm made it. It returns nil when no
// settings file mentions acm, because then acm is not in use there.
func checkClaudeHooks(projectRoot, home string) ([]string, error) {
	paths := []string{filepath.Join(home, ".claude", "settings.json")}
	if projectRoot != "" {
		for _, name := range []string{"settings.json", "settings.local.json"} {
			paths = append(paths, filepath.Join(projectRoot, ".claude", name))
		}
	}
	present := map[string]bool{}
	for _, path := range paths {
		hooks, err := readHostHooks(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, spec := range agents.HookSpecs(core.AgentClaude) {
			if _, _, found := hooks.find(core.AgentClaude, spec); found {
				present[spec.Event] = true
			}
		}
	}
	if len(present) == 0 {
		return nil, nil
	}
	return missingHookFindings(core.AgentClaude, "Claude Code", present), nil
}

func missingHookFindings(agent core.Agent, name string, present map[string]bool) []string {
	var findings []string
	for _, spec := range agents.HookSpecs(agent) {
		if !present[spec.Event] {
			findings = append(findings, fmt.Sprintf("%s %s ACM hook is missing; run 'acm init %s --global'", name, spec.Event, agent))
		}
	}
	return findings
}

func checkCodexHooks(path string) ([]string, error) {
	hooks, err := readHostHooks(path)
	if errors.Is(err, os.ErrNotExist) {
		return []string{"Codex hooks.json is missing ACM hooks; run 'acm init codex --global'"}, nil
	}
	if err != nil {
		return nil, err
	}
	present := map[string]bool{}
	for _, spec := range agents.HookSpecs(core.AgentCodex) {
		_, _, present[spec.Event] = hooks.find(core.AgentCodex, spec)
	}
	return missingHookFindings(core.AgentCodex, "Codex", present), nil
}

// codexTrust is the state that Codex keeps for one hook.
type codexTrust struct {
	TrustedHash string `toml:"trusted_hash"`
	Enabled     *bool  `toml:"enabled"`
}

// readCodexTrust reads [hooks.state] by key. A missing file holds no trust; ok is
// false for a file that cannot be read.
func readCodexTrust(path string) (trust map[string]codexTrust, ok bool) {
	content, err := readBoundedConfig(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, false
	}
	var config struct {
		Hooks struct {
			State map[string]codexTrust `toml:"state"`
		} `toml:"hooks"`
	}
	_, err = toml.Decode(string(content), &config)
	return config.Hooks.State, err == nil
}

// codexTrustWarning names the acm hooks that Codex skips. The keys under
// [hooks.state] in config.toml ("<file>:<event>:<entry>:<command>") were observed
// with codex-cli 0.180.0 and are not documented, so this is only a warning. A
// record for an older version of a hook cannot be recognized.
func codexTrustWarning(codexDir string) string {
	hooksPath := filepath.Join(codexDir, "hooks.json")
	hooks, err := readHostHooks(hooksPath)
	if err != nil {
		return "" // checkCodexHooks reports it
	}
	trust, ok := readCodexTrust(filepath.Join(codexDir, "config.toml"))
	if !ok {
		return ""
	}
	var skipped []string
	for _, spec := range agents.HookSpecs(core.AgentCodex) {
		entry, command, found := hooks.find(core.AgentCodex, spec)
		if !found {
			continue
		}
		position := fmt.Sprintf(":%s:%d:%d", snakeCase(spec.Event), entry, command)
		state, recorded := trust[hooksPath+position]
		if resolved, rErr := filepath.EvalSymlinks(hooksPath); !recorded && rErr == nil {
			state = trust[resolved+position]
		}
		if state.TrustedHash == "" || (state.Enabled != nil && !*state.Enabled) {
			skipped = append(skipped, spec.Event)
		}
	}
	if len(skipped) == 0 {
		return ""
	}
	return "Codex has no trust record for these acm hooks and skips them: " + strings.Join(skipped, ", ") + ". Start codex, enter /hooks, and trust them."
}

func snakeCase(name string) string {
	var out strings.Builder
	for i, r := range name {
		if unicode.IsUpper(r) && i > 0 {
			out.WriteByte('_')
		}
		out.WriteRune(unicode.ToLower(r))
	}
	return out.String()
}

func checkOpenCodePlugin(home string) ([]string, error) {
	path, outdated, err := install.OpenCodePluginOutdated(home)
	if err != nil || !outdated {
		return nil, err
	}
	return []string{fmt.Sprintf("OpenCode plugin %s differs from this acm version; run 'acm init opencode --global'", path)}, nil
}
