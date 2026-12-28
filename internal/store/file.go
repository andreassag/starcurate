package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// FileStore persists State to a local JSON file using atomic temp-file renames.
type FileStore struct {
	path string
}

// NewFileStore constructs a FileStore at the given path.
func NewFileStore(path string) *FileStore {
	return &FileStore{path: path}
}

// Load reads and parses the JSON state file, returning a fresh State if it does not exist.
func (f *FileStore) Load(_ context.Context) (*State, string, error) {
	data, err := os.ReadFile(f.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return NewState(), "", nil
		}
		return nil, "", fmt.Errorf("read state file: %w", err)
	}
	var st State
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, "", fmt.Errorf("decode state file: %w", err)
	}
	return normalizeState(&st), sha256Hex(data), nil
}

// Save atomically writes State to disk after checking expectedETag if provided.
func (f *FileStore) Save(_ context.Context, state *State, expectedETag string) (string, error) {
	if expectedETag != "" {
		existing, err := os.ReadFile(f.path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("stat state file: %w", err)
		}
		if err == nil && sha256Hex(existing) != expectedETag {
			return "", ErrConflict
		}
	}

	state = normalizeState(state)
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return "", fmt.Errorf("encode state: %w", err)
	}
	data = append(data, '\n')

	dir := filepath.Dir(f.path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", fmt.Errorf("create state dir: %w", err)
	}

	tmp, err := os.CreateTemp(dir, ".starcurate-state-*.tmp")
	if err != nil {
		return "", fmt.Errorf("create temp state file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("write temp state file: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("chmod temp state file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("close temp state file: %w", err)
	}
	if err := os.Rename(tmpName, f.path); err != nil {
		return "", fmt.Errorf("rename state file: %w", err)
	}
	cleanup = false
	return sha256Hex(data), nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
