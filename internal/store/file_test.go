package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFileStoreRoundTripAndConflict(t *testing.T) {
	ctx := context.Background()
	stPath := filepath.Join(t.TempDir(), "state.json")
	fs := NewFileStore(stPath)

	st, etag, err := fs.Load(ctx)
	if err != nil {
		t.Fatalf("Load missing file failed: %v", err)
	}
	if etag != "" || st.SchemaVersion != CurrentSchemaVersion {
		t.Fatalf("unexpected initial state: etag=%q version=%d", etag, st.SchemaVersion)
	}

	st.Repos["owner/repo"] = RepoRecord{
		NodeID:       "R_123",
		FullName:     "owner/repo",
		Summary:      "Test tool",
		Lists:        []string{"DevTools, Shells & Languages"},
		ClassifiedAt: time.Now().UTC(),
	}
	etag1, err := fs.Save(ctx, st, "")
	if err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	if etag1 == "" {
		t.Fatal("expected non-empty etag")
	}

	loaded, etag2, err := fs.Load(ctx)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if etag2 != etag1 {
		t.Fatalf("etag mismatch: got %q want %q", etag2, etag1)
	}
	if loaded.Repos["owner/repo"].Summary != "Test tool" {
		t.Fatalf("unexpected summary: %q", loaded.Repos["owner/repo"].Summary)
	}

	if _, err := fs.Save(ctx, loaded, "stale-etag"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict, got %v", err)
	}
}

func TestStateLegacyMigrationAndHelpers(t *testing.T) {
	ctx := context.Background()
	stPath := filepath.Join(t.TempDir(), "legacy.json")
	legacyJSON := `{
		"schema_version": 1,
		"active_job": {
			"job_id": "batches/legacy-1",
			"provider": "gemini",
			"model": "gemini-2.5-flash",
			"items": [{"node_id": "R_1", "full_name": "owner/legacy"}]
		},
		"quota": {"day": "2026-12-27", "requests_used": 42},
		"repos": {}
	}`
	if err := os.WriteFile(stPath, []byte(legacyJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	fs := NewFileStore(stPath)
	st, _, err := fs.Load(ctx)
	if err != nil {
		t.Fatalf("Load legacy failed: %v", err)
	}
	if st.SchemaVersion != CurrentSchemaVersion {
		t.Fatalf("expected schema version %d, got %d", CurrentSchemaVersion, st.SchemaVersion)
	}
	if len(st.ActiveJobs) != 1 || st.ActiveJobs[0].JobID != "batches/legacy-1" {
		t.Fatalf("expected migrated active_jobs, got %+v", st.ActiveJobs)
	}
	pending := st.PendingRepoNames()
	if _, ok := pending["owner/legacy"]; !ok || len(pending) != 1 {
		t.Fatalf("unexpected pending repos: %+v", pending)
	}
	var nilState *State
	if nilState.EnqueuedTokens() != 0 || len(nilState.PendingRepoNames()) != 0 {
		t.Fatal("expected nil state helpers to return zero values")
	}
}
