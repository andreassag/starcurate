package store

import (
	"context"
	"errors"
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
