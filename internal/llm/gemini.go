//go:build gemini && !mistral

package llm

import (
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
	DefaultGeminiBaseURL = "https://generativelanguage.googleapis.com"
	DefaultGeminiModel   = "gemini-2.5-flash"
	geminiMaxInlineBytes = 20 * 1024 * 1024 // 20 MB Gemini inline batch limit
)

// GeminiBatch implements BatchProvider using Gemini's native v1beta inline Batch API.
type GeminiBatch struct {
	baseURL         string
	apiKey          string
	model           string
	maxPayloadBytes int
	limiter         *RateLimiter
	httpClient      *http.Client
}

// NewBatchProvider constructs the compile-time selected Gemini batch provider.
func NewBatchProvider(cfg ProviderConfig) (BatchProvider, error) {
	if cfg.APIKey == "" {
		return nil, errors.New("gemini API key is required")
	}
	base := strings.TrimRight(cfg.BaseURL, "/")
	if base == "" {
		base = DefaultGeminiBaseURL
	}
	model := strings.TrimPrefix(strings.TrimSpace(cfg.Model), "models/")
	if model == "" {
		model = DefaultGeminiModel
	}
	maxBytes := cfg.MaxPayloadBytes
	if maxBytes <= 0 || maxBytes > geminiMaxInlineBytes {
		maxBytes = geminiMaxInlineBytes
	}
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 60 * time.Second}
	}
	return &GeminiBatch{
		baseURL:         base,
		apiKey:          cfg.APIKey,
		model:           model,
		maxPayloadBytes: maxBytes,
		limiter:         NewRateLimiter(cfg.RPM),
		httpClient:      hc,
	}, nil
}

func (g *GeminiBatch) Name() string  { return "gemini" }
func (g *GeminiBatch) Model() string { return g.model }

// Submit enqueues an inline batchGenerateContent job and returns its operation name (batches/...).
func (g *GeminiBatch) Submit(ctx context.Context, items []BatchItem) (string, error) {
	if len(items) == 0 {
		return "", errors.New("cannot submit empty gemini batch")
	}
	if err := g.limiter.Wait(ctx); err != nil {
		return "", err
	}

	type part struct {
		Text string `json:"text"`
	}
	type content struct {
		Role  string `json:"role,omitempty"`
		Parts []part `json:"parts"`
	}
	type genConfig struct {
		Temperature      float32        `json:"temperature"`
		ResponseMimeType string         `json:"responseMimeType"`
		ResponseSchema   map[string]any `json:"responseSchema,omitempty"`
	}
	type genReq struct {
		SystemInstruction *content  `json:"systemInstruction,omitempty"`
		Contents          []content `json:"contents"`
		GenerationConfig  genConfig `json:"generationConfig"`
	}
	type inlinedReq struct {
		Metadata map[string]string `json:"metadata"`
		Request  genReq            `json:"request"`
	}

	reqs := make([]inlinedReq, 0, len(items))
	for _, it := range items {
		reqs = append(reqs, inlinedReq{
			Metadata: map[string]string{"key": it.ID},
			Request: genReq{
				SystemInstruction: &content{Parts: []part{{Text: it.SystemPrompt}}},
				Contents:          []content{{Role: "user", Parts: []part{{Text: it.UserPrompt}}}},
				GenerationConfig: genConfig{
					Temperature:      0.1,
					ResponseMimeType: "application/json",
					ResponseSchema:   it.Schema,
				},
			},
		})
	}

	body := map[string]any{
		"batch": map[string]any{
			"displayName": "starcurate-" + time.Now().UTC().Format("20060102T150405Z"),
			"inputConfig": map[string]any{
				"requests": map[string]any{
					"requests": reqs,
				},
			},
		},
	}

	payload, err := json.Marshal(body)
	if err != nil {
		return "", fmt.Errorf("marshal gemini batch: %w", err)
	}
	if len(payload) > g.maxPayloadBytes {
		return "", fmt.Errorf("gemini inline batch payload %d bytes exceeds limit %d", len(payload), g.maxPayloadBytes)
	}

	endpoint := fmt.Sprintf("%s/v1beta/models/%s:batchGenerateContent", g.baseURL, g.model)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("x-goog-api-key", g.apiKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := g.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("gemini submit failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("gemini submit status %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}

	var op struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(respBody, &op); err != nil {
		return "", fmt.Errorf("decode gemini submit response: %w", err)
	}
	if op.Name == "" {
		return "", errors.New("gemini submit returned empty job name")
	}
	return op.Name, nil
}

type geminiOperation struct {
	Name  string `json:"name"`
	Done  bool   `json:"done"`
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	Metadata struct {
		State  string             `json:"state"`
		Output geminiBatchOutputs `json:"output"`
	} `json:"metadata"`
	Response geminiBatchOutputs `json:"response"`
}

type geminiBatchOutputs struct {
	InlinedResponses struct {
		InlinedResponses []geminiInlinedResp `json:"inlinedResponses"`
	} `json:"inlinedResponses"`
}

type geminiInlinedResp struct {
	Metadata map[string]string `json:"metadata"`
	Error    *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	Response *struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	} `json:"response"`
}

