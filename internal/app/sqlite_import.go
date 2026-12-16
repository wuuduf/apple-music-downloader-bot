package app

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const legacyMigratedSuffix = ".migrated"

// importLegacyJSONIntoStore copies the legacy JSON cache, runtime state and
// download history into the SQLite store the first time it is used. Each file
// is imported in its own transaction together with a meta marker, so a crash
// mid-import is retried on the next start without duplicating rows. Imported
// files are renamed with a ".migrated" suffix and kept as a backup; renaming
// them back and setting telegram-storage-backend: json restores the old mode.
func (b *TelegramBot) importLegacyJSONIntoStore(historyFile string, historyCap int) error {
	if err := b.importQuota(); err != nil {
		return err
	}
	if err := b.importLegacyFile("state", b.stateFile, func(tx *sql.Tx, path string) error {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		state, err := decodeRuntimeState(data)
		if err != nil {
			return err
		}
		for chatID, scores := range state.GuessScores {
			for userID, score := range scores {
				if _, err := tx.Exec(guessScoreSQL, chatID, userID, score.Name, score.Points, score.BestMS); err != nil {
					return err
				}
			}
		}
		return saveRuntimeStateTx(tx, data)
	}); err != nil {
		return err
	}
	if err := b.importLegacyFile("cache", b.cacheFile, func(tx *sql.Tx, path string) error {
		audio, docs, videos, _, ok := b.readLegacyCacheFile(path)
		if !ok {
			return fmt.Errorf("unreadable cache file")
		}
		return applyCacheChangesTx(tx, fullCacheChanges(audio, docs, videos))
	}); err != nil {
		b.logLegacyImport("telegram sqlite: cache import failed: %v", err)
	}
	if err := b.importLegacyFile("history", historyFile, func(tx *sql.Tx, path string) error {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var parsed downloadHistoryFile
		if err := json.Unmarshal(data, &parsed); err != nil {
			return err
		}
		for chatID, entries := range parsed.ByChat {
			if len(entries) > historyCap {
				entries = entries[len(entries)-historyCap:]
			}
			for _, entry := range entries {
				if err := appendHistoryTx(tx, chatID, entry, 0); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		b.logLegacyImport("telegram sqlite: history import failed: %v", err)
	}
	return nil
}

// importLegacyFile runs one import unless it already happened. A missing
// file is recorded as imported so a later stray copy is never merged over
// live data.
func (b *TelegramBot) importLegacyFile(name string, path string, load func(tx *sql.Tx, path string) error) error {
	metaKey := "legacy_import:" + name
	if _, done, err := b.store.getMeta(metaKey); err != nil || done {
		return err
	}
	path = strings.TrimSpace(path)
	exists := false
	if path != "" {
		path = filepath.Clean(path)
		info, err := os.Lstat(path)
		if err == nil {
			if !info.Mode().IsRegular() {
				return fmt.Errorf("%s is not a regular file", path)
			}
			exists = true
		} else if !os.IsNotExist(err) {
			return err
		}
	}

	tx, err := b.store.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	marker := "absent"
	if exists {
		if err := load(tx, path); err != nil {
			return fmt.Errorf("keeping %s: %w", path, err)
		}
		marker = path
	}
	if err := setMetaTx(tx, metaKey, marker); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if !exists {
		return nil
	}
	fmt.Printf("telegram sqlite: imported %s from %s\n", name, path)
	if err := os.Rename(path, path+legacyMigratedSuffix); err != nil {
		b.logLegacyImport("telegram sqlite: imported %s but could not rename %s: %v", name, path, err)
	}
	return nil
}

func (b *TelegramBot) logLegacyImport(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	fmt.Println(msg)
	appendRuntimeErrorLog(msg)
}

// openStore opens the SQLite backend when configured and imports legacy JSON
// files into it.
func (b *TelegramBot) openStore(historyFile string) {
	if b == nil || telegramStorageBackend() != storageBackendSQLite {
		return
	}
	dbFile := resolveTelegramDBFile(b.cacheFile)
	store, err := openTelegramStore(dbFile)
	if err != nil {
		b.logLegacyImport("telegram sqlite: opening %s failed: %v", dbFile, err)
		return
	}
	b.store = store
	fmt.Printf("Telegram storage: sqlite (%s)\n", dbFile)
	historyCap := Config.TelegramHistoryPerChatLimit
	if historyCap <= 0 {
		historyCap = defaultHistoryPerChatLimit
	}
	if historyCap > maxHistoryPerChatLimit {
		historyCap = maxHistoryPerChatLimit
	}
	if err := b.importLegacyJSONIntoStore(historyFile, historyCap); err != nil {
		b.logLegacyImport("telegram sqlite: runtime state import failed: %v", err)
		b.closeStore()
		b.store = nil
	}
}

func (b *TelegramBot) closeStore() {
	if b == nil || b.store == nil {
		return
	}
	if err := b.store.Close(); err != nil {
		b.logLegacyImport("telegram sqlite: closing %s failed: %v", b.store.path, err)
	}
}
