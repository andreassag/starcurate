package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"text/tabwriter"
	"time"

	"github.com/andreassag/starcurate/internal/config"
	"github.com/andreassag/starcurate/internal/github"
	"github.com/andreassag/starcurate/internal/llm"
	"github.com/andreassag/starcurate/internal/pipeline"
	"github.com/andreassag/starcurate/internal/store"
)

func main() {
	var (
		envFile      = flag.String("env-file", "", "Optional path to a .env file")
		doSubmit     = flag.Bool("submit", false, "Submit a batch job for unclassified starred repositories")
		doCollect    = flag.Bool("collect", false, "Poll and collect results for an active batch job")
		wait         = flag.Bool("wait", false, "Poll until the batch job finishes")
		pollInterval = flag.Duration("poll-interval", 30*time.Second, "Polling interval when --wait is enabled")
		dryRun       = flag.Bool("dry-run", false, "Preview without mutating GitHub Lists or state")
		limit        = flag.Int("limit", 0, "Maximum repositories to submit in this run (0 = up to concurrent batch limit)")
		reclassify   = flag.Bool("reclassify", false, "Ignore persisted catalog watermark and reclassify all stars")
		inspectState = flag.Bool("inspect-state", false, "Print summary of persisted state JSON and exit")
	)
	flag.Parse()

	if *envFile != "" {
		if err := config.LoadDotEnv(*envFile); err != nil {
			fatal(err)
		}
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	cfg, err := config.LoadFromEnv(config.DefaultStateBackendCLI)
	if err != nil {
		fatal(err)
	}

	var st store.Store
	if cfg.StateBackend == "s3" {
		st = store.NewS3Store(store.S3Config{
			Endpoint:  cfg.S3Endpoint,
			Region:    cfg.S3Region,
			Bucket:    cfg.S3Bucket,
			Key:       cfg.S3Key,
			AccessKey: cfg.S3AccessKey,
			SecretKey: cfg.S3SecretKey,
			PathStyle: cfg.S3PathStyle,
		})
	} else {
		st = store.NewFileStore(cfg.StateFile)
	}

	ctx := context.Background()
	if *inspectState {
		state, etag, loadErr := st.Load(ctx)
		if loadErr != nil {
			fatal(loadErr)
		}
		staleCount := 0
		for _, r := range state.Repos {
			if r.Stale {
				staleCount++
			}
		}
		out := map[string]any{
			"backend":           cfg.StateBackend,
			"etag":              etag,
			"repos_total":       len(state.Repos),
			"repos_stale":       staleCount,
			"last_starred_at":   state.LastStarredAt,
			"active_jobs_count": len(state.ActiveJobs),
			"enqueued_tokens":   state.EnqueuedTokens(),
			"active_jobs":       state.ActiveJobs,
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(out)
		return
	}

	if !*doSubmit && !*doCollect {
		flag.Usage()
		os.Exit(2)
	}

	provider, err := llm.NewBatchProvider(llm.ProviderConfig{
		APIKey:          cfg.LLMAPIKey,
		Model:           cfg.LLMModel,
		MaxPayloadBytes: config.MaxPayloadBytes,
	})
	if err != nil {
		fatal(err)
	}

	gh := github.NewClient("", cfg.GitHubToken, nil)
	runner := pipeline.New(cfg, gh, st, provider, logger)

	if *doSubmit {
		sub, err := runner.Submit(ctx, pipeline.SubmitOptions{
			Limit:      *limit,
			Reclassify: *reclassify,
			DryRun:     *dryRun,
		})
		if err != nil {
			fatal(err)
		}
		fmt.Printf("submit status=%s provider=%s model=%s batches=%d submitted=%d enqueued_tokens=%d job_ids=%v %s\n",
			sub.Status, sub.Provider, sub.Model, sub.Batches, sub.Submitted, sub.EnqueuedTokens, sub.JobIDs, sub.Message)
		if *dryRun || !*wait || sub.Status == "no_new_repos" {
			return
		}
	}

	if *doCollect || *wait {
		for {
			col, err := runner.Collect(ctx, pipeline.CollectOptions{DryRun: *dryRun})
			if err != nil {
				fatal(err)
			}
			fmt.Printf("collect status=%s completed_jobs=%v failed_jobs=%v pending_jobs=%d applied=%d failed=%d stale=%d %s\n",
				col.Status, col.CompletedJobs, col.FailedJobs, col.PendingJobs, col.Applied, col.Failed, col.Stale, col.Message)
			if len(col.Entries) > 0 {
				printTable(col.Entries)
			}
			if col.PendingJobs == 0 || !*wait {
				break
			}
			time.Sleep(*pollInterval)
		}
	}
}

func printTable(entries []pipeline.AppliedEntry) {
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "REPO\tSTALE\tLISTS\tSUMMARY")
	for _, e := range entries {
		staleStr := ""
		if e.Stale {
			staleStr = e.StaleReason
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%v\t%s\n", e.FullName, staleStr, e.Lists, e.Summary)
	}
	_ = tw.Flush()
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "error: %v\n", err)
	os.Exit(1)
}
