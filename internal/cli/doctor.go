package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	"github.com/spf13/cobra"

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
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			sq, db, err := a.newStore(ctx)
			if err != nil {
				return err
			}
			defer func() { _ = db.Close() }()

			version, err := db.SchemaVersion(ctx)
			if err != nil {
				return err
			}
			health, err := store.CheckHealth(ctx, db)
			if err != nil {
				return err
			}
			storage, err := sq.StorageStatus(ctx)
			if err != nil {
				return err
			}
			home, err := os.UserHomeDir()
			if err != nil {
				return fmt.Errorf("doctor: resolve home: %w", err)
			}
			integration, err := checkIntegrations(ctx, sq, a.cfg.DBPath, a.cfg.ProjectRoot, home)
			if err != nil {
				return err
			}

			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "database:       %s\n", a.cfg.DBPath)
			fmt.Fprintf(out, "project root:   %s\n", a.cfg.ProjectRoot)
			fmt.Fprintf(out, "schema version: %d\n", version)
			fmt.Fprintf(out, "integrity:      %s\n", health.Integrity)
			fmt.Fprintf(out, "fts parity:     messages %d/%d, summaries %d/%d\n",
				health.MessageFTSRows, health.MessageRows, health.SummaryFTSRows, health.SummaryRows)
			printStorageStatus(out, storage)
			printIntegrationReport(out, integration)
			warnings := slices.Concat(integration.Warnings, a.scopeWarnings(ctx, db))
			if failed := a.hookFailureWarning(); failed != "" {
				warnings = append(warnings, failed)
			}
			for _, warning := range warnings {
				fmt.Fprintln(out, "warning:        "+warning)
			}
			if health.OK() && len(integration.Findings) == 0 {
				fmt.Fprintln(out, "status:         ok")
				return nil
			}
			fmt.Fprintln(out, "status:         PROBLEMS FOUND (see above)")
			return errors.New("doctor: health check failed")
		},
	}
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
