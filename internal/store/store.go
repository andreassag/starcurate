package store

import (
	"context"
	"errors"
	"time"
)

const CurrentSchemaVersion = 1

// ErrConflict is returned by Save when the remote ETag no longer matches expectedETag.
var ErrConflict = errors.New("state concurrent modification conflict")

// Store abstracts persistent state storage (S3-compatible object storage or local file).
type Store interface {
	Load(ctx context.Context) (*State, string, error)
	Save(ctx context.Context, state *State, expectedETag string) (string, error)
}

// State holds the persisted catalog, batch idempotency lock, and daily quota tracking.
type State struct {
	SchemaVersion int                   `json:"schema_version"`
	LastStarredAt time.Time             `json:"last_starred_at,omitzero"`
	ActiveJob     *ActiveJob            `json:"active_job,omitempty"`
	Quota         QuotaState            `json:"quota"`
	Repos         map[string]RepoRecord `json:"repos"`
}

// ActiveJob records an in-flight batch submission so overlapping /submit calls stay idempotent.
type ActiveJob struct {
	JobID       string        `json:"job_id"`
	Provider    string        `json:"provider"`
	Model       string        `json:"model"`
	SubmittedAt time.Time     `json:"submitted_at"`
	Items       []PendingRepo `json:"items"`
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

// QuotaState tracks daily request usage against LLM_RPD in UTC.
type QuotaState struct {
	Day          string `json:"day"`
	RequestsUsed int    `json:"requests_used"`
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
	if s.SchemaVersion == 0 {
		s.SchemaVersion = CurrentSchemaVersion
	}
	if s.Repos == nil {
		s.Repos = make(map[string]RepoRecord)
	}
	return s
}
