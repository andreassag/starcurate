//go:build mistral && !gemini

package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	DefaultMistralBaseURL  = "https://api.mistral.ai"
	DefaultMistralModel    = "mistral-small-latest"
	mistralMaxInlineReqs   = 10000
	mistralDefaultMaxBytes = 16 * 1024 * 1024
)

// MistralBatch implements BatchProvider using Mistral's native v1 Batch API.
type MistralBatch struct {
	baseURL         string
	apiKey          string
	model           string
	maxPayloadBytes int
	limiter         *RateLimiter
	httpClient      *http.Client
}

// NewBatchProvider constructs the compile-time selected Mistral batch provider.
func NewBatchProvider(cfg ProviderConfig) (BatchProvider, error) {
	if cfg.APIKey == "" {
		return nil, errors.New("mistral API key is required")
	}
	base := strings.TrimRight(cfg.BaseURL, "/")
	if base == "" {
		base = DefaultMistralBaseURL
	}
	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		model = DefaultMistralModel
	}
	maxBytes := cfg.MaxPayloadBytes
	if maxBytes <= 0 {
		maxBytes = mistralDefaultMaxBytes
	}
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 60 * time.Second}
	}
	return &MistralBatch{
		baseURL:         base,
		apiKey:          cfg.APIKey,
		model:           model,
		maxPayloadBytes: maxBytes,
		limiter:         NewRateLimiter(cfg.RPM),
		httpClient:      hc,
	}, nil
}

func (m *MistralBatch) Name() string  { return "mistral" }
func (m *MistralBatch) Model() string { return m.model }

// Submit creates an inline batch job via POST /v1/batch/jobs.
func (m *MistralBatch) Submit(ctx context.Context, items []BatchItem) (string, error) {
	if len(items) == 0 {
		return "", errors.New("cannot submit empty mistral batch")
	}
	if len(items) >= mistralMaxInlineReqs {
		return "", fmt.Errorf("mistral inline batch supports fewer than %d requests (got %d)", mistralMaxInlineReqs, len(items))
	}
	if err := m.limiter.Wait(ctx); err != nil {
		return "", err
	}

	type message struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	type responseFormat struct {
		Type string `json:"type"`
	}
	type reqBody struct {
		Temperature    float32        `json:"temperature"`
		ResponseFormat responseFormat `json:"response_format"`
		Messages       []message      `json:"messages"`
	}
	type inlineReq struct {
		CustomID string  `json:"custom_id"`
		Body     reqBody `json:"body"`
	}

	reqs := make([]inlineReq, 0, len(items))
	for _, it := range items {
		reqs = append(reqs, inlineReq{
			CustomID: it.ID,
			Body: reqBody{
				Temperature:    0.1,
				ResponseFormat: responseFormat{Type: "json_object"},
				Messages: []message{
					{Role: "system", Content: it.SystemPrompt},
					{Role: "user", Content: it.UserPrompt},
				},
			},
		})
	}

	payload, err := json.Marshal(map[string]any{
		"endpoint": "/v1/chat/completions",
		"model":    m.model,
		"requests": reqs,
	})
	if err != nil {
		return "", fmt.Errorf("marshal mistral batch: %w", err)
	}
	if len(payload) > m.maxPayloadBytes {
		return "", fmt.Errorf("mistral inline batch payload %d bytes exceeds limit %d", len(payload), m.maxPayloadBytes)
	}

	endpoint := m.baseURL + "/v1/batch/jobs"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+m.apiKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := m.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("mistral submit failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("mistral submit status %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}

	var job struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(respBody, &job); err != nil {
		return "", fmt.Errorf("decode mistral submit response: %w", err)
	}
	if job.ID == "" {
		return "", errors.New("mistral submit returned empty job id")
	}
	return job.ID, nil
}

type mistralJob struct {
	ID         string          `json:"id"`
	Status     string          `json:"status"`
	OutputFile json.RawMessage `json:"output_file"`
}

