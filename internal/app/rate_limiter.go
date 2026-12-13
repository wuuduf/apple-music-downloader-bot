package app

import (
	"database/sql"
	"fmt"
	"slices"
	"sync"
	"time"
)

// userRateLimiter provides per-user flood protection and a rolling daily quota
// for expensive (download / asset-export) actions. It is safe for concurrent
// use. Admins are expected to be filtered out by the caller before Allow is
// invoked.
//
// Two independent gates are enforced:
//  1. A token bucket (capacity = burst, one token refilled every interval)
//     that smooths bursts of requests from a single user.
//  2. A rolling 24h quota that caps the total number of accepted actions per
//     user per day (0 disables the quota).
type userRateLimiter struct {
	enabled    bool
	interval   time.Duration // sustained spacing between actions
	burst      float64       // token bucket capacity
	dailyQuota int           // max accepted actions per rolling 24h (0 = unlimited)

	now func() time.Time // injectable clock for tests

	mu      sync.Mutex
	buckets map[int64]*userBucket
	db      *sql.DB
	file    string

	// lastSweep guards periodic pruning of idle buckets so the map does not
	// grow without bound for one-off users.
	lastSweep time.Time
}

type userBucket struct {
	Tokens     float64     `json:"tokens"`
	LastRefill time.Time   `json:"lastRefill"`
	Actions    []time.Time `json:"actions,omitempty"`
}

func (bucket *userBucket) expire(now time.Time) {
	for len(bucket.Actions) > 0 && now.Sub(bucket.Actions[0]) >= 24*time.Hour {
		bucket.Actions = bucket.Actions[1:]
	}
}

func newUserRateLimiter(enabled bool, intervalSec, burst, dailyQuota int) *userRateLimiter {
	interval := time.Duration(intervalSec) * time.Second
	if interval <= 0 {
		interval = 5 * time.Second
	}
	if burst <= 0 {
		burst = 3
	}
	if dailyQuota < 0 {
		dailyQuota = 0
	}
	return &userRateLimiter{
		enabled:    enabled,
		interval:   interval,
		burst:      float64(burst),
		dailyQuota: dailyQuota,
		now:        time.Now,
		buckets:    make(map[int64]*userBucket),
	}
}

func (l *userRateLimiter) clock() time.Time {
	if l.now != nil {
		return l.now()
	}
	return time.Now()
}

// Allow reports whether an action from userID may proceed. When denied it
// returns a retryAfter hint and a short human-readable reason.
func (l *userRateLimiter) Allow(userID int64) (ok bool, retryAfter time.Duration, reason string) {
	return l.charge(userID, nil)
}

