package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

const CurrentSchemaVersion = 2

// ErrConflict is returned by Save when the remote ETag no longer matches expectedETag.
var ErrConflict = errors.New("state concurrent modification conflict")

// Store abstracts persistent state storage (S3-compatible object storage or local file).
type Store interface {
	Load(ctx context.Context) (*State, string, error)
	Save(ctx context.Context, state *State, expectedETag string) (string, error)
}

// State holds the persisted catalog and in-flight batch jobs.
type State struct {
	SchemaVersion int                   `json:"schema_version"`
	LastStarredAt time.Time             `json:"last_starred_at,omitzero"`
	ActiveJobs    []ActiveJob           `json:"active_jobs,omitempty"`
	Repos         map[string]RepoRecord `json:"repos"`
}

// UnmarshalJSON transparently migrates legacy v1 state containing singular active_job
// (and ignores retired quota fields).
func (s *State) UnmarshalJSON(data []byte) error {
	type stateAlias State
	var raw struct {
		stateAlias
		LegacyActiveJob *ActiveJob `json:"active_job,omitempty"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*s = State(raw.stateAlias)
	if len(s.ActiveJobs) == 0 && raw.LegacyActiveJob != nil {
		s.ActiveJobs = []ActiveJob{*raw.LegacyActiveJob}
	}
	if s.SchemaVersion < CurrentSchemaVersion {
		s.SchemaVersion = CurrentSchemaVersion
	}
	return nil
}

// EnqueuedTokens returns the total estimated input tokens across all active batch jobs.
func (s *State) EnqueuedTokens() int {
	if s == nil {
		return 0
	}
	total := 0
	for _, job := range s.ActiveJobs {
		total += job.EstimatedTokens
	}
	return total
}

// PendingRepoNames returns the set of repository full names currently in flight.
func (s *State) PendingRepoNames() map[string]struct{} {
	out := make(map[string]struct{})
	if s == nil {
		return out
	}
	for _, job := range s.ActiveJobs {
		for _, it := range job.Items {
			out[it.FullName] = struct{}{}
		}
	}
	return out
}

// ActiveJob records an in-flight batch submission so overlapping /submit calls stay idempotent.
type ActiveJob struct {
	JobID           string        `json:"job_id"`
	Provider        string        `json:"provider"`
	Model           string        `json:"model"`
	SubmittedAt     time.Time     `json:"submitted_at"`
	EstimatedTokens int           `json:"estimated_tokens,omitempty"`
	Items           []PendingRepo `json:"items"`
}

// PendingRepo stores repository metadata needed when /collect applies classifications.
type PendingRepo struct {
	NodeID    string    `json:"node_id"`
	FullName  string    `json:"full_name"`
	StarredAt time.Time `json:"starred_at"`
	Language  string    `json:"language,omitempty"`
	License   string    `json:"license,omitempty"`
	PushedAt  time.Time `json:"pushed_at,omitzero"`
	Archived  bool      `json:"archived"`
}

// RepoRecord stores the final classification metadata for a starred repository.
type RepoRecord struct {
	NodeID       string    `json:"node_id"`
	FullName     string    `json:"full_name"`
	StarredAt    time.Time `json:"starred_at"`
	Language     string    `json:"language,omitempty"`
	License      string    `json:"license,omitempty"`
	PushedAt     time.Time `json:"pushed_at,omitzero"`
	Archived     bool      `json:"archived"`
	Stale        bool      `json:"stale"`
	StaleReason  string    `json:"stale_reason,omitempty"`
	Summary      string    `json:"summary"`
	Tags         []string  `json:"tags,omitempty"`
	Lists        []string  `json:"lists"`
	ClassifiedAt time.Time `json:"classified_at"`
}

// NewState initializes an empty State with SchemaVersion set.
func NewState() *State {
	return &State{
		SchemaVersion: CurrentSchemaVersion,
		Repos:         make(map[string]RepoRecord),
	}
}

func normalizeState(s *State) *State {
	if s == nil {
		return NewState()
	}
	if s.SchemaVersion < CurrentSchemaVersion {
		s.SchemaVersion = CurrentSchemaVersion
	}
	if s.Repos == nil {
		s.Repos = make(map[string]RepoRecord)
	}
	return s
}