func (m *MistralBatch) getJob(ctx context.Context, jobID string, inline bool) (mistralJob, error) {
	if err := m.limiter.Wait(ctx); err != nil {
		return mistralJob{}, err
	}
	endpoint := fmt.Sprintf("%s/v1/batch/jobs/%s", m.baseURL, jobID)
	if inline {
		endpoint += "?inline=true"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return mistralJob{}, err
	}
	req.Header.Set("Authorization", "Bearer "+m.apiKey)

	resp, err := m.httpClient.Do(req)
	if err != nil {
		return mistralJob{}, fmt.Errorf("mistral get job failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 32*1024*1024))
	if err != nil {
		return mistralJob{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return mistralJob{}, fmt.Errorf("mistral get job status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var job mistralJob
	if err := json.Unmarshal(body, &job); err != nil {
		return mistralJob{}, fmt.Errorf("decode mistral job: %w", err)
	}
	return job, nil
}

// Status polls GET /v1/batch/jobs/{jobID} and maps Mistral statuses to JobState.
func (m *MistralBatch) Status(ctx context.Context, jobID string) (JobStatus, error) {
	job, err := m.getJob(ctx, jobID, false)
	if err != nil {
		return JobStatus{}, err
	}
	switch job.Status {
	case "SUCCESS", "COMPLETED":
		return JobStatus{State: JobStateSucceeded, Raw: job.Status, Done: true}, nil
	case "FAILED":
		return JobStatus{State: JobStateFailed, Raw: job.Status, Done: true}, nil
	case "TIMEOUT_EXCEEDED":
		return JobStatus{State: JobStateExpired, Raw: job.Status, Done: true}, nil
	case "CANCELLED":
		return JobStatus{State: JobStateCancelled, Raw: job.Status, Done: true}, nil
	case "RUNNING", "CANCELLATION_REQUESTED":
		return JobStatus{State: JobStateRunning, Raw: job.Status, Done: false}, nil
	default:
		return JobStatus{State: JobStatePending, Raw: job.Status, Done: false}, nil
	}
}

type mistralOutputLine struct {
	CustomID string `json:"custom_id"`
	Response *struct {
		StatusCode int `json:"status_code"`
		Body       struct {
			Choices []struct {
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
		} `json:"body"`
	} `json:"response"`
	Error any `json:"error"`
}

// FetchResults retrieves completed results via ?inline=true, streaming JSONL if output_file is a file ID.
func (m *MistralBatch) FetchResults(ctx context.Context, jobID string, _ []string) ([]BatchResult, error) {
	job, err := m.getJob(ctx, jobID, true)
	if err != nil {
		return nil, err
	}
	raw := bytes.TrimSpace(job.OutputFile)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, errors.New("mistral job has no output_file")
	}

	// Case 1: Inline output_file object with data[].
	if raw[0] == '{' {
		var inline struct {
			Data []mistralOutputLine `json:"data"`
		}
		if err := json.Unmarshal(raw, &inline); err != nil {
			return nil, fmt.Errorf("decode mistral inline output_file: %w", err)
		}
		return convertMistralLines(inline.Data), nil
	}

	// Case 2: File ID string — stream JSONL from /v1/files/{id}/content.
	var fileID string
	if err := json.Unmarshal(raw, &fileID); err != nil {
		return nil, fmt.Errorf("decode mistral output_file id: %w", err)
	}
	return m.streamOutputFile(ctx, fileID)
}

func (m *MistralBatch) streamOutputFile(ctx context.Context, fileID string) ([]BatchResult, error) {
	if err := m.limiter.Wait(ctx); err != nil {
		return nil, err
	}
	endpoint := fmt.Sprintf("%s/v1/files/%s/content", m.baseURL, fileID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+m.apiKey)

	resp, err := m.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("mistral download output_file failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("mistral file content status %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}

	var lines []mistralOutputLine
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		b := bytes.TrimSpace(scanner.Bytes())
		if len(b) == 0 {
			continue
		}
		var line mistralOutputLine
		if err := json.Unmarshal(b, &line); err != nil {
			lines = append(lines, mistralOutputLine{Error: err.Error()})
			continue
		}
		lines = append(lines, line)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan mistral output_file: %w", err)
	}
	return convertMistralLines(lines), nil
}

func convertMistralLines(lines []mistralOutputLine) []BatchResult {
	results := make([]BatchResult, 0, len(lines))
	for _, l := range lines {
		if l.Error != nil {
			results = append(results, BatchResult{ID: l.CustomID, Err: fmt.Errorf("mistral item error: %v", l.Error)})
			continue
		}
		if l.Response == nil || l.Response.StatusCode >= 400 || len(l.Response.Body.Choices) == 0 {
			results = append(results, BatchResult{ID: l.CustomID, Err: errors.New("mistral item returned empty or error response")})
			continue
		}
		results = append(results, BatchResult{
			ID:   l.CustomID,
			JSON: l.Response.Body.Choices[0].Message.Content,
		})
	}
	return results
}
