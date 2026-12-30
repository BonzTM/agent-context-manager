// Package install performs global, idempotent, non-destructive installation of
// acm's hooks and drill-down instructions into a host agent's user-level
// configuration. A single install applies to every project, because acm
// resolves the per-project database from the working directory at hook time.
//
// Edits are safe by construction: JSON and TOML configs are parsed before they
// are changed, acm's entries are inserted into the existing text, and instruction
// blocks are marker-guarded so re-running updates in place. acm never overwrites a config
// it cannot parse.
package install

import (
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/bonztm/agent-context-manager/internal/agents"
	"github.com/bonztm/agent-context-manager/internal/core"
)

// opencodePluginSrc is the canonical OpenCode plugin, embedded so a global
// install can drop it into OpenCode's auto-load directory with no npm step.
//
//go:embed assets/opencode-acm.ts
var opencodePluginSrc string

// Change describes one configuration file edit (real or, in a dry run, planned).
type Change struct {
	Path    string
	Summary string
	Applied bool
	Skipped bool
}

// Result is the outcome of an install run.
type Result struct {
	Agent   core.Agent
	Apply   bool
	Changes []Change
	Notes   []string
}

// Run installs acm globally for an agent under home. When apply is false it is a
// dry run: it reports what would change without writing anything.
func Run(agent core.Agent, home string, apply bool) (Result, error) {
	res := Result{Agent: agent, Apply: apply}
	var err error
	switch agent {
	case core.AgentClaude:
		err = res.installClaude(home)
	case core.AgentCodex:
		err = res.installCodex(home)
	case core.AgentOpenCode:
		err = res.installOpenCode(home)
	case core.AgentAntigravity:
		err = res.installAntigravity(home)
	default:
		err = fmt.Errorf("install: unknown agent %q (want claude-code|codex|opencode|antigravity)", agent)
	}
	if err != nil {
		return Result{}, err
	}
	return res, nil
}

func (r *Result) installClaude(home string) error {
	if err := r.add(claudeSettings(home, r.Apply)); err != nil {
		return err
	}
	return r.add(instructions(filepath.Join(home, ".claude", "CLAUDE.md"), r.Apply))
}

func (r *Result) installCodex(home string) error {
	if err := r.add(codexHooks(home, r.Apply)); err != nil {
		return err
	}
	if err := r.add(codexNotify(home, r.Apply)); err != nil {
		return err
	}
	r.Notes = append(r.Notes,
		agents.CodexTrustNote,
		"Codex hooks (~/.codex/hooks.json) are user-level and need no project trust. notify (assistant-turn capture) is set in ~/.codex/config.toml and must be global, which it now is.")
	return r.add(instructions(filepath.Join(home, ".codex", "AGENTS.md"), r.Apply))
}

func (r *Result) installOpenCode(home string) error {
	if err := r.add(opencodePlugin(home, r.Apply)); err != nil {
		return err
	}
	if err := r.add(instructions(filepath.Join(opencodeConfigDir(home), "AGENTS.md"), r.Apply)); err != nil {
		return err
	}
	r.Notes = append(r.Notes,
		"The OpenCode plugin (OpenCode 2.x) is auto-loaded from its directory (no opencode.json edit needed) and shells out to 'acm' — ensure the binary is on PATH.")
	legacy, err := legacyOpencodePluginNote(home)
	if err == nil && legacy != "" {
		r.Notes = append(r.Notes, legacy)
	}
	return err
}

func (r *Result) installAntigravity(home string) error {
	if err := r.add(antigravityHooks(home, r.Apply)); err != nil {
		return err
	}
	r.Notes = append(r.Notes,
		"Antigravity hooks (~/.gemini/config/hooks.json) run with ~/.gemini/config as process cwd; acm hook resolves each project's .acm/ database from the payload's workspacePaths/cwd.")
	return r.add(instructions(filepath.Join(home, ".gemini", "AGENTS.md"), r.Apply))
}

func (r *Result) add(c Change, err error) error {
	if err != nil {
		return err
	}
	r.Changes = append(r.Changes, c)
	return nil
}

// --- Claude Code: ~/.claude/settings.json ---

func claudeSettings(home string, apply bool) (Change, error) {
	file, err := openJSONFile(filepath.Join(home, ".claude", "settings.json"))
	if err != nil {
		return Change{}, err
	}
	if err := ensureAllow(file, "Bash(acm:*)"); err != nil {
		return Change{}, err
	}
	if err := ensureHooks(file, core.AgentClaude); err != nil {
		return Change{}, err
	}
	return file.finish(apply, "hooks + Bash(acm:*) permission")
}

