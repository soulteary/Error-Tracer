package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSQLiteOperationsReportClosedDatabase(t *testing.T) {
	db := openTestSQLite(t, ":memory:")
	ctx := t.Context()
	event := testEvent(time.Now().UTC())
	fingerprint := event.Fingerprint()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		want string
		run  func() error
	}{
		{"readiness", "probe sqlite database", func() error { return db.Ready(ctx) }},
		{"integrity", "run SQLite integrity check", func() error { return db.IntegrityCheck(ctx) }},
		{"record", "acquire record batch connection", func() error { _, err := db.Record(ctx, "p", event); return err }},
		{"list", "begin list transaction", func() error { _, err := db.ListIssues(ctx, "p", ListOptions{}); return err }},
		{"events", "begin event list transaction", func() error {
			_, err := db.ListIssueEvents(ctx, "p", fingerprint, EventListOptions{})
			return err
		}},
		{"status", "begin status transaction", func() error { _, err := db.SetIssueStatus(ctx, "p", fingerprint, IssueStatusResolved); return err }},
		{"prune", "prune issues", func() error { _, err := db.PruneIssues(ctx, "p", event.ReceivedAt); return err }},
		{"limit", "enforce issue limit", func() error { _, err := db.EnforceIssueLimit(ctx, "p", 1); return err }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.run(); err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "database is closed") {
				t.Fatalf("error = %v, want %q wrapping a closed database error", err, tc.want)
			}
		})
	}
}

