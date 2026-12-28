package pipeline

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/andreassag/starcurate/internal/classify"
	"github.com/andreassag/starcurate/internal/config"
	"github.com/andreassag/starcurate/internal/github"
	"github.com/andreassag/starcurate/internal/llm"
	"github.com/andreassag/starcurate/internal/store"
)

// GitHubClient captures the GitHub operations used by Pipeline.
type GitHubClient interface {
	FetchStarredRepos(ctx context.Context, opts github.FetchOptions) ([]github.Repo, error)
	EnsureLists(ctx context.Context, specs []config.ListSpec, isPrivate bool) (map[string]string, error)
	UpdateUserListsForItem(ctx context.Context, repoNodeID string, listIDs []string) error
}

// Pipeline coordinates /submit and /collect triage runs.
type Pipeline struct {
	cfg    *config.Config
	gh     GitHubClient
	store  store.Store
	llm    llm.BatchProvider
	logger *slog.Logger
	now    func() time.Time
}

// New constructs a Pipeline.
func New(cfg *config.Config, gh GitHubClient, st store.Store, provider llm.BatchProvider, logger *slog.Logger) *Pipeline {
	if logger == nil {
		logger = slog.Default()
	}
	return &Pipeline{
		cfg:    cfg,
		gh:     gh,
		store:  st,
		llm:    provider,
		logger: logger,
		now:    time.Now,
	}
}

// SubmitOptions tunes a single Submit run.
type SubmitOptions struct {
	Limit      int
	Reclassify bool
	DryRun     bool
}

// SubmitSummary is returned by Submit (and serialized by POST /submit).
type SubmitSummary struct {
	Status    string `json:"status"`
	JobID     string `json:"job_id,omitempty"`
	Provider  string `json:"provider,omitempty"`
	Model     string `json:"model,omitempty"`
	Submitted int    `json:"submitted"`
	Message   string `json:"message,omitempty"`
}

// CollectOptions tunes a single Collect run.
type CollectOptions struct {
	DryRun bool
}

// CollectSummary is returned by Collect (and serialized by POST /collect).
type CollectSummary struct {
	Status  string         `json:"status"`
	JobID   string         `json:"job_id,omitempty"`
	Applied int            `json:"applied"`
	Failed  int            `json:"failed"`
	Stale   int            `json:"stale"`
	Message string         `json:"message,omitempty"`
	Entries []AppliedEntry `json:"entries,omitempty"`
}

// AppliedEntry summarizes one classified repository result.
type AppliedEntry struct {
	FullName    string   `json:"full_name"`
	Lists       []string `json:"lists"`
	Tags        []string `json:"tags,omitempty"`
	Summary     string   `json:"summary"`
	Archived    bool     `json:"archived"`
	Stale       bool     `json:"stale"`
	StaleReason string   `json:"stale_reason,omitempty"`
}

