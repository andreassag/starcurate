package pipeline

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/andreassag/starcurate/internal/config"
	"github.com/andreassag/starcurate/internal/github"
	"github.com/andreassag/starcurate/internal/llm"
	"github.com/andreassag/starcurate/internal/store"
)

type fakeGH struct {
	repos   []github.Repo
	updated map[string][]string
}

func (f *fakeGH) FetchStarredRepos(_ context.Context, _ github.FetchOptions) ([]github.Repo, error) {
	return f.repos, nil
}
func (f *fakeGH) EnsureLists(_ context.Context, specs []config.ListSpec, _ bool) (map[string]string, error) {
	m := make(map[string]string, len(specs))
	for _, s := range specs {
		m[s.Name] = "UL_" + s.Name
	}
	return m, nil
}
func (f *fakeGH) UpdateUserListsForItem(_ context.Context, nodeID string, listIDs []string) error {
	f.updated[nodeID] = listIDs
	return nil
}

type fakeLLM struct {
	jobID   string
	status  llm.JobStatus
	results []llm.BatchResult
	submits int
}

func (f *fakeLLM) Name() string  { return "fake" }
func (f *fakeLLM) Model() string { return "fake-1" }
func (f *fakeLLM) Submit(_ context.Context, _ []llm.BatchItem) (string, error) {
	f.submits++
	return f.jobID, nil
}
func (f *fakeLLM) Status(_ context.Context, _ string) (llm.JobStatus, error) {
	return f.status, nil
}
func (f *fakeLLM) FetchResults(_ context.Context, _ string, _ []string) ([]llm.BatchResult, error) {
	return f.results, nil
}

func TestSubmitAndCollectFlow(t *testing.T) {
	ctx := context.Background()
	st := store.NewFileStore(filepath.Join(t.TempDir(), "state.json"))
	cfg := &config.Config{
		AllowedLists:       []config.ListSpec{{Name: "Comparative & microbial genomics"}, {Name: "Containers & Infra"}},
		StaleListName:      "Archived / Stale",
		StaleAfterDays:     730,
		LLMMaxBatchSize:    10,
		LLMMaxPayloadBytes: 1 << 20,
		LLMRPD:             100,
		ReadmeMaxBytes:     4096,
		FetchConcurrency:   2,
	}
	gh := &fakeGH{
		repos: []github.Repo{
			{
				NodeID:    "R_1",
				FullName:  "org/old-genomics",
				StarredAt: time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC),
				PushedAt:  time.Date(2022, 1, 1, 0, 0, 0, 0, time.UTC),
				README:    "bacterial genomics",
			},
		},
		updated: make(map[string][]string),
	}
	prov := &fakeLLM{
		jobID:  "job_1",
		status: llm.JobStatus{State: llm.JobStatePending, Done: false},
		results: []llm.BatchResult{
			{ID: "org/old-genomics", JSON: `{"lists":["Comparative & microbial genomics"],"tags":["genomics"],"summary":"Analyzes genomes."}`},
		},
	}

	p := New(cfg, gh, st, prov, nil)

	// Idle collect.
	col, err := p.Collect(ctx, CollectOptions{})
	if err != nil || col.Status != "idle" {
		t.Fatalf("expected idle collect, got %+v err=%v", col, err)
	}

	// First submit.
	sub, err := p.Submit(ctx, SubmitOptions{})
	if err != nil || sub.Status != "submitted" || sub.Submitted != 1 || prov.submits != 1 {
		t.Fatalf("unexpected submit: %+v err=%v", sub, err)
	}

	// Duplicate submit must be idempotently skipped.
	sub2, err := p.Submit(ctx, SubmitOptions{})
	if err != nil || sub2.Status != "already_in_flight" || prov.submits != 1 {
		t.Fatalf("expected already_in_flight, got %+v submits=%d err=%v", sub2, prov.submits, err)
	}

	// Pending collect exits cleanly.
	col, err = p.Collect(ctx, CollectOptions{})
	if err != nil || col.Status != "pending" {
		t.Fatalf("expected pending collect, got %+v err=%v", col, err)
	}

	// Completed collect applies both thematic and Archived / Stale dual-tag.
	prov.status = llm.JobStatus{State: llm.JobStateSucceeded, Done: true}
	col, err = p.Collect(ctx, CollectOptions{})
	if err != nil || col.Status != "applied" || col.Applied != 1 || col.Stale != 1 {
		t.Fatalf("unexpected applied collect: %+v err=%v", col, err)
	}
	if len(gh.updated["R_1"]) != 2 {
		t.Fatalf("expected dual-tagged 2 GitHub lists, got %+v", gh.updated["R_1"])
	}

	// Failed job clears active lock cleanly.
	_, err = p.Submit(ctx, SubmitOptions{Reclassify: true})
	if err != nil {
		t.Fatalf("reclassify submit failed: %v", err)
	}
	prov.status = llm.JobStatus{State: llm.JobStateFailed, Done: true, Message: "boom"}
	col, err = p.Collect(ctx, CollectOptions{})
	if err != nil || col.Status != "job_failed" {
		t.Fatalf("expected job_failed, got %+v err=%v", col, err)
	}

	// Dry-run submit does not call LLM Submit.
	subDry, err := p.Submit(ctx, SubmitOptions{DryRun: true, Reclassify: true})
	if err != nil || subDry.Status != "dry_run" {
		t.Fatalf("expected dry_run, got %+v err=%v", subDry, err)
	}

	// No new repos after catalog populated.
	gh.repos = nil
	subEmpty, err := p.Submit(ctx, SubmitOptions{})
	if err != nil || subEmpty.Status != "no_new_repos" {
		t.Fatalf("expected no_new_repos, got %+v err=%v", subEmpty, err)
	}
}
