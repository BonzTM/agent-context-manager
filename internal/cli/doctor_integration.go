package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/bonztm/agent-context-manager/internal/core"
	"github.com/bonztm/agent-context-manager/internal/store"
)

const (
	maxIntegrationConfigBytes = 1 << 20
	maxDoctorConversations    = 1_000
	maxReportedRoleGaps       = 20
)

type integrationReport struct {
	CodexDetected       bool
	Executable          string
	LatestCapture       time.Time
	RoleGaps            []string
	RoleGapCount        int
	AntigravityDetected bool
	AntigravityExec     string
	AntigravityLatest   time.Time
	AntigravityRoleGaps []string
	AntigravityGapCount int
	Findings            []string
}

func checkIntegrations(ctx context.Context, sq *store.SQLite, dbPath, projectRoot, home string) (integrationReport, error) {
	report, err := checkCodexFiles(home)
	if err != nil {
		return report, err
	}
	report.Findings = append(report.Findings, permissionFindings(dbPath)...)
	if err := checkCodexConversations(ctx, sq, &report); err != nil {
		return report, err
	}
	if err := checkAntigravityIntegration(ctx, sq, projectRoot, home, &report); err != nil {
		return report, err
	}
	return report, nil
}

func checkCodexConversations(ctx context.Context, sq *store.SQLite, report *integrationReport) error {
	counts, err := sq.ConversationRoleCounts(ctx, core.AgentCodex, maxDoctorConversations)
	if err != nil {
		return err
	}
	for _, count := range counts {
		if count.UpdatedAt.After(report.LatestCapture) {
			report.LatestCapture = count.UpdatedAt
		}
		if count.Users > 0 && count.Assistants == 0 {
			report.RoleGapCount++
			if len(report.RoleGaps) < maxReportedRoleGaps {
				report.RoleGaps = append(report.RoleGaps, fmt.Sprintf("%s (user=%d tool=%d assistant=0)", count.ConversationID, count.Users, count.Tools))
			}
		}
	}
	if report.RoleGapCount > 0 {
		report.Findings = append(report.Findings, fmt.Sprintf("%d Codex conversation(s) have prompts but no assistant capture", report.RoleGapCount))
	}
	return nil
}

func checkAntigravityIntegration(ctx context.Context, sq *store.SQLite, projectRoot, home string, report *integrationReport) error {
	counts, err := sq.ConversationRoleCounts(ctx, core.AgentAntigravity, maxDoctorConversations)
	if err != nil {
		return err
	}
	detected, hookFindings, err := checkAntigravityHookLocations(projectRoot, home, len(counts) > 0)
	if err != nil || !detected {
		return err
	}
	report.AntigravityDetected = true
	report.Findings = append(report.Findings, hookFindings...)
	if execPath, lookErr := exec.LookPath("acm"); lookErr == nil {
		report.AntigravityExec = execPath
	} else {
		report.Findings = append(report.Findings, `Antigravity hook executable "acm" is not resolvable on PATH`)
	}
	recordAntigravityRoleGaps(counts, report)
	return nil
}

func checkAntigravityHookLocations(projectRoot, home string, hasConversations bool) (bool, []string, error) {
	paths := antigravityHookPaths(projectRoot, home)
	var findings []string
	foundACMBlock := false
	for _, path := range paths {
		hasACM, pathFindings, err := inspectAntigravityHooksFile(path)
		if err != nil {
			return false, nil, err
		}
		if hasACM {
			foundACMBlock = true
			findings = append(findings, pathFindings...)
		}
	}
	if foundACMBlock {
		return true, findings, nil
	}
	if !hasConversations {
		return false, nil, nil
	}
	return true, []string{`Antigravity hooks.json (.agents/hooks.json or ~/.gemini/config/hooks.json) is missing the top-level "acm" hook block`}, nil
}

func antigravityHookPaths(projectRoot, home string) []string {
	globalPath := filepath.Join(home, ".gemini", "config", "hooks.json")
	if projectRoot == "" {
		return []string{globalPath}
	}
	projectPath := filepath.Join(projectRoot, ".agents", "hooks.json")
	if filepath.Clean(projectPath) == filepath.Clean(globalPath) {
		return []string{globalPath}
	}
	return []string{projectPath, globalPath}
}

func recordAntigravityRoleGaps(counts []core.ConversationRoleCounts, report *integrationReport) {
	for _, count := range counts {
		if count.UpdatedAt.After(report.AntigravityLatest) {
			report.AntigravityLatest = count.UpdatedAt
		}
		if count.Users > 0 && count.Assistants == 0 {
			report.AntigravityGapCount++
			if len(report.AntigravityRoleGaps) < maxReportedRoleGaps {
				report.AntigravityRoleGaps = append(report.AntigravityRoleGaps, fmt.Sprintf("%s (user=%d tool=%d assistant=0)", count.ConversationID, count.Users, count.Tools))
			}
		}
	}
	if report.AntigravityGapCount > 0 {
		report.Findings = append(report.Findings, fmt.Sprintf("%d Antigravity conversation(s) have prompts but no assistant capture", report.AntigravityGapCount))
	}
}

type antigravityHookBlock struct {
	Enabled       *bool `json:"enabled"`
	PreInvocation []struct {
		Command string `json:"command"`
	} `json:"PreInvocation"`
	PostToolUse []struct {
		Hooks []struct {
			Command string `json:"command"`
		} `json:"hooks"`
	} `json:"PostToolUse"`
	Stop []struct {
		Command string `json:"command"`
	} `json:"Stop"`
}