// Submit fetches newly starred repositories, builds bounded inline batch prompts,
// persists the idempotency lock in Store, and submits the batch job.
func (p *Pipeline) Submit(ctx context.Context, opts SubmitOptions) (SubmitSummary, error) {
	st, etag, err := p.store.Load(ctx)
	if err != nil {
		return SubmitSummary{}, fmt.Errorf("load state: %w", err)
	}
	if st.ActiveJob != nil {
		return SubmitSummary{
			Status:   "already_in_flight",
			JobID:    st.ActiveJob.JobID,
			Provider: st.ActiveJob.Provider,
			Model:    st.ActiveJob.Model,
			Message:  "batch job already active; wait for collect",
		}, nil
	}

	now := p.now().UTC()
	remRPD := llm.RemainingRPD(st.Quota, now, p.cfg.LLMRPD)
	if remRPD <= 0 {
		return SubmitSummary{Status: "quota_exhausted", Message: "daily LLM_RPD budget exhausted"}, nil
	}

	stopAt := make(map[string]struct{}, len(st.Repos))
	if !opts.Reclassify {
		for name := range st.Repos {
			stopAt[name] = struct{}{}
		}
	}

	maxRepos := p.cfg.LLMMaxBatchSize
	if opts.Limit > 0 && (maxRepos <= 0 || opts.Limit < maxRepos) {
		maxRepos = opts.Limit
	}
	if remRPD < maxRepos {
		maxRepos = remRPD
	}

	repos, err := p.gh.FetchStarredRepos(ctx, github.FetchOptions{
		StopAt:         stopAt,
		MaxRepos:       maxRepos,
		IgnoreStopAt:   opts.Reclassify,
		ReadmeMaxBytes: p.cfg.ReadmeMaxBytes,
		Concurrency:    p.cfg.FetchConcurrency,
	})
	if err != nil {
		return SubmitSummary{}, fmt.Errorf("fetch starred repos: %w", err)
	}

	if len(repos) == 0 {
		return SubmitSummary{Status: "no_new_repos", Message: "no uncategorized starred repositories found"}, nil
	}

	sysPrompt := classify.BuildSystemPrompt(p.cfg.AllowedLists)
	schema := classify.ResponseSchema(p.cfg.AllowedLists)
	items := make([]llm.BatchItem, 0, len(repos))
	for _, r := range repos {
		items = append(items, llm.BatchItem{
			ID:           r.FullName,
			SystemPrompt: sysPrompt,
			UserPrompt:   classify.BuildUserPrompt(r),
			Schema:       schema,
		})
	}

	planned, err := llm.PlanBatch(items, maxRepos, p.cfg.LLMMaxPayloadBytes, p.cfg.LLMTPM, remRPD)
	if err != nil {
		return SubmitSummary{}, fmt.Errorf("plan batch: %w", err)
	}
	if len(planned) == 0 {
		return SubmitSummary{Status: "no_new_repos"}, nil
	}

	if opts.DryRun {
		return SubmitSummary{
			Status:    "dry_run",
			Provider:  p.llm.Name(),
			Model:     p.llm.Model(),
			Submitted: len(planned),
			Message:   "dry run: skipped LLM submission and state write",
		}, nil
	}

	jobID, err := p.llm.Submit(ctx, planned)
	if err != nil {
		return SubmitSummary{}, fmt.Errorf("submit batch: %w", err)
	}

	pending := make([]store.PendingRepo, 0, len(planned))
	for i := range planned {
		r := repos[i]
		pending = append(pending, store.PendingRepo{
			NodeID:    r.NodeID,
			FullName:  r.FullName,
			StarredAt: r.StarredAt,
			Language:  r.Language,
			License:   r.License,
			PushedAt:  r.PushedAt,
			Archived:  r.Archived,
		})
	}

	if err := llm.ReserveRPD(&st.Quota, now, p.cfg.LLMRPD, len(planned)); err != nil {
		return SubmitSummary{}, err
	}
	st.ActiveJob = &store.ActiveJob{
		JobID:       jobID,
		Provider:    p.llm.Name(),
		Model:       p.llm.Model(),
		SubmittedAt: now,
		Items:       pending,
	}

	if _, err := p.store.Save(ctx, st, etag); err != nil {
		return SubmitSummary{}, fmt.Errorf("save active job state: %w", err)
	}

	p.logger.Info("submitted batch job",
		"job_id", jobID,
		"provider", p.llm.Name(),
		"model", p.llm.Model(),
		"items", len(pending),
	)
	return SubmitSummary{
		Status:    "submitted",
		JobID:     jobID,
		Provider:  p.llm.Name(),
		Model:     p.llm.Model(),
		Submitted: len(pending),
	}, nil
}