// --- Codex: ~/.codex/hooks.json (standalone JSON, same nested schema as Claude) ---

func codexHooks(home string, apply bool) (Change, error) {
	file, err := openJSONFile(filepath.Join(home, ".codex", "hooks.json"))
	if err != nil {
		return Change{}, err
	}
	if err := ensureHooks(file, core.AgentCodex); err != nil {
		return Change{}, err
	}
	return file.finish(apply, "capture and compaction hooks")
}

// --- Antigravity: ~/.gemini/config/hooks.json (named top-level hook blocks) ---

func antigravityHooks(home string, apply bool) (Change, error) {
	file, err := openJSONFile(filepath.Join(home, ".gemini", "config", "hooks.json"))
	if err != nil {
		return Change{}, err
	}
	if err := ensureFlatHookEntry(file, "PreInvocation"); err != nil {
		return Change{}, err
	}
	if err := ensureToolHookEntry(file); err != nil {
		return Change{}, err
	}
	if err := ensureFlatHookEntry(file, "Stop"); err != nil {
		return Change{}, err
	}
	return file.finish(apply, "PreInvocation + PostToolUse + Stop hooks")
}

const antigravityBlock = "acm"

func antigravityEntries(file *jsonFile, event string) []any {
	return anySlice(anyMap(file.root[antigravityBlock])[event])
}

func ensureFlatHookEntry(file *jsonFile, event string) error {
	command := agents.HookSpec{Event: event}.Command(core.AgentAntigravity)
	for _, e := range antigravityEntries(file, event) {
		if existing, ok := anyMap(e)["command"].(string); ok && strings.Contains(existing, command) {
			return nil
		}
	}
	return file.add(map[string]any{"type": "command", "command": command}, antigravityBlock, event)
}

func ensureToolHookEntry(file *jsonFile) error {
	spec := agents.HookSpec{Event: "PostToolUse", Matcher: "*"}
	for _, e := range antigravityEntries(file, spec.Event) {
		if runsCommand(anyMap(e), spec.Command(core.AgentAntigravity)) {
			return nil
		}
	}
	return file.add(groupedEntry(spec, core.AgentAntigravity), antigravityBlock, spec.Event)
}

func groupedEntry(spec agents.HookSpec, agent core.Agent) map[string]any {
	entry := map[string]any{"hooks": []any{map[string]any{"type": "command", "command": spec.Command(agent)}}}
	if spec.Matcher != "" {
		entry["matcher"] = spec.Matcher
	}
	return entry
}

func ensureAllow(file *jsonFile, permission string) error {
	if slices.Contains(anySlice(anyMap(file.root["permissions"])["allow"]), any(permission)) {
		return nil
	}
	return file.add(permission, "permissions", "allow")
}

// ensureHooks adds the hooks that acm needs and the file lacks, under the
// top-level "hooks" object. New entries go last, because Codex records trust by
// the position of an entry.
func ensureHooks(file *jsonFile, agent core.Agent) error {
	for _, spec := range agents.HookSpecs(agent) {
		if hasHook(anySlice(anyMap(file.root["hooks"])[spec.Event]), spec, agent) {
			continue
		}
		if err := file.add(groupedEntry(spec, agent), "hooks", spec.Event); err != nil {
			return err
		}
	}
	return nil
}

func hasHook(entries []any, spec agents.HookSpec, agent core.Agent) bool {
	for _, e := range entries {
		entry, ok := e.(map[string]any)
		if !ok {
			continue
		}
		matcher, isText := entry["matcher"].(string)
		if (isText && !spec.Selects(matcher)) || !runsCommand(entry, spec.Command(agent)) {
			continue
		}
		return true
	}
	return false
}

func runsCommand(entry map[string]any, command string) bool {
	for _, h := range anySlice(entry["hooks"]) {
		hook, ok := h.(map[string]any)
		if !ok {
			continue
		}
		if existing, ok := hook["command"].(string); ok && strings.Contains(existing, command) {
			return true
		}
	}
	return false
}

// --- OpenCode: drop the plugin into the auto-load directory ---

// opencodeLegacyPluginHeader opens the OpenCode 1.x acm plugin, which acm
// installed at plugin/acm.ts. OpenCode 2.x rejects its default export.
const opencodeLegacyPluginHeader = "// acm — OpenCode plugin.\n"

