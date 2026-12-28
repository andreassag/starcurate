//go:build gemini && !mistral

package llm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGeminiBatchLifecycle(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-goog-api-key") != "gem-key" {
			t.Errorf("missing x-goog-api-key")
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1beta/models/gemini-2.5-flash:batchGenerateContent":
			_, _ = w.Write([]byte(`{"name":"batches/abc123"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1beta/batches/abc123":
			_, _ = w.Write([]byte(`{
				"name": "batches/abc123",
				"done": true,
				"metadata": {"state": "BATCH_STATE_SUCCEEDED"},
				"response": {
					"inlinedResponses": {
						"inlinedResponses": [
							{
								"metadata": {"key": "owner/repo"},
								"response": {
									"candidates": [
										{"content": {"parts": [{"text": "{\"lists\":[\"Containers & Infra\"],\"tags\":[\"docker\"],\"summary\":\"Runs containers.\"}"}]}}
									]
								}
							}
						]
					}
				}
			}`))
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	p, err := NewBatchProvider(ProviderConfig{BaseURL: srv.URL, APIKey: "gem-key", Model: "models/gemini-2.5-flash"})
	if err != nil {
		t.Fatalf("NewBatchProvider failed: %v", err)
	}
	if p.Name() != "gemini" || p.Model() != "gemini-2.5-flash" {
		t.Fatalf("unexpected provider identity: %s / %s", p.Name(), p.Model())
	}

	ctx := context.Background()
	jobID, err := p.Submit(ctx, []BatchItem{{ID: "owner/repo", SystemPrompt: "sys", UserPrompt: "user"}})
	if err != nil || jobID != "batches/abc123" {
		t.Fatalf("Submit got jobID=%q err=%v", jobID, err)
	}

	st, err := p.Status(ctx, jobID)
	if err != nil || !st.Done || st.State != JobStateSucceeded {
		t.Fatalf("Status got %+v err=%v", st, err)
	}

	results, err := p.FetchResults(ctx, jobID, []string{"owner/repo"})
	if err != nil || len(results) != 1 || results[0].Err != nil {
		t.Fatalf("FetchResults got %+v err=%v", results, err)
	}
	if !strings.Contains(results[0].JSON, "Containers & Infra") {
		t.Fatalf("unexpected JSON: %q", results[0].JSON)
	}

	// Validate missing API key error.
	if _, err := NewBatchProvider(ProviderConfig{}); err == nil {
		t.Fatal("expected error when API key is missing")
	}

	// Verify state mapping across non-succeeded states.
	for rawState, want := range map[string]JobState{
		"BATCH_STATE_FAILED":    JobStateFailed,
		"BATCH_STATE_CANCELLED": JobStateCancelled,
		"BATCH_STATE_EXPIRED":   JobStateExpired,
		"BATCH_STATE_RUNNING":   JobStateRunning,
		"BATCH_STATE_PENDING":   JobStatePending,
	} {
		stateSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"name":"batches/s","done":false,"metadata":{"state":"` + rawState + `"}}`))
		}))
		sp, _ := NewBatchProvider(ProviderConfig{BaseURL: stateSrv.URL, APIKey: "k"})
		got, err := sp.Status(ctx, "s")
		stateSrv.Close()
		if err != nil || got.State != want {
			t.Fatalf("state %s: got %+v err=%v", rawState, got, err)
		}
	}
}