// Collect polls the active batch job. If still pending, returns immediately.
// Once succeeded, validates classifications, applies strict-replace GitHub Lists sync
// (unless DryRun), updates state, and clears ActiveJob.
func (p *Pipeline) Collect(ctx context.Context, opts CollectOptions) (CollectSummary, error) {
	st, etag, err := p.store.Load(ctx)
	if err != nil {
		return CollectSummary{}, fmt.Errorf("load state: %w", err)
	}
	if st.ActiveJob == nil {
		return CollectSummary{Status: "idle", Message: "no active batch job"}, nil
	}

	job := st.ActiveJob
	status, err := p.llm.Status(ctx, job.JobID)
	if err != nil {
		return CollectSummary{}, fmt.Errorf("poll job %s: %w", job.JobID, err)
	}
	if !status.Done {
		return CollectSummary{
			Status:  "pending",
			JobID:   job.JobID,
			Message: string(status.State),
		}, nil
	}

	if status.State != llm.JobStateSucceeded {
		msg := fmt.Sprintf("batch job ended with state %s: %s", status.State, status.Message)
		p.logger.Warn("clearing failed batch job", "job_id", job.JobID, "state", status.State, "message", status.Message)
		st.ActiveJob = nil
		if !opts.DryRun {
			if _, err := p.store.Save(ctx, st, etag); err != nil {
				return CollectSummary{}, fmt.Errorf("clear failed job state: %w", err)
			}
		}
		return CollectSummary{Status: "job_failed", JobID: job.JobID, Message: msg}, nil
	}

	expectedIDs := make([]string, 0, len(job.Items))
	byName := make(map[string]store.PendingRepo, len(job.Items))
	for _, it := range job.Items {
		expectedIDs = append(expectedIDs, it.FullName)
		byName[it.FullName] = it
	}

	results, err := p.llm.FetchResults(ctx, job.JobID, expectedIDs)
	if err != nil {
		return CollectSummary{}, fmt.Errorf("fetch batch results %s: %w", job.JobID, err)
	}

	var listIDs map[string]string
	if !opts.DryRun {
		listIDs, err = p.gh.EnsureLists(ctx, p.cfg.ManagedLists(), p.cfg.GitHubListsPrivate)
		if err != nil {
			return CollectSummary{}, fmt.Errorf("ensure GitHub lists: %w", err)
		}
	}

	now := p.now().UTC()
	summary := CollectSummary{
		Status: "applied",
		JobID:  job.JobID,
	}

	for _, res := range results {
		meta, ok := byName[res.ID]
		if !ok {
			summary.Failed++
			continue
		}
		if res.Err != nil {
			p.logger.Warn("batch item failed", "repo", res.ID, "err", res.Err)
			summary.Failed++
			continue
		}

		parsed, err := classify.ParseAndValidate(res.JSON, p.cfg.AllowedLists)
		if err != nil {
			p.logger.Warn("invalid classification output", "repo", res.ID, "err", err)
			summary.Failed++
			continue
		}

		stale := classify.EvaluateStaleness(github.Repo{
			Archived: meta.Archived,
			PushedAt: meta.PushedAt,
		}, now, p.cfg.StaleAfterDays)
		finalLists := classify.MergeFinalLists(parsed.Lists, stale, p.cfg.StaleListName)

		if !opts.DryRun {
			targetIDs := make([]string, 0, len(finalLists))
			for _, name := range finalLists {
				if id, exists := listIDs[name]; exists {
					targetIDs = append(targetIDs, id)
				}
			}
			if len(targetIDs) == 0 {
				summary.Failed++
				continue
			}
			if err := p.gh.UpdateUserListsForItem(ctx, meta.NodeID, targetIDs); err != nil {
				p.logger.Warn("failed updating GitHub lists", "repo", res.ID, "err", err)
				summary.Failed++
				continue
			}
		}

		if stale.Stale {
			summary.Stale++
		}
		summary.Applied++
		summary.Entries = append(summary.Entries, AppliedEntry{
			FullName:    meta.FullName,
			Lists:       finalLists,
			Tags:        parsed.Tags,
			Summary:     parsed.Summary,
			Archived:    stale.Archived,
			Stale:       stale.Stale,
			StaleReason: stale.Reason,
		})

		st.Repos[meta.FullName] = store.RepoRecord{
			NodeID:       meta.NodeID,
			FullName:     meta.FullName,
			StarredAt:    meta.StarredAt,
			Language:     meta.Language,
			License:      meta.License,
			PushedAt:     meta.PushedAt,
			Archived:     stale.Archived,
			Stale:        stale.Stale,
			StaleReason:  stale.Reason,
			Summary:      parsed.Summary,
			Tags:         parsed.Tags,
			Lists:        finalLists,
			ClassifiedAt: now,
		}
		if meta.StarredAt.After(st.LastStarredAt) {
			st.LastStarredAt = meta.StarredAt
		}
	}

	st.ActiveJob = nil
	if !opts.DryRun {
		if _, err := p.store.Save(ctx, st, etag); err != nil {
			return CollectSummary{}, fmt.Errorf("save collected state: %w", err)
		}
	}

	p.logger.Info("collected batch job",
		"job_id", job.JobID,
		"applied", summary.Applied,
		"failed", summary.Failed,
		"stale", summary.Stale,
		"dry_run", opts.DryRun,
	)
	return summary, nil
}
