//go:build mistral && !gemini

package llm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMistralBatchLifecycleInlineAndFile(t *testing.T) {
	mode := "inline"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer mis-key" {
			t.Errorf("missing Bearer auth")
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/batch/jobs":
			_, _ = w.Write([]byte(`{"id":"job_99"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/batch/jobs/job_99" && r.URL.Query().Get("inline") == "true":
			if mode == "inline" {
				_, _ = w.Write([]byte(`{
					"id": "job_99",
					"status": "SUCCESS",
					"output_file": {
						"data": [
							{
								"custom_id": "owner/repo",
								"response": {
									"status_code": 200,
									"body": {
										"choices": [{"message": {"content": "{\"lists\":[\"Containers & Infra\"],\"tags\":[\"vm\"],\"summary\":\"Runs VMs.\"}"}}]
									}
								}
							}
						]
					}
				}`))
			} else {
				_, _ = w.Write([]byte(`{"id":"job_99","status":"SUCCESS","output_file":"file_abc"}`))
			}
		case r.Method == http.MethodGet && r.URL.Path == "/v1/batch/jobs/job_99":
			_, _ = w.Write([]byte(`{"id":"job_99","status":"SUCCESS"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/files/file_abc/content":
			_, _ = w.Write([]byte("{\"custom_id\":\"owner/repo\",\"response\":{\"status_code\":200,\"body\":{\"choices\":[{\"message\":{\"content\":\"{\\\"lists\\\":[\\\"Containers & Infra\\\"],\\\"tags\\\":[\\\"vm\\\"],\\\"summary\\\":\\\"Streamed.\\\"}\"}}]}}}\n"))
		default:
			t.Errorf("unexpected request: %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	p, err := NewBatchProvider(ProviderConfig{BaseURL: srv.URL, APIKey: "mis-key"})
	if err != nil {
		t.Fatalf("NewBatchProvider failed: %v", err)
	}
	if p.Name() != "mistral" || p.Model() != DefaultMistralModel {
		t.Fatalf("unexpected provider identity: %s / %s", p.Name(), p.Model())
	}

	ctx := context.Background()
	jobID, err := p.Submit(ctx, []BatchItem{{ID: "owner/repo", SystemPrompt: "sys", UserPrompt: "user"}})
	if err != nil || jobID != "job_99" {
		t.Fatalf("Submit got jobID=%q err=%v", jobID, err)
	}

	st, err := p.Status(ctx, jobID)
	if err != nil || !st.Done || st.State != JobStateSucceeded {
		t.Fatalf("Status got %+v err=%v", st, err)
	}

	results, err := p.FetchResults(ctx, jobID, nil)
	if err != nil || len(results) != 1 || results[0].Err != nil {
		t.Fatalf("FetchResults inline failed: %+v err=%v", results, err)
	}
	if !strings.Contains(results[0].JSON, "Runs VMs.") {
		t.Fatalf("unexpected inline JSON: %q", results[0].JSON)
	}

	mode = "file"
	results, err = p.FetchResults(ctx, jobID, nil)
	if err != nil || len(results) != 1 || results[0].Err != nil {
		t.Fatalf("FetchResults file failed: %+v err=%v", results, err)
	}
	if !strings.Contains(results[0].JSON, "Streamed.") {
		t.Fatalf("unexpected streamed JSON: %q", results[0].JSON)
	}

	if _, err := NewBatchProvider(ProviderConfig{}); err == nil {
		t.Fatal("expected error when API key is missing")
	}

	for rawState, want := range map[string]JobState{
		"FAILED":                 JobStateFailed,
		"TIMEOUT_EXCEEDED":       JobStateExpired,
		"CANCELLED":              JobStateCancelled,
		"RUNNING":                JobStateRunning,
		"CANCELLATION_REQUESTED": JobStateRunning,
		"QUEUED":                 JobStatePending,
	} {
		stateSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"id":"j","status":"` + rawState + `"}`))
		}))
		sp, _ := NewBatchProvider(ProviderConfig{BaseURL: stateSrv.URL, APIKey: "k"})
		got, err := sp.Status(ctx, "j")
		stateSrv.Close()
		if err != nil || got.State != want {
			t.Fatalf("state %s: got %+v err=%v", rawState, got, err)
		}
	}
}
