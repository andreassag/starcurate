package llm

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/andreassag/starcurate/internal/store"
)

func TestPlanBatchAndQuota(t *testing.T) {
	items := []BatchItem{
		{ID: "a/1", SystemPrompt: "sys", UserPrompt: strings.Repeat("x", 4000)},
		{ID: "a/2", SystemPrompt: "sys", UserPrompt: strings.Repeat("y", 4000)},
		{ID: "a/3", SystemPrompt: "sys", UserPrompt: strings.Repeat("z", 4000)},
	}

	chunk, err := PlanBatch(items, 2, 100000, 1500, 10)
	if err != nil {
		t.Fatalf("PlanBatch failed: %v", err)
	}
	if len(chunk) != 1 {
		t.Fatalf("expected 1 item bounded by TPM, got %d", len(chunk))
	}

	chunk, err = PlanBatch(items, 2, 100000, 0, 10)
	if err != nil || len(chunk) != 2 {
		t.Fatalf("expected 2 items bounded by maxBatchSize, got %d err=%v", len(chunk), err)
	}

	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	q := store.QuotaState{Day: "2026-12-27", RequestsUsed: 99}
	if rem := RemainingRPD(q, now, 10); rem != 10 {
		t.Fatalf("expected rollover to 10 remaining, got %d", rem)
	}
	if err := ReserveRPD(&q, now, 10, 6); err != nil {
		t.Fatalf("ReserveRPD failed: %v", err)
	}
	if err := ReserveRPD(&q, now, 10, 5); err == nil {
		t.Fatal("expected RPD budget exceeded error")
	}

	rl := NewRateLimiter(6000)
	if err := rl.Wait(context.Background()); err != nil {
		t.Fatalf("RateLimiter.Wait failed: %v", err)
	}
}
