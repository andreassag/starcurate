package llm

import "fmt"

// PlannedBatch holds a chunk of batch items and its estimated input token count.
type PlannedBatch struct {
	Items           []BatchItem
	EstimatedTokens int
}

// PlanOptions configures multi-batch packing limits.
type PlanOptions struct {
	MaxBatches        int
	MaxBatchSize      int
	MaxPayloadBytes   int
	MaxEnqueuedTokens int
	EnqueuedTokens    int
}

// EstimateTokens estimates input token count (~4 bytes per token).
func EstimateTokens(item BatchItem) int {
	return (len(item.SystemPrompt) + len(item.UserPrompt) + 3) / 4
}

// PlanBatches chunks items into up to MaxBatches batches constrained by MaxBatchSize,
// MaxPayloadBytes, and the remaining enqueued token budget (MaxEnqueuedTokens - EnqueuedTokens).
// MaxEnqueuedTokens <= 0 disables the enqueued token limit.
func PlanBatches(items []BatchItem, opts PlanOptions) ([]PlannedBatch, error) {
	if len(items) == 0 || opts.MaxBatches <= 0 {
		return nil, nil
	}

	remainingTokens := 0
	if opts.MaxEnqueuedTokens > 0 {
		remainingTokens = opts.MaxEnqueuedTokens - opts.EnqueuedTokens
		if remainingTokens <= 0 {
			return nil, nil
		}
	}

	const jsonOverheadPerItem = 512
	var (
		batches            []PlannedBatch
		cur                PlannedBatch
		curBytes           int
		totalPlannedTokens int
	)

	flush := func() {
		if len(cur.Items) == 0 {
			return
		}
		batches = append(batches, cur)
		cur = PlannedBatch{}
		curBytes = 0
	}

	for _, it := range items {
		itemBytes := len(it.SystemPrompt) + len(it.UserPrompt) + jsonOverheadPerItem
		itemTokens := EstimateTokens(it)

		if opts.MaxPayloadBytes > 0 && itemBytes > opts.MaxPayloadBytes {
			return nil, fmt.Errorf("single item %q (%d bytes) exceeds max payload bytes (%d)", it.ID, itemBytes, opts.MaxPayloadBytes)
		}
		if opts.MaxEnqueuedTokens > 0 && itemTokens > opts.MaxEnqueuedTokens {
			return nil, fmt.Errorf("single item %q (%d est. tokens) exceeds LLM_BATCH_ENQUEUED_TOKENS (%d)", it.ID, itemTokens, opts.MaxEnqueuedTokens)
		}
		if opts.MaxEnqueuedTokens > 0 && totalPlannedTokens+itemTokens > remainingTokens {
			break
		}

		exceedsSize := opts.MaxBatchSize > 0 && len(cur.Items) >= opts.MaxBatchSize
		exceedsBytes := opts.MaxPayloadBytes > 0 && len(cur.Items) > 0 && curBytes+itemBytes > opts.MaxPayloadBytes
		if exceedsSize || exceedsBytes {
			flush()
			if len(batches) >= opts.MaxBatches {
				break
			}
		}

		cur.Items = append(cur.Items, it)
		cur.EstimatedTokens += itemTokens
		curBytes += itemBytes
		totalPlannedTokens += itemTokens
	}
	flush()

	return batches, nil
}
