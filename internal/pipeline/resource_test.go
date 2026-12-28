package pipeline

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/andreassag/starcurate/internal/config"
	"github.com/andreassag/starcurate/internal/github"
	"github.com/andreassag/starcurate/internal/llm"
	"github.com/andreassag/starcurate/internal/store"
)

// TestResourceBudget150Repos verifies memory stays comfortably under the 96 MiB GOMEMLIMIT
// and 128 MB Scaleway container ceiling across a realistic 150-repository wave (3 batches of 50).
func TestResourceBudget150Repos(t *testing.T) {
	prevLimit := debug.SetMemoryLimit(96 << 20)
	defer debug.SetMemoryLimit(prevLimit)

	const nRepos = 150
	readme := strings.Repeat("x", config.ReadmeMaxBytes)
	repos := make([]github.Repo, nRepos)
	for i := range nRepos {
		repos[i] = github.Repo{
			NodeID:    fmt.Sprintf("R_%03d", i),
			FullName:  fmt.Sprintf("org/repo-%03d", i),
			StarredAt: time.Now().UTC(),
			PushedAt:  time.Now().UTC(),
			README:    readme,
		}
	}

	cfg := &config.Config{
		AllowedLists:               []config.ListSpec{{Name: "Containers & Infra"}},
		StaleListName:              "Archived / Stale",
		StaleAfterDays:             730,
		LLMConcurrentBatchRequests: 5,
		LLMBatchEnqueuedTokens:     3000000,
	}
	st := store.NewFileStore(filepath.Join(t.TempDir(), "state.json"))
	gh := &fakeGH{repos: repos, updated: make(map[string][]string, nRepos)}
	prov := &fakeLLM{
		statuses: make(map[string]llm.JobStatus),
		results:  make(map[string][]llm.BatchResult),
	}

	p := New(cfg, gh, st, prov, nil)
	ctx := context.Background()

	sub, err := p.Submit(ctx, SubmitOptions{})
	if err != nil || sub.Batches != 3 || sub.Submitted != nRepos {
		t.Fatalf("Submit failed: %+v err=%v", sub, err)
	}
	for i, jobID := range sub.JobIDs {
		prov.statuses[jobID] = llm.JobStatus{State: llm.JobStateSucceeded, Done: true}
		start := i * config.MaxBatchSize
		end := min(start+config.MaxBatchSize, nRepos)
		batchRes := make([]llm.BatchResult, 0, end-start)
		for j := start; j < end; j++ {
			batchRes = append(batchRes, llm.BatchResult{
				ID:   repos[j].FullName,
				JSON: `{"lists":["Containers & Infra"],"tags":["containers"],"summary":"Test container tool."}`,
			})
		}
		prov.results[jobID] = batchRes
	}

	col, err := p.Collect(ctx, CollectOptions{})
	if err != nil || col.Applied != nRepos || len(col.CompletedJobs) != 3 {
		t.Fatalf("Collect failed: %+v err=%v", col, err)
	}

	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	heapInuseMiB := float64(ms.HeapInuse) / (1024 * 1024)
	t.Logf("150-repo cycle: HeapInuse=%.2f MiB, HeapAlloc=%.2f MiB, TotalAlloc=%.2f MiB",
		heapInuseMiB,
		float64(ms.HeapAlloc)/(1024*1024),
		float64(ms.TotalAlloc)/(1024*1024),
	)
	if ms.HeapInuse > 64<<20 {
		t.Fatalf("HeapInuse %.2f MiB exceeds 64 MiB safety budget", heapInuseMiB)
	}

	if vmHWM, ok := readVmHWMKiB(); ok {
		mib := float64(vmHWM) / 1024.0
		t.Logf("Peak RSS (VmHWM)=%.2f MiB", mib)
		if mib > 110.0 {
			t.Fatalf("Peak RSS %.2f MiB exceeds 110 MiB budget (128 MB container ceiling)", mib)
		}
	}
}

func readVmHWMKiB() (int64, bool) {
	data, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "VmHWM:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				v, err := strconv.ParseInt(fields[1], 10, 64)
				return v, err == nil
			}
		}
	}
	return 0, false
}
