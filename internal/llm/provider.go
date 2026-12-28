package llm

import (
	"context"
	"net/http"
)

// BatchItem represents a single repository classification prompt inside a batch job.
type BatchItem struct {
	ID           string
	SystemPrompt string
	UserPrompt   string
	Schema       map[string]any
}

// BatchResult holds the raw JSON text or error for one item in a completed batch job.
type BatchResult struct {
	ID   string
	JSON string
	Err  error
}

// JobState is the normalized lifecycle state across LLM batch providers.
type JobState string

const (
	JobStatePending   JobState = "pending"
	JobStateRunning   JobState = "running"
	JobStateSucceeded JobState = "succeeded"
	JobStateFailed    JobState = "failed"
	JobStateCancelled JobState = "cancelled"
	JobStateExpired   JobState = "expired"
)

// JobStatus represents a polled batch job status.
type JobStatus struct {
	State   JobState
	Raw     string
	Done    bool
	Message string
}

// ProviderConfig holds runtime parameters passed to the compile-time BatchProvider.
type ProviderConfig struct {
	BaseURL         string
	APIKey          string
	Model           string
	MaxPayloadBytes int
	RPM             int
	HTTPClient      *http.Client
}

// BatchProvider abstracts asynchronous inline batch submission and collection.
type BatchProvider interface {
	Name() string
	Model() string
	Submit(ctx context.Context, items []BatchItem) (string, error)
	Status(ctx context.Context, jobID string) (JobStatus, error)
	FetchResults(ctx context.Context, jobID string, expectedIDs []string) ([]BatchResult, error)
}
