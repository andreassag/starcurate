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
	Status         string   `json:"status"`
	JobIDs         []string `json:"job_ids,omitempty"`
	Provider       string   `json:"provider,omitempty"`
	Model          string   `json:"model,omitempty"`
	Batches        int      `json:"batches,omitempty"`
	Submitted      int      `json:"submitted"`
	EnqueuedTokens int      `json:"enqueued_tokens,omitempty"`
	Message        string   `json:"message,omitempty"`
}

// CollectOptions tunes a single Collect run.
type CollectOptions struct {
	DryRun bool
}

// CollectSummary is returned by Collect (and serialized by POST /collect).
type CollectSummary struct {
	Status        string         `json:"status"`
	CompletedJobs []string       `json:"completed_jobs,omitempty"`
	FailedJobs    []string       `json:"failed_jobs,omitempty"`
	PendingJobs   int            `json:"pending_jobs,omitempty"`
	Applied       int            `json:"applied"`
	Failed        int            `json:"failed"`
	Stale         int            `json:"stale"`
	Message       string         `json:"message,omitempty"`
	Entries       []AppliedEntry `json:"entries,omitempty"`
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

// Submit fetches unclassified starred repositories, chunks them into batches bounded by
// LLM_CONCURRENT_BATCH_REQUESTS and LLM_BATCH_ENQUEUED_TOKENS, submits each batch, and
// persists state after every submitted job so partial progress is never orphaned.
func (p *Pipeline) Submit(ctx context.Context, opts SubmitOptions) (SubmitSummary, error) {
	st, etag, err := p.store.Load(ctx)
	if err != nil {
		return SubmitSummary{}, fmt.Errorf("load state: %w", err)
	}

	availableSlots := p.cfg.LLMConcurrentBatchRequests - len(st.ActiveJobs)
	if availableSlots <= 0 {
		return SubmitSummary{
			Status:         "concurrency_limit_reached",
			JobIDs:         activeJobIDs(st.ActiveJobs),
			EnqueuedTokens: st.EnqueuedTokens(),
			Message:        "maximum concurrent batch requests reached",
		}, nil
	}

	enqueued := st.EnqueuedTokens()
	if p.cfg.LLMBatchEnqueuedTokens > 0 && enqueued >= p.cfg.LLMBatchEnqueuedTokens {
		return SubmitSummary{
			Status:         "enqueued_token_limit_reached",
			JobIDs:         activeJobIDs(st.ActiveJobs),
			EnqueuedTokens: enqueued,
			Message:        "enqueued batch token limit reached",
		}, nil
	}

	skip := st.PendingRepoNames()
	if !opts.Reclassify {
		for name := range st.Repos {
			skip[name] = struct{}{}
		}
	}

	maxRepos := availableSlots * config.MaxBatchSize
	if opts.Limit > 0 && opts.Limit < maxRepos {
		maxRepos = opts.Limit
	}

	repos, err := p.gh.FetchStarredRepos(ctx, github.FetchOptions{
		Skip:           skip,
		MaxRepos:       maxRepos,
		ReadmeMaxBytes: config.ReadmeMaxBytes,
		Concurrency:    config.FetchConcurrency,
	})
	if err != nil {
		return SubmitSummary{}, fmt.Errorf("fetch starred repos: %w", err)
	}
	if len(repos) == 0 {
		return SubmitSummary{Status: "no_new_repos", Message: "no uncategorized starred repositories found"}, nil
	}

	sysPrompt := classify.BuildSystemPrompt(p.cfg.AllowedLists)
	schema := classify.ResponseSchema(p.cfg.AllowedLists)
	repoByName := make(map[string]github.Repo, len(repos))
	items := make([]llm.BatchItem, 0, len(repos))
	for _, r := range repos {
		repoByName[r.FullName] = r
		items = append(items, llm.BatchItem{
			ID:           r.FullName,
			SystemPrompt: sysPrompt,
			UserPrompt:   classify.BuildUserPrompt(r),
			Schema:       schema,
		})
	}

	batches, err := llm.PlanBatches(items, llm.PlanOptions{
		MaxBatches:        availableSlots,
		MaxBatchSize:      config.MaxBatchSize,
		MaxPayloadBytes:   config.MaxPayloadBytes,
		MaxEnqueuedTokens: p.cfg.LLMBatchEnqueuedTokens,
		EnqueuedTokens:    enqueued,
	})
	if err != nil {
		return SubmitSummary{}, fmt.Errorf("plan batches: %w", err)
	}
	if len(batches) == 0 {
		return SubmitSummary{
			Status:         "enqueued_token_limit_reached",
			JobIDs:         activeJobIDs(st.ActiveJobs),
			EnqueuedTokens: enqueued,
			Message:        "remaining enqueued batch token budget too small for next repository",
		}, nil
	}

	var (
		totalItems  int
		totalTokens int
	)
	for _, b := range batches {
		totalItems += len(b.Items)
		totalTokens += b.EstimatedTokens
	}

	if opts.DryRun {
		return SubmitSummary{
			Status:         "dry_run",
			Provider:       p.llm.Name(),
			Model:          p.llm.Model(),
			Batches:        len(batches),
			Submitted:      totalItems,
			EnqueuedTokens: totalTokens,
			Message:        "dry run: skipped LLM submission and state write",
		}, nil
	}

	now := p.now().UTC()
	jobIDs := make([]string, 0, len(batches))
	submitted := 0
	submittedTokens := 0

	for _, b := range batches {
		jobID, err := p.llm.Submit(ctx, b.Items)
		if err != nil {
			return SubmitSummary{}, fmt.Errorf("submit batch: %w", err)
		}

		pending := make([]store.PendingRepo, 0, len(b.Items))
		for _, it := range b.Items {
			r := repoByName[it.ID]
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

		st.ActiveJobs = append(st.ActiveJobs, store.ActiveJob{
			JobID:           jobID,
			Provider:        p.llm.Name(),
			Model:           p.llm.Model(),
			SubmittedAt:     now,
			EstimatedTokens: b.EstimatedTokens,
			Items:           pending,
		})

		etag, err = p.store.Save(ctx, st, etag)
		if err != nil {
			return SubmitSummary{}, fmt.Errorf("save active job state: %w", err)
		}

		jobIDs = append(jobIDs, jobID)
		submitted += len(pending)
		submittedTokens += b.EstimatedTokens
		p.logger.Info("submitted batch job",
			"job_id", jobID,
			"provider", p.llm.Name(),
			"model", p.llm.Model(),
			"items", len(pending),
			"estimated_tokens", b.EstimatedTokens,
		)
	}

	return SubmitSummary{
		Status:         "submitted",
		JobIDs:         jobIDs,
		Provider:       p.llm.Name(),
		Model:          p.llm.Model(),
		Batches:        len(jobIDs),
		Submitted:      submitted,
		EnqueuedTokens: submittedTokens,
	}, nil
}

// Collect polls all active batch jobs. Pending jobs remain queued; failed jobs are
// cleared; succeeded jobs are validated, applied to GitHub Star Lists (unless DryRun),
// persisted to Store, and removed from ActiveJobs.
func (p *Pipeline) Collect(ctx context.Context, opts CollectOptions) (CollectSummary, error) {
	st, etag, err := p.store.Load(ctx)
	if err != nil {
		return CollectSummary{}, fmt.Errorf("load state: %w", err)
	}
	if len(st.ActiveJobs) == 0 {
		return CollectSummary{Status: "idle", Message: "no active batch jobs"}, nil
	}

	jobs := append([]store.ActiveJob(nil), st.ActiveJobs...)
	var (
		listIDs map[string]string
		summary CollectSummary
	)

	for _, job := range jobs {
		status, err := p.llm.Status(ctx, job.JobID)
		if err != nil {
			return CollectSummary{}, fmt.Errorf("poll job %s: %w", job.JobID, err)
		}
		if !status.Done {
			summary.PendingJobs++
			continue
		}

		if status.State != llm.JobStateSucceeded {
			p.logger.Warn("clearing failed batch job", "job_id", job.JobID, "state", status.State, "message", status.Message)
			removeActiveJob(&st.ActiveJobs, job.JobID)
			summary.FailedJobs = append(summary.FailedJobs, job.JobID)
			if !opts.DryRun {
				etag, err = p.store.Save(ctx, st, etag)
				if err != nil {
					return CollectSummary{}, fmt.Errorf("clear failed job state: %w", err)
				}
			}
			continue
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

		if !opts.DryRun && listIDs == nil {
			listIDs, err = p.gh.EnsureLists(ctx, p.cfg.ManagedLists(), p.cfg.GitHubListsPrivate)
			if err != nil {
				return CollectSummary{}, fmt.Errorf("ensure GitHub lists: %w", err)
			}
		}

		now := p.now().UTC()
		jobApplied := 0
		jobFailed := 0
		jobStale := 0

		for _, res := range results {
			meta, ok := byName[res.ID]
			if !ok {
				jobFailed++
				continue
			}
			if res.Err != nil {
				p.logger.Warn("batch item failed", "repo", res.ID, "err", res.Err)
				jobFailed++
				continue
			}

			parsed, parseErr := classify.ParseAndValidate(res.JSON, p.cfg.AllowedLists)
			if parseErr != nil {
				p.logger.Warn("invalid classification output", "repo", res.ID, "err", parseErr)
				jobFailed++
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
					jobFailed++
					continue
				}
				if updateErr := p.gh.UpdateUserListsForItem(ctx, meta.NodeID, targetIDs); updateErr != nil {
					p.logger.Warn("failed updating GitHub lists", "repo", res.ID, "err", updateErr)
					jobFailed++
					continue
				}
			}

			if stale.Stale {
				jobStale++
			}
			jobApplied++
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

		removeActiveJob(&st.ActiveJobs, job.JobID)
		if !opts.DryRun {
			etag, err = p.store.Save(ctx, st, etag)
			if err != nil {
				return CollectSummary{}, fmt.Errorf("save collected state: %w", err)
			}
		}

		summary.CompletedJobs = append(summary.CompletedJobs, job.JobID)
		summary.Applied += jobApplied
		summary.Failed += jobFailed
		summary.Stale += jobStale
		p.logger.Info("collected batch job",
			"job_id", job.JobID,
			"applied", jobApplied,
			"failed", jobFailed,
			"stale", jobStale,
			"dry_run", opts.DryRun,
		)
	}

	switch {
	case len(summary.CompletedJobs) > 0:
		summary.Status = "applied"
	case len(summary.FailedJobs) > 0 && summary.PendingJobs == 0:
		summary.Status = "job_failed"
	default:
		summary.Status = "pending"
	}
	return summary, nil
}

func activeJobIDs(jobs []store.ActiveJob) []string {
	ids := make([]string, 0, len(jobs))
	for _, j := range jobs {
		ids = append(ids, j.JobID)
	}
	return ids
}

func removeActiveJob(jobs *[]store.ActiveJob, jobID string) {
	src := *jobs
	for i := range src {
		if src[i].JobID == jobID {
			*jobs = append(src[:i], src[i+1:]...)
			return
		}
	}
}
