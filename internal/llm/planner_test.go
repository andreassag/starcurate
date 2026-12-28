package llm

import (
	"strings"
	"testing"
)

func TestPlanBatches(t *testing.T) {
	items := []BatchItem{
		{ID: "a/1", SystemPrompt: "sys", UserPrompt: strings.Repeat("x", 4000)},
		{ID: "a/2", SystemPrompt: "sys", UserPrompt: strings.Repeat("y", 4000)},
		{ID: "a/3", SystemPrompt: "sys", UserPrompt: strings.Repeat("z", 4000)},
		{ID: "a/4", SystemPrompt: "sys", UserPrompt: strings.Repeat("w", 4000)},
	}

	// Split into 2 batches of 2 by MaxBatchSize.
	batches, err := PlanBatches(items, PlanOptions{MaxBatches: 5, MaxBatchSize: 2, MaxPayloadBytes: 100000})
	if err != nil {
		t.Fatalf("PlanBatches failed: %v", err)
	}
	if len(batches) != 2 || len(batches[0].Items) != 2 || len(batches[1].Items) != 2 {
		t.Fatalf("expected 2x2 batches, got %+v", batches)
	}

	// Cap by MaxBatches.
	batches, err = PlanBatches(items, PlanOptions{MaxBatches: 1, MaxBatchSize: 2, MaxPayloadBytes: 100000})
	if err != nil || len(batches) != 1 || len(batches[0].Items) != 2 {
		t.Fatalf("expected 1 batch of 2, got %+v err=%v", batches, err)
	}

	// Split by MaxPayloadBytes.
	batches, err = PlanBatches(items[:3], PlanOptions{MaxBatches: 5, MaxBatchSize: 10, MaxPayloadBytes: 5000})
	if err != nil || len(batches) != 3 {
		t.Fatalf("expected 3 payload-bounded batches, got %d err=%v", len(batches), err)
	}

	// Bound by remaining enqueued tokens (each item ~1001 est. tokens).
	batches, err = PlanBatches(items, PlanOptions{
		MaxBatches:        5,
		MaxBatchSize:      10,
		MaxPayloadBytes:   100000,
		MaxEnqueuedTokens: 3000,
		EnqueuedTokens:    500, // 2500 remaining -> fits 2 items
	})
	if err != nil || len(batches) != 1 || len(batches[0].Items) != 2 {
		t.Fatalf("expected 2 items within token budget, got %+v err=%v", batches, err)
	}

	// Zero remaining tokens returns empty slice without error.
	batches, err = PlanBatches(items, PlanOptions{MaxBatches: 5, MaxBatchSize: 10, MaxEnqueuedTokens: 1000, EnqueuedTokens: 1000})
	if err != nil || len(batches) != 0 {
		t.Fatalf("expected 0 batches when token budget exhausted, got %+v err=%v", batches, err)
	}

	// Single item exceeding MaxPayloadBytes errors.
	if _, err := PlanBatches(items[:1], PlanOptions{MaxBatches: 1, MaxBatchSize: 1, MaxPayloadBytes: 100}); err == nil {
		t.Fatal("expected payload limit error for oversized item")
	}

	// Single item exceeding MaxEnqueuedTokens errors.
	if _, err := PlanBatches(items[:1], PlanOptions{MaxBatches: 1, MaxBatchSize: 1, MaxEnqueuedTokens: 100}); err == nil {
		t.Fatal("expected enqueued token limit error for oversized item")
	}
}
