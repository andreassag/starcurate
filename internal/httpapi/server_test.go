package httpapi

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/andreassag/starcurate/internal/pipeline"
)

type fakeRunner struct {
	submits  int
	collects int
}

func (f *fakeRunner) Submit(_ context.Context, _ pipeline.SubmitOptions) (pipeline.SubmitSummary, error) {
	f.submits++
	return pipeline.SubmitSummary{Status: "submitted", Submitted: 2}, nil
}

func (f *fakeRunner) Collect(_ context.Context, _ pipeline.CollectOptions) (pipeline.CollectSummary, error) {
	f.collects++
	return pipeline.CollectSummary{Status: "pending"}, nil
}

func TestServerRoutesAndAuth(t *testing.T) {
	fr := &fakeRunner{}
	srv := New(fr, "gemini", "secret-token", false, nil)
	h := srv.Handler()

	// Healthz is unauthenticated.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "gemini") {
		t.Fatalf("unexpected healthz: %d %s", rec.Code, rec.Body.String())
	}

	// Missing auth must fail closed.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/submit", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", rec.Code)
	}

	// Bearer token on /submit.
	req := httptest.NewRequest(http.MethodPost, "/submit", nil)
	req.Header.Set("Authorization", "Bearer secret-token")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || fr.submits != 1 {
		t.Fatalf("unexpected /submit: %d %s", rec.Code, rec.Body.String())
	}

	// X-Trigger-Token body dispatch on POST /.
	req = httptest.NewRequest(http.MethodPost, "/", bytes.NewBufferString(`{"action":"collect"}`))
	req.Header.Set("X-Trigger-Token", "secret-token")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || fr.collects != 1 {
		t.Fatalf("unexpected dispatch collect: %d %s", rec.Code, rec.Body.String())
	}

	// Invalid action.
	req = httptest.NewRequest(http.MethodPost, "/", bytes.NewBufferString(`{"action":"nope"}`))
	req.Header.Set("X-Trigger-Token", "secret-token")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid action, got %d", rec.Code)
	}

	// Invalid JSON body.
	req = httptest.NewRequest(http.MethodPost, "/", bytes.NewBufferString(`{bad`))
	req.Header.Set("X-Trigger-Token", "secret-token")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid JSON, got %d", rec.Code)
	}

	// Dispatch submit action.
	req = httptest.NewRequest(http.MethodPost, "/", bytes.NewBufferString(`{"action":"submit"}`))
	req.Header.Set("X-Trigger-Token", "secret-token")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || fr.submits != 2 {
		t.Fatalf("expected submit dispatch 200, got %d submits=%d", rec.Code, fr.submits)
	}
}