// opencodeConfigDir resolves OpenCode's config directory: $OPENCODE_CONFIG_DIR,
// then $XDG_CONFIG_HOME/opencode, else <home>/.config/opencode. OpenCode 2.x
// auto-loads each plugins/<name>/ directory under it as a local plugin, using
// server.ts as the server entrypoint — no opencode.json edit is needed.
func opencodeConfigDir(home string) string {
	if dir := os.Getenv("OPENCODE_CONFIG_DIR"); dir != "" {
		return dir
	}
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "opencode")
	}
	return filepath.Join(home, ".config", "opencode")
}

func opencodePlugin(home string, apply bool) (Change, error) {
	path := filepath.Join(opencodeConfigDir(home), "plugins", "acm", "server.ts")
	existing, err := readText(path)
	if err != nil {
		return Change{}, err
	}
	if existing == opencodePluginSrc {
		return Change{Path: path, Summary: "plugin up to date", Skipped: true}, nil
	}
	if apply {
		if wErr := writeText(path, opencodePluginSrc); wErr != nil {
			return Change{}, wErr
		}
	}
	what := "OpenCode plugin (auto-loaded)"
	if existing != "" {
		what = "OpenCode plugin (updated to current version)"
	}
	return Change{Path: path, Summary: verb(apply) + " " + what, Applied: apply}, nil
}

// OpenCodePluginOutdated reports whether an acm plugin is installed under home
// that differs from the one in this binary.
func OpenCodePluginOutdated(home string) (path string, outdated bool, err error) {
	path = filepath.Join(opencodeConfigDir(home), "plugins", "acm", "server.ts")
	text, err := readText(path)
	return path, text != "" && text != opencodePluginSrc, err
}

// legacyOpencodePluginNote reports an OpenCode 1.x acm plugin left at
// plugin/acm.ts. Install never deletes it: the user removes it by hand.
func legacyOpencodePluginNote(home string) (string, error) {
	path := filepath.Join(opencodeConfigDir(home), "plugin", "acm.ts")
	text, err := readText(path)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(text, opencodeLegacyPluginHeader) {
		return "", nil
	}
	return fmt.Sprintf("Found the OpenCode 1.x acm plugin at %s. OpenCode 2.x cannot load it and logs a warning on every start; "+
		"the plugin above replaces it. Remove it by hand: rm %q", path, path), nil
}

// --- Codex: ~/.codex/config.toml (top-level notify) ---

const acmNotifyMarker = "# acm: capture each turn's final assistant message"

const acmNotifyLine = `notify = ["acm", "hook", "--agent", "codex", "--event", "agent-turn-complete"]`

func codexNotify(home string, apply bool) (Change, error) {
	path := filepath.Join(home, ".codex", "config.toml")
	text, err := readText(path)
	if err != nil {
		return Change{}, err
	}
	var config map[string]any
	if _, err = toml.Decode(text, &config); err != nil {
		return Change{}, fmt.Errorf("install: parse %s: %w", path, err)
	}

	if _, exists := config["notify"]; exists {
		return Change{Path: path, Summary: "top-level notify already configured", Skipped: true}, nil
	}

	cleaned := removeLegacyACMNotify(text)
	newText := acmNotifyMarker + " (global)\n" + acmNotifyLine + "\n\n" + strings.TrimLeft(cleaned, "\r\n")
	var updated map[string]any
	if _, err = toml.Decode(newText, &updated); err != nil {
		return Change{}, fmt.Errorf("install: validate %s update: %w", path, err)
	}
	if _, exists := updated["notify"]; !exists {
		return Change{}, fmt.Errorf("install: validate %s update: top-level notify missing", path)
	}
	if apply {
		if wErr := writeText(path, newText); wErr != nil {
			return Change{}, wErr
		}
	}
	return Change{Path: path, Summary: verb(apply) + " notify (assistant-turn capture)", Applied: apply}, nil
}

func removeLegacyACMNotify(text string) string {
	lines := strings.SplitAfter(text, "\n")
	out := make([]string, 0, len(lines))
	for i := 0; i < len(lines); i++ {
		marker := strings.TrimSpace(lines[i])
		if marker != acmNotifyMarker && marker != acmNotifyMarker+" (global)" {
			out = append(out, lines[i])
			continue
		}
		if i+1 < len(lines) && strings.TrimSpace(lines[i+1]) == acmNotifyLine {
			i++
			continue
		}
		out = append(out, lines[i])
	}
	return strings.Join(out, "")
}

// --- Drill-down instructions (marker-guarded markdown append) ---

const (
	markerStart = "<!-- acm:start -->"
	markerEnd   = "<!-- acm:end -->"
)

