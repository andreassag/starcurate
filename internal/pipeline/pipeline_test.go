package pipeline

import (
	"context"
	"errors"
	"fmt"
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

func (f *fakeGH) FetchStarredRepos(_ context.Context, opts github.FetchOptions) ([]github.Repo, error) {
	var out []github.Repo
	for _, r := range f.repos {
		if len(opts.Skip) > 0 {
			if _, skip := opts.Skip[r.FullName]; skip {
				continue
			}
		}
		out = append(out, r)
		if opts.MaxRepos > 0 && len(out) >= opts.MaxRepos {
			break
		}
	}
	return out, nil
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
	nextID       int
	failOnSubmit int
	statuses     map[string]llm.JobStatus
	results      map[string][]llm.BatchResult
	submits      int
}

func (f *fakeLLM) Name() string  { return "fake" }
func (f *fakeLLM) Model() string { return "fake-1" }

func (f *fakeLLM) Submit(_ context.Context, _ []llm.BatchItem) (string, error) {
	f.submits++
	if f.failOnSubmit > 0 && f.submits == f.failOnSubmit {
		return "", errors.New("simulated submit failure")
	}
	f.nextID++
	return fmt.Sprintf("job_%d", f.nextID), nil
}

func (f *fakeLLM) Status(_ context.Context, jobID string) (llm.JobStatus, error) {
	if st, ok := f.statuses[jobID]; ok {
		return st, nil
	}
	return llm.JobStatus{State: llm.JobStatePending, Done: false}, nil
}

func (f *fakeLLM) FetchResults(_ context.Context, jobID string, _ []string) ([]llm.BatchResult, error) {
	return f.results[jobID], nil
}

func TestSubmitAndCollectFlow(t *testing.T) {
	ctx := context.Background()
	st := store.NewFileStore(filepath.Join(t.TempDir(), "state.json"))
	cfg := &config.Config{
		AllowedLists:               []config.ListSpec{{Name: "Comparative & microbial genomics"}, {Name: "Containers & Infra"}},
		StaleListName:              "Archived / Stale",
		StaleAfterDays:             730,
		LLMConcurrentBatchRequests: 1,
		LLMBatchEnqueuedTokens:     3000000,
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
		statuses: map[string]llm.JobStatus{
			"job_1": {State: llm.JobStatePending, Done: false},
		},
		results: map[string][]llm.BatchResult{
			"job_1": {
				{ID: "org/old-genomics", JSON: `{"lists":["Comparative & microbial genomics"],"tags":["genomics"],"summary":"Analyzes genomes."}`},
			},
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
	if err != nil || sub.Status != "submitted" || sub.Submitted != 1 || len(sub.JobIDs) != 1 || prov.submits != 1 {
		t.Fatalf("unexpected submit: %+v err=%v", sub, err)
	}

	// Second submit hits concurrency limit.
	sub2, err := p.Submit(ctx, SubmitOptions{})
	if err != nil || sub2.Status != "concurrency_limit_reached" || prov.submits != 1 {
		t.Fatalf("expected concurrency_limit_reached, got %+v submits=%d err=%v", sub2, prov.submits, err)
	}

	// Pending collect exits cleanly.
	col, err = p.Collect(ctx, CollectOptions{})
	if err != nil || col.Status != "pending" || col.PendingJobs != 1 {
		t.Fatalf("expected pending collect, got %+v err=%v", col, err)
	}

	// Completed collect applies both thematic and Archived / Stale dual-tag.
	prov.statuses["job_1"] = llm.JobStatus{State: llm.JobStateSucceeded, Done: true}
	col, err = p.Collect(ctx, CollectOptions{})
	if err != nil || col.Status != "applied" || col.Applied != 1 || col.Stale != 1 || len(col.CompletedJobs) != 1 {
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
	prov.statuses["job_2"] = llm.JobStatus{State: llm.JobStateFailed, Done: true, Message: "boom"}
	col, err = p.Collect(ctx, CollectOptions{})
	if err != nil || col.Status != "job_failed" || len(col.FailedJobs) != 1 {
		t.Fatalf("expected job_failed, got %+v err=%v", col, err)
	}

	// Dry-run submit does not call LLM Submit.
	subDry, err := p.Submit(ctx, SubmitOptions{DryRun: true, Reclassify: true})
	if err != nil || subDry.Status != "dry_run" || subDry.Batches != 1 {
		t.Fatalf("expected dry_run, got %+v err=%v", subDry, err)
	}

	// No new repos after catalog populated.
	gh.repos = nil
	subEmpty, err := p.Submit(ctx, SubmitOptions{})
	if err != nil || subEmpty.Status != "no_new_repos" {
		t.Fatalf("expected no_new_repos, got %+v err=%v", subEmpty, err)
	}
}

func TestMultiBatchSubmitCollectAndLimits(t *testing.T) {
	ctx := context.Background()
	st := store.NewFileStore(filepath.Join(t.TempDir(), "state.json"))
	cfg := &config.Config{
		AllowedLists:               []config.ListSpec{{Name: "Containers & Infra"}},
		StaleListName:              "Archived / Stale",
		StaleAfterDays:             730,
		LLMConcurrentBatchRequests: 3,
		LLMBatchEnqueuedTokens:     3000000,
	}

	// 120 repos -> 3 batches of 50, 50, 20.
	repos := make([]github.Repo, 120)
	for i := range repos {
		repos[i] = github.Repo{
			NodeID:    fmt.Sprintf("R_%03d", i),
			FullName:  fmt.Sprintf("org/repo-%03d", i),
			StarredAt: time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC),
			PushedAt:  time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		}
	}
	gh := &fakeGH{repos: repos, updated: make(map[string][]string)}
	prov := &fakeLLM{
		failOnSubmit: 2, // simulate partial failure on second batch
		statuses:     make(map[string]llm.JobStatus),
		results:      make(map[string][]llm.BatchResult),
	}

	p := New(cfg, gh, st, prov, nil)
	if _, err := p.Submit(ctx, SubmitOptions{}); err == nil {
		t.Fatal("expected error on simulated 2nd batch submit failure")
	}

	// First batch must already be persisted (crash-safe).
	loaded, _, err := st.Load(ctx)
	if err != nil || len(loaded.ActiveJobs) != 1 || len(loaded.ActiveJobs[0].Items) != 50 {
		t.Fatalf("expected 1 persisted batch of 50, got %+v err=%v", loaded, err)
	}

	// Next submit skips the 50 in-flight repos and submits the remaining 70 in 2 batches (50, 20).
	prov.failOnSubmit = 0
	sub, err := p.Submit(ctx, SubmitOptions{})
	if err != nil || sub.Status != "submitted" || sub.Batches != 2 || sub.Submitted != 70 {
		t.Fatalf("expected 2 batches (70 repos), got %+v err=%v", sub, err)
	}

	// Collect with mixed states: job_1 succeeded, job_2 failed, job_3 pending.
	prov.statuses["job_1"] = llm.JobStatus{State: llm.JobStateSucceeded, Done: true}
	prov.results["job_1"] = []llm.BatchResult{
		{ID: "org/repo-000", JSON: `{"lists":["Containers & Infra"],"tags":["infra"],"summary":"Tool."}`},
	}
	prov.statuses["job_2"] = llm.JobStatus{State: llm.JobStateFailed, Done: true, Message: "failed"}
	prov.statuses["job_3"] = llm.JobStatus{State: llm.JobStatePending, Done: false}

	col, err := p.Collect(ctx, CollectOptions{})
	if err != nil {
		t.Fatalf("Collect failed: %v", err)
	}
	if col.Status != "applied" || len(col.CompletedJobs) != 1 || len(col.FailedJobs) != 1 || col.PendingJobs != 1 {
		t.Fatalf("unexpected mixed collect summary: %+v", col)
	}

	// Enqueued token limit reached check.
	cfg.LLMBatchEnqueuedTokens = 100
	subTok, err := p.Submit(ctx, SubmitOptions{})
	if err != nil || subTok.Status != "enqueued_token_limit_reached" {
		t.Fatalf("expected enqueued_token_limit_reached, got %+v err=%v", subTok, err)
	}
}
