package cli

import (
	"os"
	"path/filepath"

	"github.com/bonztm/agent-context-manager/internal/agents"
	"github.com/bonztm/agent-context-manager/internal/config"
	"github.com/bonztm/agent-context-manager/internal/privacy"
)

// loadScope resolves the project of opts and its combined privacy policy. The
// configuration is also valid when only the policy fails to load.
func loadScope(opts config.Options) (config.Config, *privacy.Policy, error) {
	cfg, err := config.Load(opts)
	if err != nil {
		return config.Config{}, nil, err
	}
	policy, err := privacy.LoadCombined(cfg.PolicyDirs)
	return cfg, policy, err
}

// applyHookWorkDir rescopes the command to the directory in the hook payload.
// The payload describes the session, while the environment and the process
// working directory can belong to another project. A payload without a usable
// directory keeps the scope that was resolved at startup.
func (a *app) applyHookWorkDir(payload []byte) error {
	workDir := agents.HookWorkDir(payload)
	if !filepath.IsAbs(workDir) || !isExistingDir(workDir) {
		return nil
	}
	opts := a.opts
	opts.WorkDir = workDir
	cfg, policy, err := loadScope(opts)
	if err != nil {
		return err
	}
	a.cfg, a.policy = cfg, policy
	return nil
}

func isExistingDir(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
