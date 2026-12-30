package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	"github.com/spf13/cobra"

	"github.com/bonztm/agent-context-manager/internal/config"
	"github.com/bonztm/agent-context-manager/internal/privacy"
	"github.com/bonztm/agent-context-manager/internal/store"
)

func newDoctorCmd(a *app) *cobra.Command {
	return &cobra.Command{
		Use:     "doctor",
		GroupID: groupDiagnostics,
		Short:   "Open the database, apply migrations, and report health",
		Long: "Opens the resolved database (creating it if necessary), applies any pending\n" +
			"schema migrations, runs an integrity check (PRAGMA integrity_check plus\n" +
			"full-text index row parity), and reports the database path, project root,\n" +
			"schema version, and the state of the storage upgrade. It warns, without\n" +
			"failing, when linked worktrees hold their own databases or this database\n" +
			"mixes several projects; 'acm rehome' repairs both. It fails when an\n" +
			"installed host integration lacks a hook of this version, and warns about\n" +
			"hooks that Codex does not trust yet and about hooks that failed in the last\n" +
			"7 days. Use it to verify that acm can reach and initialize a project's store.",
		Example: "  acm doctor\n  acm --db /path/to/.acm/acm.db doctor",
		Args:    cobra.NoArgs,
		RunE:    func(cmd *cobra.Command, _ []string) error { return runDoctor(cmd, a) },
	}
}

// doctorReport is everything that acm doctor prints.
type doctorReport struct {
	schemaVersion int64
	health        store.Health
	storage       store.StorageStatus
	integration   integrationReport
	warnings      []string
}

func (r doctorReport) ok() bool {
	return r.health.OK() && len(r.integration.Findings) == 0
}

func runDoctor(cmd *cobra.Command, a *app) error {
	ctx := cmd.Context()
	sq, db, err := a.newStore(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	report, err := a.examine(ctx, sq, db)
	if err != nil {
		return err
	}
	printDoctorReport(cmd.OutOrStdout(), a.cfg, report)
	if !report.ok() {
		return errors.New("doctor: health check failed")
	}
	return nil
}

func (a *app) examine(ctx context.Context, sq *store.SQLite, db *store.DB) (report doctorReport, err error) {
	if report.schemaVersion, err = db.SchemaVersion(ctx); err != nil {
		return report, err
	}
	if report.health, err = store.CheckHealth(ctx, db); err != nil {
		return report, err
	}
	if report.storage, err = sq.StorageStatus(ctx); err != nil {
		return report, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return report, fmt.Errorf("doctor: resolve home: %w", err)
	}
	if report.integration, err = checkIntegrations(ctx, sq, a.cfg.DBPath, a.cfg.ProjectRoot, home); err != nil {
		return report, err
	}
	report.warnings = slices.Concat(report.integration.Warnings, a.scopeWarnings(ctx, db))
	if failed := a.hookFailureWarning(); failed != "" {
		report.warnings = append(report.warnings, failed)
	}
	placeholders, err := sq.CountMessagesWithContent(ctx, privacy.FailedText)
	if err != nil {
		return report, err
	}
	if placeholders > 0 {
		report.warnings = append(report.warnings, fmt.Sprintf("%d message(s) have no text, because redaction failed during capture. Report this as a bug.", placeholders))
	}
	return report, nil
}

func printDoctorReport(out io.Writer, cfg config.Config, report doctorReport) {
	health := report.health
	fmt.Fprintf(out, "database:       %s\n", cfg.DBPath)
	fmt.Fprintf(out, "project root:   %s\n", cfg.ProjectRoot)
	fmt.Fprintf(out, "schema version: %d\n", report.schemaVersion)
	fmt.Fprintf(out, "integrity:      %s\n", health.Integrity)
	fmt.Fprintf(out, "fts parity:     messages %d/%d, summaries %d/%d\n",
		health.MessageFTSRows, health.MessageRows, health.SummaryFTSRows, health.SummaryRows)
	printStorageStatus(out, report.storage)
	printIntegrationReport(out, report.integration)
	for _, warning := range report.warnings {
		fmt.Fprintln(out, "warning:        "+warning)
	}
	if report.ok() {
		fmt.Fprintln(out, "status:         ok")
		return
	}
	fmt.Fprintln(out, "status:         PROBLEMS FOUND (see above)")
}

func printIntegrationReport(out io.Writer, report integrationReport) {
	if !report.CodexDetected {
		fmt.Fprintln(out, "codex:          not detected")
	} else {
		fmt.Fprintf(out, "codex acm:      executable=%s latest_capture=%s\n", valueOr(report.Executable, "unresolved"), formatCaptureTime(report.LatestCapture))
		for _, gap := range report.RoleGaps {
			fmt.Fprintln(out, "role gap:       "+gap)
		}
	}
	if report.AntigravityDetected {
		fmt.Fprintf(out, "antigravity:    executable=%s latest_capture=%s\n", valueOr(report.AntigravityExec, "unresolved"), formatCaptureTime(report.AntigravityLatest))
		for _, gap := range report.AntigravityRoleGaps {
			fmt.Fprintln(out, "role gap:       "+gap)
		}
	}
	for _, finding := range report.Findings {
		fmt.Fprintln(out, "finding:        "+finding)
	}
}

func formatCaptureTime(value time.Time) string {
	if value.IsZero() {
		return "none"
	}
	return value.UTC().Format(time.RFC3339)
}

func valueOr(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}