func TestSQLiteCanceledMaintenanceLeavesDataAndNoBackup(t *testing.T) {
	db := openTestSQLite(t, filepath.Join(t.TempDir(), "issues.db"))
	t.Cleanup(func() { _ = db.Close() })
	ctx := t.Context()
	captured := testEvent(time.Now().UTC())
	if _, err := db.Record(ctx, "p", captured); err != nil {
		t.Fatal(err)
	}
	fingerprint := captured.Fingerprint()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	dir := t.TempDir()
	dst := filepath.Join(dir, "backup.db")

	if _, err := db.GetIssue(cancelled, "p", fingerprint); !errors.Is(err, context.Canceled) {
		t.Errorf("get = %v, want context.Canceled", err)
	}
	if _, err := db.ListIssueEvents(cancelled, "p", fingerprint, EventListOptions{}); !errors.Is(err, context.Canceled) {
		t.Errorf("list events = %v, want context.Canceled", err)
	}
	if _, err := db.SetIssueStatus(cancelled, "p", fingerprint, IssueStatusResolved); !errors.Is(err, context.Canceled) {
		t.Errorf("status = %v, want context.Canceled", err)
	}
	if _, err := db.PruneIssues(cancelled, "p", captured.ReceivedAt.Add(time.Hour)); !errors.Is(err, context.Canceled) {
		t.Errorf("prune = %v, want context.Canceled", err)
	}
	if _, err := db.EnforceIssueLimit(cancelled, "p", 1); !errors.Is(err, context.Canceled) {
		t.Errorf("limit = %v, want context.Canceled", err)
	}
	if err := db.Backup(cancelled, dst); !errors.Is(err, context.Canceled) {
		t.Errorf("backup = %v, want context.Canceled", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Errorf("backup directory = %v, error = %v, want empty", entries, err)
	}
	issue, err := db.GetIssue(ctx, "p", fingerprint)
	if err != nil || issue.Status != IssueStatusOpen || issue.Occurrences != 1 {
		t.Fatalf("issue after cancellation = %+v, error = %v", issue, err)
	}
}

func TestSQLiteMalformedStoredEventDoesNotYieldPartialData(t *testing.T) {
	db := openTestSQLite(t, ":memory:")
	t.Cleanup(func() { _ = db.Close() })
	ctx := t.Context()
	captured := testEvent(time.Now().UTC())
	issue, err := db.Record(ctx, "p", captured)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.ExecContext(ctx, "UPDATE events SET payload = ? WHERE project_id = ?", "{", "p"); err != nil {
		t.Fatal(err)
	}
	if page, err := db.ListIssueEvents(ctx, "p", issue.Fingerprint, EventListOptions{}); err == nil || !strings.Contains(err.Error(), "decode issue event") || len(page.Events) != 0 {
		t.Fatalf("corrupt event page: %+v, error = %v", page, err)
	}
	if _, err := db.db.ExecContext(ctx, "UPDATE issues SET last_event = ? WHERE project_id = ?", "{", "p"); err != nil {
		t.Fatal(err)
	}
	if page, err := db.ListIssues(ctx, "p", ListOptions{}); err == nil || !strings.Contains(err.Error(), "decode last event") || len(page.Issues) != 0 {
		t.Fatalf("corrupt issue page: %+v, error = %v", page, err)
	}
	if _, err := db.SetIssueStatus(ctx, "p", issue.Fingerprint, IssueStatusResolved); err == nil || !strings.Contains(err.Error(), "decode last event") {
		t.Fatalf("status update held an invalid event: %v", err)
	}
	var status IssueStatus
	if err := db.db.QueryRowContext(ctx, "SELECT status FROM issues WHERE project_id = ?", "p").Scan(&status); err != nil || status != IssueStatusOpen {
		t.Fatalf("status after failed update = %s, error = %v", status, err)
	}
}

func TestSQLiteBackupMissingParentDoesNotCreateFile(t *testing.T) {
	db := openTestSQLite(t, ":memory:")
	t.Cleanup(func() { _ = db.Close() })
	dir := t.TempDir()
	path := filepath.Join(dir, "missing", "backup.db")
	if err := db.Backup(t.Context(), path); !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "create temporary backup") {
		t.Fatalf("backup = %v, want missing destination parent", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("backup directory = %v, error = %v, want empty", entries, err)
	}
	if err := db.Ready(t.Context()); err != nil {
		t.Fatalf("failed backup damaged source: %v", err)
	}
}

func TestSQLiteQueriesRejectInvalidScoping(t *testing.T) {
	db := openTestSQLite(t, ":memory:")
	t.Cleanup(func() { _ = db.Close() })
	ctx := t.Context()
	if _, err := db.GetIssue(ctx, " ", "missing"); !errors.Is(err, ErrProjectRequired) {
		t.Errorf("get issue: %v", err)
	}
	if _, err := db.ListIssues(ctx, "", ListOptions{}); !errors.Is(err, ErrProjectRequired) {
		t.Errorf("list issues: %v", err)
	}
	if _, err := db.ListIssueEvents(ctx, "", "missing", EventListOptions{}); !errors.Is(err, ErrProjectRequired) {
		t.Errorf("list events: %v", err)
	}
	if _, err := db.SetIssueStatus(ctx, "", "missing", IssueStatusResolved); !errors.Is(err, ErrProjectRequired) {
		t.Errorf("update issue: %v", err)
	}
	if _, err := db.ListIssues(ctx, "p", ListOptions{Status: "unrecognized"}); !errors.Is(err, ErrInvalidStatus) {
		t.Errorf("list status filter: %v", err)
	}
	if _, err := db.SetIssueStatus(ctx, "p", "missing", "unrecognized"); !errors.Is(err, ErrInvalidStatus) {
		t.Errorf("update invalid status: %v", err)
	}
}

func TestSQLiteReadOnlyRejectsEmptyAndMissingPaths(t *testing.T) {
	ctx := t.Context()
	if db, err := OpenSQLiteReadOnly(ctx, " "); db != nil || !errors.Is(err, ErrDatabasePathRequired) {
		t.Fatalf("open empty path = %v, %v", db, err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "missing.db")
	if db, err := OpenSQLiteReadOnly(ctx, path); db != nil || err == nil || !strings.Contains(err.Error(), "ping read-only sqlite database") {
		if db != nil {
			_ = db.Close()
		}
		t.Fatalf("open missing database = %v, %v", db, err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read-only open created an entry: %v", err)
	}
}
