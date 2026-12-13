package app

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestQuotaPersistence(t *testing.T) {
	for _, backend := range []string{"sqlite", "json"} {
		t.Run(backend, func(t *testing.T) {
			dir := t.TempDir()
			state := filepath.Join(dir, "state")
			now := time.Now()
			restore := func(limit int) *userRateLimiter {
				var store *telegramStore
				if backend == "sqlite" {
					store = openStoreForTest(t, dir)
				}
				limiter := newUserRateLimiter(true, 60, 3, limit)
				limiter.now = func() time.Time { return now }
				if err := limiter.restoreQuota(store, state); err != nil {
					t.Fatal(err)
				}
				return limiter
			}
			limiter := restore(3)
			var first time.Time
			for index := range 3 {
				var at time.Time
				if ok, _, reason := limiter.charge(7, &at); !ok {
					t.Fatal(reason)
				}
				if index == 0 {
					first = at
				}
				now = now.Add(time.Second)
			}
			if status := restore(1).Status(7); status.DailyResetIn != 24*time.Hour-time.Second || status.Available != 0 {
				t.Fatalf("incorrect recovery after limit change: %+v", status)
			}
			limiter = restore(3)
			limiter.refund(7, first)
			limiter = restore(3)
			if status := limiter.Status(7); status.DailyUsed != 2 || status.Available != 1 || status.DailyResetIn != 24*time.Hour-2*time.Second {
				t.Fatalf("incorrect persisted refund: %+v", status)
			}
			now = first.Add(24*time.Hour + time.Second)
			if status := restore(3).Status(7); status.DailyUsed != 1 || status.Available != 2 {
				t.Fatalf("incorrect rolling window: %+v", status)
			}
			now = now.Add(2 * time.Second)
			if status := restore(3).Status(7); status.DailyUsed != 0 || status.Available != 3 {
				t.Fatalf("stale limit: %+v", status)
			}
		})
	}
}

func TestQuotaMigrationAndStorageFailure(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state")
	legacy := newUserRateLimiter(true, 3600, 1, 1)
	if err := legacy.restoreQuota(nil, state); err != nil {
		t.Fatal(err)
	}
	if ok, _, reason := legacy.Allow(7); !ok {
		t.Fatal(reason)
	}
	store := openStoreForTest(t, dir)
	limiter := newUserRateLimiter(true, 3600, 1, 1)
	bot := &TelegramBot{store: store, userLimiter: limiter, stateFile: state}
	if err := bot.importQuota(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(legacy.file + legacyMigratedSuffix); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy.file, []byte(`{"7":null}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := bot.importQuota(); err != nil {
		t.Fatal("reimported a stale snapshot", err)
	}
	if err := limiter.restoreQuota(store, state); err != nil || limiter.Status(7).Available != 0 {
		t.Fatal("lost imported quota", err)
	}
	if err := newUserRateLimiter(true, 1, 1, 1).restoreQuota(nil, state); err == nil {
		t.Fatal("accepted corrupted snapshot")
	}
	if err := newUserRateLimiter(false, 1, 1, 1).restoreQuota(nil, state); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if ok, _, _ := limiter.Allow(8); ok || limiter.Status(8).Available != 1 {
		t.Fatal("failed write accepted or charged request")
	}
	limiter.Refund(7)
	if limiter.Status(7).Available != 0 {
		t.Fatal("failed refund changed in-memory balance")
	}
}

func TestTelegramStoreUpgradeFromV2(t *testing.T) {
	dir := t.TempDir()
	store := openStoreForTest(t, dir)
	if _, err := store.db.Exec(`DROP TABLE user_quota; DROP TABLE mini_subscriptions;
		INSERT INTO mini_users(owner) VALUES(71); PRAGMA user_version=2`); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	updated := openStoreForTest(t, dir)
	var owner, count int
	if err := updated.db.QueryRow(`SELECT owner,(SELECT count(*) FROM user_quota)+(SELECT count(*) FROM mini_subscriptions) FROM mini_users`).Scan(&owner, &count); err != nil || owner != 71 || count != 0 {
		t.Fatal(owner, count, err)
	}
}
