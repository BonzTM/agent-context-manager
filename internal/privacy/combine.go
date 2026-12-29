package privacy

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
)

// LoadCombined reads the policy file of every directory that has one and
// returns their most restrictive combination: redaction is on when any file
// leaves it on, every exclusion applies, and a value is allowed only when all
// files allow it. Directories without a file have no vote. With no file at all
// it returns the secure defaults.
func LoadCombined(dirs []string) (*Policy, error) {
	var combined *Policy
	for _, dir := range dirs {
		path := filepath.Join(dir, FileName)
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, fmt.Errorf("privacy: inspect %s: %w", path, err)
		}
		policy, err := Load(dir)
		if err != nil {
			return nil, err
		}
		if combined == nil {
			combined = policy
			continue
		}
		combined = combined.restrict(policy)
	}
	if combined == nil {
		return newPolicy(diskPolicy{})
	}
	return combined, nil
}

// restrict must merge every setting that a policy file can change.
func (policy *Policy) restrict(other *Policy) *Policy {
	merged := *policy
	merged.redact = policy.redact || other.redact
	merged.ignoreSessionGlobs = slices.Concat(policy.ignoreSessionGlobs, other.ignoreSessionGlobs)
	merged.statelessSessionGlobs = slices.Concat(policy.statelessSessionGlobs, other.statelessSessionGlobs)
	merged.toolGlobs = slices.Concat(policy.toolGlobs, other.toolGlobs)
	merged.pathGlobs = slices.Concat(policy.pathGlobs, other.pathGlobs)
	merged.excludedClass = maps.Clone(policy.excludedClass)
	maps.Copy(merged.excludedClass, other.excludedClass)
	merged.allowedValues = nil
	for _, value := range policy.allowedValues {
		if slices.Contains(other.allowedValues, value) {
			merged.allowedValues = append(merged.allowedValues, value)
		}
	}
	return &merged
}