func (g *GeminiBatch) getOperation(ctx context.Context, jobID string) (geminiOperation, error) {
	if err := g.limiter.Wait(ctx); err != nil {
		return geminiOperation{}, err
	}
	jobPath := strings.TrimPrefix(jobID, "/")
	if !strings.HasPrefix(jobPath, "batches/") {
		jobPath = "batches/" + jobPath
	}
	endpoint := fmt.Sprintf("%s/v1beta/%s", g.baseURL, jobPath)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return geminiOperation{}, err
	}
	req.Header.Set("x-goog-api-key", g.apiKey)

	resp, err := g.httpClient.Do(req)
	if err != nil {
		return geminiOperation{}, fmt.Errorf("gemini get job failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 32*1024*1024))
	if err != nil {
		return geminiOperation{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return geminiOperation{}, fmt.Errorf("gemini get job status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var op geminiOperation
	if err := json.Unmarshal(body, &op); err != nil {
		return geminiOperation{}, fmt.Errorf("decode gemini operation: %w", err)
	}
	return op, nil
}

// Status polls the Gemini batch operation and maps its state.
func (g *GeminiBatch) Status(ctx context.Context, jobID string) (JobStatus, error) {
	op, err := g.getOperation(ctx, jobID)
	if err != nil {
		return JobStatus{}, err
	}
	raw := op.Metadata.State
	if op.Error != nil {
		return JobStatus{State: JobStateFailed, Raw: raw, Done: true, Message: op.Error.Message}, nil
	}
	switch raw {
	case "BATCH_STATE_SUCCEEDED", "JOB_STATE_SUCCEEDED":
		return JobStatus{State: JobStateSucceeded, Raw: raw, Done: true}, nil
	case "BATCH_STATE_FAILED", "JOB_STATE_FAILED":
		return JobStatus{State: JobStateFailed, Raw: raw, Done: true}, nil
	case "BATCH_STATE_CANCELLED", "JOB_STATE_CANCELLED":
		return JobStatus{State: JobStateCancelled, Raw: raw, Done: true}, nil
	case "BATCH_STATE_EXPIRED", "JOB_STATE_EXPIRED":
		return JobStatus{State: JobStateExpired, Raw: raw, Done: true}, nil
	case "BATCH_STATE_RUNNING", "JOB_STATE_RUNNING":
		return JobStatus{State: JobStateRunning, Raw: raw, Done: false}, nil
	default:
		if op.Done {
			return JobStatus{State: JobStateSucceeded, Raw: raw, Done: true}, nil
		}
		return JobStatus{State: JobStatePending, Raw: raw, Done: false}, nil
	}
}

// FetchResults retrieves inline responses for a completed Gemini batch job.
func (g *GeminiBatch) FetchResults(ctx context.Context, jobID string, expectedIDs []string) ([]BatchResult, error) {
	op, err := g.getOperation(ctx, jobID)
	if err != nil {
		return nil, err
	}
	entries := op.Response.InlinedResponses.InlinedResponses
	if len(entries) == 0 {
		entries = op.Metadata.Output.InlinedResponses.InlinedResponses
	}
	results := make([]BatchResult, 0, len(entries))
	for i, e := range entries {
		id := e.Metadata["key"]
		if id == "" && i < len(expectedIDs) {
			id = expectedIDs[i]
		}
		if e.Error != nil {
			results = append(results, BatchResult{
				ID:  id,
				Err: fmt.Errorf("gemini item error %d: %s", e.Error.Code, e.Error.Message),
			})
			continue
		}
		if e.Response == nil || len(e.Response.Candidates) == 0 || len(e.Response.Candidates[0].Content.Parts) == 0 {
			results = append(results, BatchResult{
				ID:  id,
				Err: errors.New("gemini item returned empty response"),
			})
			continue
		}
		results = append(results, BatchResult{
			ID:   id,
			JSON: e.Response.Candidates[0].Content.Parts[0].Text,
		})
	}
	return results, nil
}
