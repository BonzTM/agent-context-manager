// Package config resolves and validates all acm process configuration in one
// place. acm is a local CLI, not a long-running service: the central decision
// it must make at startup is *which* per-project SQLite database to operate on,
// because the host agents (Claude Code, Codex, OpenCode) launch acm with
// inconsistent working directories. Resolution precedence and the rationale
// live in golang/foundations/configuration.md; the DB-path precedence chain is
// documented on resolveScope.
//
// There are no package-level globals and no init(): everything is built by Load
// and threaded explicitly.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
)

const (
	// DirName is the per-project acm state directory.
	DirName = ".acm"
	// DBFileName is the SQLite database inside DirName.
	DBFileName = "acm.db"
	// EnvDBPath overrides the resolved database path outright.
	EnvDBPath = "ACM_DB"
	// EnvLogLevel sets the minimum log level when --log-level is not given.
	EnvLogLevel = "ACM_LOG_LEVEL"
	// EnvLogJSON enables JSON logs when --log-json is not given.
	EnvLogJSON = "ACM_LOG_JSON"
	// EnvClaudeProjectDir is set by Claude Code in a spawned tool's environment
	// and points at the directory the session started in, which is the worktree
	// path in a linked worktree. It is only a start directory for resolution.
	EnvClaudeProjectDir = "CLAUDE_PROJECT_DIR"
)

// ErrLogLevel reports a log level that does not exist.
var ErrLogLevel = errors.New("invalid log level")

// Options are the raw inputs gathered from CLI flags before resolution. The
// zero value is valid and selects fully defaulted behavior.
type Options struct {
	// DBPath is the value of --db ("" means resolve via the precedence chain).
	DBPath string
	// WorkDir is the directory a host reported for the session. It selects the
	// project ahead of CLAUDE_PROJECT_DIR and the process working directory.
	WorkDir string
	// LogLevel is the value of --log-level ("" means env ACM_LOG_LEVEL or "info").
	LogLevel string
	// LogJSON forces JSON logs; env ACM_LOG_JSON can also enable it.
	LogJSON bool
}

// Config is the resolved, validated configuration threaded through the process.
type Config struct {
	// DBPath is the absolute path to the SQLite database acm operates on.
	DBPath string
	// ProjectRoot is the directory that owns the .acm state dir (informational;
	// used to scope captured sessions and resolve relative paths).
	ProjectRoot string
	// PolicyDirs are the directories whose privacy policies all apply.
	PolicyDirs []string
	// LogLevel is the minimum slog level.
	LogLevel slog.Level
	// LogJSON selects JSON output (machine collection) over text (local dev).
	LogJSON bool
}

// Load resolves Options into a validated Config. It performs no I/O beyond
// reading the environment, the working directory, and git metadata, and never creates files;
// opening or migrating the database is the caller's separate, explicit step.
func Load(opts Options) (Config, error) {
	cfg, err := resolveScope(opts)
	if err != nil {
		return Config{}, err
	}

	levelStr := opts.LogLevel
	if levelStr == "" {
		levelStr = envOr(EnvLogLevel, "info")
	}
	level, err := parseLevel(levelStr)
	if err != nil {
		return Config{}, err
	}

	cfg.LogLevel = level
	cfg.LogJSON = opts.LogJSON || envBool(os.Getenv(EnvLogJSON))
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// Validate enforces the invariants that must hold before acm touches the store.
func (c Config) Validate() error {
	if c.DBPath == "" {
		return errors.New("config: resolved database path is empty")
	}
	if !filepath.IsAbs(c.DBPath) {
		return fmt.Errorf("config: database path must be absolute, got %q", c.DBPath)
	}
	return nil
}

// resolveScope selects the database and its project. Precedence, highest first:
//
//  1. the --db flag (Options.DBPath),
//  2. the ACM_DB environment variable,
//  3. the project of the start directory: Options.WorkDir (a hook payload's
//     workspace or cwd), else CLAUDE_PROJECT_DIR, else the process cwd.
//
// ResolveProject maps the start directory to a project, so every session of a
// project uses one database wherever the host happens to run acm.
func resolveScope(opts Options) (Config, error) {
	explicit := opts.DBPath
	if explicit == "" {
		explicit = os.Getenv(EnvDBPath)
	}
	if explicit != "" {
		dbPath, err := filepath.Abs(explicit)
		if err != nil {
			return Config{}, fmt.Errorf("config: resolve db path: %w", err)
		}
		root := deriveProjectRoot(dbPath)
		return Config{DBPath: dbPath, ProjectRoot: root, PolicyDirs: []string{root}}, nil
	}
	start, err := canonicalStartDir(envDefault(opts.WorkDir, EnvClaudeProjectDir))
	if err != nil {
		return Config{}, err
	}
	project, err := ResolveProject(start)
	if err != nil {
		return Config{}, err
	}
	return Config{DBPath: project.DBPath(), ProjectRoot: project.Root, PolicyDirs: policyDirs(start, project.Root)}, nil
}

func envDefault(value, key string) string {
	if value != "" {
		return value
	}
	return os.Getenv(key)
}

// deriveProjectRoot returns the directory that owns the .acm dir for dbPath.
// For the canonical .../<root>/.acm/acm.db layout that is <root>; for an
// arbitrary explicit --db path it is simply the file's directory.
func deriveProjectRoot(dbPath string) string {
	parent := filepath.Dir(dbPath)
	if filepath.Base(parent) == DirName {
		return filepath.Dir(parent)
	}
	return parent
}

func parseLevel(s string) (slog.Level, error) {
	var level slog.Level
	// slog.Level implements encoding.TextUnmarshaler and accepts
	// debug/info/warn/error (case-insensitive).
	if err := level.UnmarshalText([]byte(s)); err != nil {
		return 0, fmt.Errorf("config: %w %q: %w", ErrLogLevel, s, err)
	}
	return level, nil
}

func envOr(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return fallback
}

// envBool parses a boolean-ish environment value; anything unparseable or empty
// is treated as false (the conservative default for an opt-in like JSON logs).
func envBool(v string) bool {
	if v == "" {
		return false
	}
	b, err := strconv.ParseBool(v)
	return err == nil && b
}