func instructions(path string, apply bool) (Change, error) {
	text, err := readText(path)
	if err != nil {
		return Change{}, err
	}
	newText, changed, unmanaged := ensureInstructions(text, agents.DrillDownDoc)
	if unmanaged {
		return Change{
			Path:    path,
			Summary: "drill-down instructions present (added manually, without acm's markers — left untouched; wrap the block in " + markerStart + " / " + markerEnd + " to let acm manage updates)",
			Skipped: true,
		}, nil
	}
	if !changed {
		return Change{Path: path, Summary: "drill-down instructions present", Skipped: true}, nil
	}
	if apply {
		if wErr := writeText(path, newText); wErr != nil {
			return Change{}, wErr
		}
	}
	return Change{Path: path, Summary: verb(apply) + " drill-down instructions", Applied: apply}, nil
}

// instructionsHeading identifies the drill-down block even when a user pasted
// it by hand without acm's markers, so init never appends a duplicate copy.
var instructionsHeading = strings.SplitN(agents.DrillDownDoc, "\n", 2)[0]

// ensureInstructions returns the updated file text. unmanaged reports that the
// block's heading exists outside acm's markers (a hand-maintained copy), which
// acm deliberately refuses to touch or duplicate.
func ensureInstructions(text, block string) (newText string, changed, unmanaged bool) {
	wrapped := markerStart + "\n" + strings.TrimRight(block, "\n") + "\n" + markerEnd
	start := strings.Index(text, markerStart)
	end := strings.Index(text, markerEnd)
	if start >= 0 && end > start {
		updated := text[:start] + wrapped + text[end+len(markerEnd):]
		return updated, updated != text, false
	}
	if strings.Contains(text, instructionsHeading) {
		return text, false, true
	}
	if strings.TrimSpace(text) == "" {
		return wrapped + "\n", true, false
	}
	return strings.TrimRight(text, "\n") + "\n\n" + wrapped + "\n", true, false
}

// --- shared helpers ---

func verb(apply bool) string {
	if apply {
		return "installed"
	}
	return "would install"
}

// anyMap returns v as an object, or nil.
func anyMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

// anySlice returns v as an array, or nil.
func anySlice(v any) []any {
	if s, ok := v.([]any); ok {
		return s
	}
	return nil
}

func readText(path string) (string, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("install: read %s: %w", path, err)
	}
	return string(data), nil
}

func writeText(path, text string) error {
	return writeFile(path, []byte(text))
}

// writeFile writes atomically (temp file + rename in the same directory) so a
// crash mid-write can never truncate or corrupt a user's live agent config.
// Symlinks are followed first and the rename replaces the final TARGET, never
// the link itself — users commonly symlink CLAUDE.md/AGENTS.md (or a whole
// config) into a dotfiles repo, and a naive rename would orphan that link by
// converting it into a regular file. An existing target's file mode is
// preserved; new files are created 0600.
func writeFile(path string, data []byte) error {
	target, err := resolveSymlinks(path)
	if err != nil {
		return fmt.Errorf("install: resolve %s: %w", path, err)
	}

	mode := os.FileMode(0o600)
	if fi, sErr := os.Stat(target); sErr == nil {
		mode = fi.Mode().Perm()
	}

	dir := filepath.Dir(target)
	if mkErr := os.MkdirAll(dir, 0o750); mkErr != nil {
		return fmt.Errorf("install: create dir for %s: %w", target, mkErr)
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(target)+".tmp-*")
	if err != nil {
		return fmt.Errorf("install: create temp for %s: %w", target, err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }() // no-op after a successful rename

	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("install: chmod temp for %s: %w", target, err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("install: write temp for %s: %w", target, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("install: close temp for %s: %w", target, err)
	}
	if err := os.Rename(tmpName, target); err != nil {
		return fmt.Errorf("install: replace %s: %w", target, err)
	}
	return nil
}

// resolveSymlinks walks the symlink chain by hand so that, unlike
// filepath.EvalSymlinks, a DANGLING final link still resolves to the intended
// target location (the file is then created there and the link starts working).
func resolveSymlinks(path string) (string, error) {
	const maxHops = 40
	resolved := path
	for range maxHops {
		fi, err := os.Lstat(resolved)
		if errors.Is(err, os.ErrNotExist) {
			return resolved, nil // does not exist yet; create here
		}
		if err != nil {
			return "", err
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			return resolved, nil
		}
		next, err := os.Readlink(resolved)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(next) {
			next = filepath.Join(filepath.Dir(resolved), next)
		}
		resolved = next
	}
	return "", errors.New("too many levels of symbolic links")
}