func inspectAntigravityHooksFile(path string) (bool, []string, error) {
	content, err := readBoundedConfig(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil, nil
	}
	if err != nil {
		return false, nil, err
	}
	var root map[string]json.RawMessage
	if err = json.Unmarshal(content, &root); err != nil {
		return false, nil, fmt.Errorf("doctor: parse Antigravity hooks %s: %w", path, err)
	}
	rawACM, hasACM := root["acm"]
	if !hasACM {
		return false, nil, nil
	}
	var block antigravityHookBlock
	if err = json.Unmarshal(rawACM, &block); err != nil {
		return true, nil, fmt.Errorf("doctor: parse Antigravity acm hook block in %s: %w", path, err)
	}
	return true, antigravityHookFindings(block), nil
}

func antigravityHookFindings(block antigravityHookBlock) []string {
	var findings []string
	if block.Enabled != nil && !*block.Enabled {
		findings = append(findings, "Antigravity acm hook block is disabled")
	}
	if !hasFlatHookCommand(block.PreInvocation, "acm hook --agent antigravity --event PreInvocation") {
		findings = append(findings, "Antigravity PreInvocation ACM hook is missing")
	}
	if !hasHookCommand(block.PostToolUse, "acm hook --agent antigravity --event PostToolUse") {
		findings = append(findings, "Antigravity PostToolUse ACM hook is missing")
	}
	if !hasFlatHookCommand(block.Stop, "acm hook --agent antigravity --event Stop") {
		findings = append(findings, "Antigravity Stop ACM hook is missing")
	}
	return findings
}

func hasFlatHookCommand(entries []struct {
	Command string `json:"command"`
}, command string,
) bool {
	for _, entry := range entries {
		if entry.Command == command {
			return true
		}
	}
	return false
}

func checkCodexFiles(home string) (integrationReport, error) {
	codexDir := filepath.Join(home, ".codex")
	if _, err := os.Stat(codexDir); os.IsNotExist(err) {
		return integrationReport{}, nil
	} else if err != nil {
		return integrationReport{}, fmt.Errorf("doctor: inspect Codex directory: %w", err)
	}
	report := integrationReport{CodexDetected: true}
	notify, findings, err := checkCodexNotify(filepath.Join(codexDir, "config.toml"))
	if err != nil {
		return report, err
	}
	report.Findings = append(report.Findings, findings...)
	if len(notify) > 0 {
		report.Executable, err = exec.LookPath(notify[0])
		if err != nil {
			report.Findings = append(report.Findings, fmt.Sprintf("Codex notify executable %q is not resolvable", notify[0]))
		}
	}
	hookFindings, err := checkCodexHooks(filepath.Join(codexDir, "hooks.json"))
	report.Findings = append(report.Findings, hookFindings...)
	return report, err
}

func checkCodexNotify(path string) ([]string, []string, error) {
	content, err := readBoundedConfig(path)
	if os.IsNotExist(err) {
		return nil, []string{"Codex config.toml is missing the top-level ACM notify command"}, nil
	}
	if err != nil {
		return nil, nil, err
	}
	var config struct {
		Notify []string `toml:"notify"`
	}
	if _, err = toml.Decode(string(content), &config); err != nil {
		return nil, nil, fmt.Errorf("doctor: parse Codex config: %w", err)
	}
	if !isACMNotify(config.Notify) {
		return config.Notify, []string{"Codex config.toml is missing the top-level ACM notify command"}, nil
	}
	return config.Notify, nil, nil
}

func isACMNotify(command []string) bool {
	want := []string{"hook", "--agent", "codex", "--event", "agent-turn-complete"}
	if len(command) != len(want)+1 || filepath.Base(command[0]) != "acm" {
		return false
	}
	return strings.Join(command[1:], "\x00") == strings.Join(want, "\x00")
}

func checkCodexHooks(path string) ([]string, error) {
	content, err := readBoundedConfig(path)
	if os.IsNotExist(err) {
		return []string{"Codex hooks.json is missing ACM hooks"}, nil
	}
	if err != nil {
		return nil, err
	}
	var config struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err = json.Unmarshal(content, &config); err != nil {
		return nil, fmt.Errorf("doctor: parse Codex hooks: %w", err)
	}
	var findings []string
	for _, event := range []string{"UserPromptSubmit", "PostToolUse", "Stop"} {
		if !hasHookCommand(config.Hooks[event], "acm hook --agent codex --event "+event) {
			findings = append(findings, "Codex "+event+" ACM hook is missing")
		}
	}
	return findings, nil
}

func hasHookCommand(entries []struct {
	Hooks []struct {
		Command string `json:"command"`
	} `json:"hooks"`
}, command string,
) bool {
	for _, entry := range entries {
		for _, hook := range entry.Hooks {
			if hook.Command == command {
				return true
			}
		}
	}
	return false
}

func readBoundedConfig(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	content, err := io.ReadAll(io.LimitReader(file, maxIntegrationConfigBytes+1))
	if err != nil {
		return nil, fmt.Errorf("doctor: read %s: %w", path, err)
	}
	if len(content) > maxIntegrationConfigBytes {
		return nil, fmt.Errorf("doctor: config %s exceeds %d bytes", path, maxIntegrationConfigBytes)
	}
	return content, nil
}

// permissionFindings checks owner-only modes. Windows reports synthetic modes
// and protects the files by inherited ACLs, so there is nothing to compare.
func permissionFindings(dbPath string) []string {
	if runtime.GOOS == "windows" {
		return nil
	}
	var findings []string
	for _, path := range []string{dbPath, dbPath + "-wal", dbPath + "-shm"} {
		info, err := os.Stat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			findings = append(findings, fmt.Sprintf("cannot inspect permissions for %s: %v", path, err))
			continue
		}
		if info.Mode().Perm() != 0o600 {
			findings = append(findings, fmt.Sprintf("%s mode is %04o, want 0600", path, info.Mode().Perm()))
		}
	}
	return findings
}
