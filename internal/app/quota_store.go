package app

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"time"
)

func (limiter *userRateLimiter) restoreQuota(store *telegramStore, stateFile string) error {
	if !limiter.enabled {
		return nil
	}
	now := limiter.clock()
	if store != nil {
		limiter.db = store.db
		if err := limiter.loadQuotaRows(now); err != nil {
			return err
		}
	} else {
		limiter.file = stateFile + ".quota.json"
		if err := ensureNonSymlinkRegularFile(limiter.file); err != nil {
			return err
		}
		payload, err := os.ReadFile(limiter.file)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := json.Unmarshal(payload, &limiter.buckets); err != nil {
			return err
		}
	}
	if err := validateQuota(limiter.buckets); err != nil {
		return err
	}
	for _, bucket := range limiter.buckets {
		bucket.Tokens = min(limiter.burst, bucket.Tokens)
		if limiter.dailyQuota == 0 {
			bucket.Actions = nil
		}
	}
	limiter.sweepLocked(now)
	return nil
}

func validateQuota(buckets map[int64]*userBucket) error {
	if buckets == nil {
		return fmt.Errorf("invalid quota snapshot")
	}
	for owner, bucket := range buckets {
		if owner <= 0 || bucket == nil || bucket.LastRefill.IsZero() || bucket.Tokens < 0 ||
			!slices.IsSortedFunc(bucket.Actions, time.Time.Compare) {
			return fmt.Errorf("invalid quota bucket")
		}
	}
	return nil
}

func (bot *TelegramBot) importQuota() error {
	if bot.userLimiter == nil || bot.stateFile == "" {
		return nil
	}
	return bot.importLegacyFile("quota", bot.stateFile+".quota.json", func(tx *sql.Tx, path string) error {
		payload, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var buckets map[int64]*userBucket
		if err := json.Unmarshal(payload, &buckets); err != nil {
			return err
		}
		if err := validateQuota(buckets); err != nil {
			return err
		}
		for owner, bucket := range buckets {
			if err := bot.userLimiter.writeBucket(tx, owner, bucket); err != nil {
				return err
			}
		}
		return nil
	})
}

func (limiter *userRateLimiter) loadQuotaRows(now time.Time) error {
	rows, err := limiter.db.Query("SELECT owner,value FROM user_quota WHERE expires > ?", now.Unix())
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var owner int64
		var data []byte
		var bucket userBucket
		if err := rows.Scan(&owner, &data); err != nil {
			return err
		}
		if err := json.Unmarshal(data, &bucket); err != nil {
			return err
		}
		limiter.buckets[owner] = &bucket
	}
	return rows.Err()
}

type quotaWriter interface {
	Exec(string, ...any) (sql.Result, error)
}

func (limiter *userRateLimiter) writeBucket(writer quotaWriter, owner int64, next *userBucket) error {
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	lifetime := max(24*time.Hour, time.Duration(limiter.burst)*limiter.interval)
	expires := next.LastRefill.Add(lifetime).Unix() + 1
	_, err = writer.Exec(`INSERT INTO user_quota(owner,expires,value) VALUES(?,?,?)
		ON CONFLICT(owner) DO UPDATE SET expires=excluded.expires,value=excluded.value`, owner, expires, string(data))
	return err
}

func (limiter *userRateLimiter) saveBucketLocked(writer quotaWriter, owner int64, next *userBucket) error {
	if limiter.db != nil {
		return limiter.writeBucket(writer, owner, next)
	}
	if limiter.file == "" {
		return nil
	}
	snapshot := maps.Clone(limiter.buckets)
	snapshot[owner] = next
	data, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	return atomicWriteTelegramCacheFile(limiter.file, data)
}
