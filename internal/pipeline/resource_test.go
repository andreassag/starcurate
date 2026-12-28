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
// and 128 MB Scaleway container ceiling across a realistic 150-repository batch cycle.
func TestResourceBudget150Repos(t *testing.T) {
	prevLimit := debug.SetMemoryLimit(96 << 20)
	defer debug.SetMemoryLimit(prevLimit)

	const nRepos = 150
	readme := strings.Repeat("x", 6144)
	repos := make([]github.Repo, nRepos)
	results := make([]llm.BatchResult, nRepos)
	for i := range nRepos {
		name := fmt.Sprintf("org/repo-%03d", i)
		repos[i] = github.Repo{
			NodeID:    fmt.Sprintf("R_%03d", i),
			FullName:  name,
			StarredAt: time.Now().UTC(),
			PushedAt:  time.Now().UTC(),
			README:    readme,
		}
		results[i] = llm.BatchResult{
			ID:   name,
			JSON: `{"lists":["Containers & Infra"],"tags":["containers"],"summary":"Test container tool."}`,
		}
	}

	cfg := &config.Config{
		AllowedLists:       []config.ListSpec{{Name: "Containers & Infra"}},
		StaleListName:      "Archived / Stale",
		StaleAfterDays:     730,
		LLMMaxBatchSize:    nRepos,
		LLMMaxPayloadBytes: 16 << 20,
		LLMRPD:             1000,
		ReadmeMaxBytes:     6144,
		FetchConcurrency:   2,
	}
	st := store.NewFileStore(filepath.Join(t.TempDir(), "state.json"))
	gh := &fakeGH{repos: repos, updated: make(map[string][]string, nRepos)}
	prov := &fakeLLM{jobID: "job_res", status: llm.JobStatus{State: llm.JobStateSucceeded, Done: true}, results: results}

	p := New(cfg, gh, st, prov, nil)
	ctx := context.Background()

	if _, err := p.Submit(ctx, SubmitOptions{}); err != nil {
		t.Fatalf("Submit failed: %v", err)
	}
	col, err := p.Collect(ctx, CollectOptions{})
	if err != nil || col.Applied != nRepos {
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
