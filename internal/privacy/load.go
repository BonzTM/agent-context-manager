package privacy

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/BurntSushi/toml"
)

const (
	// FileName is the committable project-root privacy policy.
	FileName       = ".acm-policy.toml"
	maxPolicyBytes = 1 << 20
	maxPolicyRules = 128
)

type diskPolicy struct {
	Redact                *bool    `toml:"redact"`
	ExcludeSessions       []string `toml:"exclude_sessions"` // compatibility alias for stateless_sessions
	IgnoreSessions        []string `toml:"ignore_sessions"`
	StatelessSessions     []string `toml:"stateless_sessions"`
	ExcludeTools          []string `toml:"exclude_tools"`
	ExcludePaths          []string `toml:"exclude_paths"`
	ExcludeContentClasses []string `toml:"exclude_content_classes"`
	AllowValues           []string `toml:"allow_values"`
}

// Load reads a project policy. A missing file returns secure redaction
// defaults; exclusions are opt-in.
func Load(projectRoot string) (*Policy, error) {
	config := diskPolicy{}
	path := filepath.Join(projectRoot, FileName)
	content, err := readPolicy(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if err == nil {
		if _, err = toml.Decode(string(content), &config); err != nil {
			return nil, fmt.Errorf("privacy: parse %s: %w", path, err)
		}
	}
	return newPolicy(config)
}

func newPolicy(config diskPolicy) (*Policy, error) {
	redact := true
	if config.Redact != nil {
		redact = *config.Redact
	}
	if err := validateRules(config); err != nil {
		return nil, err
	}
	detectors, err := compileDetectors()
	if err != nil {
		return nil, err
	}
	known := append(secretClasses(), classSecrets, classPersonal)
	excluded := make(map[string]bool, len(config.ExcludeContentClasses))
	for _, class := range config.ExcludeContentClasses {
		if !slices.Contains(known, class) {
			return nil, fmt.Errorf("privacy: unsupported content class %q", class)
		}
		excluded[class] = true
	}
	return &Policy{
		redact: redact, ignoreSessionGlobs: config.IgnoreSessions,
		statelessSessionGlobs: append(config.StatelessSessions, config.ExcludeSessions...), toolGlobs: config.ExcludeTools,
		pathGlobs: config.ExcludePaths, excludedClass: excluded, allowedValues: config.AllowValues,
		detectors: detectors,
	}, nil
}

func validateRules(config diskPolicy) error {
	ruleSets := [][]string{config.ExcludeSessions, config.IgnoreSessions, config.StatelessSessions, config.ExcludeTools, config.ExcludePaths}
	for _, rules := range ruleSets {
		if len(rules) > maxPolicyRules {
			return fmt.Errorf("privacy: rule count exceeds %d", maxPolicyRules)
		}
		for _, rule := range rules {
			if _, err := filepath.Match(rule, ""); err != nil {
				return fmt.Errorf("privacy: invalid glob %q: %w", rule, err)
			}
		}
	}
	if len(config.ExcludeContentClasses) > maxPolicyRules || len(config.AllowValues) > maxPolicyRules {
		return fmt.Errorf("privacy: rule count exceeds %d", maxPolicyRules)
	}
	return nil
}

func readPolicy(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	content, err := io.ReadAll(io.LimitReader(file, maxPolicyBytes+1))
	if err != nil {
		return nil, fmt.Errorf("privacy: read %s: %w", path, err)
	}
	if len(content) > maxPolicyBytes {
		return nil, fmt.Errorf("privacy: %s exceeds %d bytes", path, maxPolicyBytes)
	}
	return content, nil
}