func (l *userRateLimiter) charge(userID int64, chargedAt *time.Time) (ok bool, retryAfter time.Duration, reason string) {
	if l == nil || !l.enabled {
		return true, 0, ""
	}
	// userID <= 0 means the caller could not identify a user (e.g. channel
	// posts). Do not rate-limit what we cannot attribute.
	if userID <= 0 {
		return true, 0, ""
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	next, wait, denial := l.nextChargeLocked(userID)
	if next == nil {
		return false, wait, denial
	}
	if err := l.saveBucketLocked(l.db, userID, next); err != nil {
		logErrorf("quota charge failed: %v", err)
		return false, 5 * time.Second, "quota storage unavailable"
	}
	l.buckets[userID] = next
	if chargedAt != nil {
		*chargedAt = next.LastRefill
	}
	return true, 0, ""
}

func (limiter *userRateLimiter) nextChargeLocked(userID int64) (*userBucket, time.Duration, string) {
	now := limiter.clock()
	limiter.sweepLocked(now)
	bucket := userBucket{Tokens: limiter.burst, LastRefill: now}
	if current := limiter.buckets[userID]; current != nil {
		bucket.Tokens = min(limiter.burst, limiter.projectedTokens(current, now))
		bucket.Actions = current.Actions
	}
	bucket.expire(now)
	if limiter.dailyQuota > 0 && len(bucket.Actions) >= limiter.dailyQuota {
		wait := 24*time.Hour - now.Sub(bucket.Actions[len(bucket.Actions)-limiter.dailyQuota])
		return nil, wait, fmt.Sprintf("daily limit reached (%d/day)", limiter.dailyQuota)
	}
	if bucket.Tokens < 1 {
		wait := time.Duration((1 - bucket.Tokens) * float64(limiter.interval))
		return nil, wait, "too many requests, please slow down"
	}
	bucket.Tokens--
	if limiter.dailyQuota > 0 {
		bucket.Actions = append(bucket.Actions, now)
	}
	return &bucket, 0, ""
}

// sweepLocked drops idle buckets to bound memory. Caller must hold l.mu.
func (l *userRateLimiter) sweepLocked(now time.Time) {
	if now.Sub(l.lastSweep) < time.Hour {
		return
	}
	l.lastSweep = now
	for id, bucket := range l.buckets {
		// A bucket is idle if it would be fully refilled by now and its daily
		// window has expired; such an entry carries no state worth keeping.
		// Tokens are only refilled lazily in Allow, so project the refill here
		// instead of reading the stale stored value.
		bucket.expire(now)
		if l.projectedTokens(bucket, now) >= l.burst && len(bucket.Actions) == 0 {
			delete(l.buckets, id)
		}
	}
	if l.db != nil {
		if _, err := l.db.Exec("DELETE FROM user_quota WHERE expires <= ?", now.Unix()); err != nil {
			logErrorf("quota cleanup failed: %v", err)
		}
	}
}

func (l *userRateLimiter) projectedTokens(bucket *userBucket, now time.Time) float64 {
	tokens := bucket.Tokens
	if elapsed := now.Sub(bucket.LastRefill); elapsed > 0 && l.interval > 0 {
		tokens += float64(elapsed) / float64(l.interval)
	}
	return tokens
}

// Refund gives back one previously accepted action, e.g. when the task it
// started was rejected because the queue was full. It never raises the
// bucket above its capacity or the daily count below zero.
func (l *userRateLimiter) Refund(userID int64) {
	l.refund(userID, time.Time{})
}

func (l *userRateLimiter) refund(userID int64, chargedAt time.Time) {
	if l == nil || !l.enabled || userID <= 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	current := l.buckets[userID]
	if current == nil {
		return
	}
	bucket := *current
	if l.dailyQuota > 0 {
		bucket.expire(l.clock())
		index := len(bucket.Actions) - 1
		if !chargedAt.IsZero() {
			index = slices.IndexFunc(bucket.Actions, chargedAt.Equal)
		}
		if index < 0 {
			return
		}
		bucket.Actions = slices.Delete(slices.Clone(bucket.Actions), index, index+1)
	}
	bucket.Tokens = min(l.burst, bucket.Tokens+1)
	if err := l.saveBucketLocked(l.db, userID, &bucket); err != nil {
		logErrorf("quota refund failed: %v", err)
		return
	}
	l.buckets[userID] = &bucket
}

// userRateLimitStatus is a read-only view of a user's limiter state.
type userRateLimitStatus struct {
	Enabled      bool
	Burst        int
	Available    int           // actions that may be fired right now
	NextIn       time.Duration // time until the next action refills (0 when full)
	Interval     time.Duration
	DailyQuota   int // 0 = unlimited
	DailyUsed    int
	DailyResetIn time.Duration
}

// Status reports a user's current allowance without consuming anything.
func (l *userRateLimiter) Status(userID int64) userRateLimitStatus {
	if l == nil || !l.enabled {
		return userRateLimitStatus{}
	}
	now := l.clock()
	status := userRateLimitStatus{
		Enabled:    true,
		Burst:      int(l.burst),
		Interval:   l.interval,
		DailyQuota: l.dailyQuota,
		Available:  int(l.burst),
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	bucket := l.buckets[userID]
	if bucket == nil {
		if l.dailyQuota > 0 {
			status.Available = min(status.Available, l.dailyQuota)
		}
		return status
	}
	tokens := l.projectedTokens(bucket, now)
	if tokens > l.burst {
		tokens = l.burst
	}
	status.Available = int(tokens)
	if tokens < l.burst {
		frac := tokens - float64(int(tokens))
		status.NextIn = time.Duration((1 - frac) * float64(l.interval))
	}
	bucket.expire(now)
	if len(bucket.Actions) > 0 {
		status.DailyUsed = len(bucket.Actions)
		status.DailyResetIn = 24*time.Hour - now.Sub(bucket.Actions[max(0, status.DailyUsed-l.dailyQuota)])
	}
	if l.dailyQuota > 0 {
		status.Available = min(status.Available, max(0, l.dailyQuota-status.DailyUsed))
	}
	return status
}
