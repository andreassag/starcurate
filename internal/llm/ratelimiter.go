package llm

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/andreassag/starcurate/internal/store"
)

// RateLimiter is a pure-stdlib RPM token-bucket pacer.
type RateLimiter struct {
	mu       sync.Mutex
	rpm      int
	tokens   float64
	lastTick time.Time
}

// NewRateLimiter constructs an RPM pacer (rpm <= 0 disables pacing).
func NewRateLimiter(rpm int) *RateLimiter {
	if rpm <= 0 {
		return &RateLimiter{rpm: 0}
	}
	return &RateLimiter{
		rpm:      rpm,
		tokens:   float64(rpm),
		lastTick: time.Now(),
	}
}

// Wait blocks until one request token is available or ctx is cancelled.
func (r *RateLimiter) Wait(ctx context.Context) error {
	if r == nil || r.rpm <= 0 {
		return nil
	}
	perSecond := float64(r.rpm) / 60.0
	for {
		r.mu.Lock()
		now := time.Now()
		elapsed := now.Sub(r.lastTick).Seconds()
		r.lastTick = now
		r.tokens += elapsed * perSecond
		if r.tokens > float64(r.rpm) {
			r.tokens = float64(r.rpm)
		}
		if r.tokens >= 1.0 {
			r.tokens -= 1.0
			r.mu.Unlock()
			return nil
		}
		waitSec := (1.0 - r.tokens) / perSecond
		r.mu.Unlock()

		timer := time.NewTimer(time.Duration(waitSec * float64(time.Second)))
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// EstimateTokens estimates input token count (~4 bytes per token).
func EstimateTokens(item BatchItem) int {
	return (len(item.SystemPrompt) + len(item.UserPrompt) + 3) / 4
}

// RemainingRPD returns how many daily requests remain (math.MaxInt when rpdLimit <= 0).
func RemainingRPD(quota store.QuotaState, now time.Time, rpdLimit int) int {
	if rpdLimit <= 0 {
		return 1 << 30
	}
	today := now.UTC().Format("2006-01-02")
	used := quota.RequestsUsed
	if quota.Day != today {
		used = 0
	}
	rem := rpdLimit - used
	if rem < 0 {
		return 0
	}
	return rem
}

// ReserveRPD increments the daily UTC request counter and returns an error if rpdLimit would be exceeded.
func ReserveRPD(quota *store.QuotaState, now time.Time, rpdLimit, count int) error {
	today := now.UTC().Format("2006-01-02")
	if quota.Day != today {
		quota.Day = today
		quota.RequestsUsed = 0
	}
	if rpdLimit > 0 && quota.RequestsUsed+count > rpdLimit {
		return fmt.Errorf("daily LLM request budget exceeded (%d/%d used on %s)", quota.RequestsUsed, rpdLimit, today)
	}
	quota.RequestsUsed += count
	return nil
}

// PlanBatch returns the prefix of items that fits within maxBatchSize, maxPayloadBytes,
// tpmLimit, and remainingRPD. Always returns at least 1 item if len(items) > 0 and remainingRPD >= 1,
// unless the single item alone exceeds maxPayloadBytes.
func PlanBatch(items []BatchItem, maxBatchSize, maxPayloadBytes, tpmLimit, remainingRPD int) ([]BatchItem, error) {
	if len(items) == 0 {
		return nil, nil
	}
	if remainingRPD <= 0 {
		return nil, errors.New("daily LLM request budget exhausted")
	}
	limit := len(items)
	if maxBatchSize > 0 && maxBatchSize < limit {
		limit = maxBatchSize
	}
	if remainingRPD < limit {
		limit = remainingRPD
	}

	const jsonOverheadPerItem = 512
	var (
		totalBytes  int
		totalTokens int
		count       int
	)
	for i := range limit {
		itemBytes := len(items[i].SystemPrompt) + len(items[i].UserPrompt) + jsonOverheadPerItem
		itemTokens := EstimateTokens(items[i])
		if maxPayloadBytes > 0 && totalBytes+itemBytes > maxPayloadBytes {
			if count == 0 {
				return nil, fmt.Errorf("single item %q (%d bytes) exceeds LLM_MAX_PAYLOAD_BYTES (%d)", items[i].ID, itemBytes, maxPayloadBytes)
			}
			break
		}
		if tpmLimit > 0 && count > 0 && totalTokens+itemTokens > tpmLimit {
			break
		}
		totalBytes += itemBytes
		totalTokens += itemTokens
		count++
	}
	return items[:count], nil
}
