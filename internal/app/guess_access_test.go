package app

import (
	"fmt"
	"maps"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wuuduf/applemusic-telegram-bot/utils/structs"
	"gopkg.in/yaml.v2"
)

func TestGuessAccessScopesAndGlobalPermissions(t *testing.T) {
	withConfigForTest(t, func() { Config.TelegramGuessEnabled = nil })
	private := Chat{ID: 12, Type: "private"}
	group := Chat{ID: -1001234567890, Type: "supergroup"}
	bot := &TelegramBot{adminUsers: map[int64]bool{99: true}}
	if bot.canGuess(private, 12) || bot.canGuess(group, 12) || bot.canGuess(group, 99) || bot.canGuess(Chat{ID: 99, Type: "private"}, 99) {
		t.Fatal("unconfigured game access must be closed even for admins")
	}
	var cfg structs.ConfigSet
	err := yaml.Unmarshal([]byte(`telegram-guess-private-user-ids: [12, 12, 0, -22]
telegram-guess-group-chat-ids: [-1001234567890, -23, 0, 13]
`), &cfg)
	if err != nil {
		t.Fatal(err)
	}
	bot.guess.access = newGuessAccess(cfg)
	for _, tc := range []struct {
		chat    Chat
		user    int64
		allowed bool
	}{
		{private, 12, true},
		{Chat{ID: 13, Type: "private"}, 13, false},
		{group, 13, true},
		{Chat{ID: -23, Type: "group"}, 14, true},
		{Chat{ID: -22, Type: "group"}, 12, false},
		{Chat{ID: -23, Type: "channel"}, 12, false},
		{Chat{ID: -23}, 12, false},
		{Chat{ID: -23, Type: "private"}, 12, false},
		{Chat{ID: 12, Type: "group"}, 12, false},
		{group, 0, false},
	} {
		if bot.canGuess(tc.chat, tc.user) != tc.allowed {
			t.Errorf("unexpected permission: %+v", tc)
		}
	}
	bot.userWhitelistEnabled = true
	bot.userWhitelist = map[int64]bool{12: true}
	if bot.canGuess(group, 13) || !bot.canGuess(group, 12) {
		t.Fatal("game bypassed the global user allowlist")
	}
	bot.userBlacklist = map[int64]bool{12: true}
	if bot.canGuess(private, 12) || bot.canGuess(group, 12) {
		t.Fatal("game allowed a blocked user")
	}
	bot.allowedChats = map[int64]bool{12: true}
	if bot.canGuess(group, 99) {
		t.Fatal("admin bypassed global chat permissions")
	}
	bot = &TelegramBot{}
	for _, openPrivate := range []bool{true, false} {
		bot.guess.access = newGuessAccess(structs.ConfigSet{
			TelegramGuessPrivateWhitelistEnabled: boolPtr(!openPrivate),
			TelegramGuessGroupWhitelistEnabled:   boolPtr(openPrivate),
		})
		if bot.canGuess(private, 12) != openPrivate || bot.canGuess(group, 12) == openPrivate || bot.canGuess(Chat{ID: -23, Type: "channel"}, 12) {
			t.Fatal("the two switches must be independent")
		}
	}
}

func TestGuessAccessStorage(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			dir := t.TempDir()
			create := func() *TelegramBot {
				bot := &TelegramBot{stateFile: filepath.Join(dir, "state.json")}
				bot.guess.access = newGuessAccess(structs.ConfigSet{TelegramGuessPrivateUserIDs: []int64{51}})
				if backend == "sqlite" {
					bot.store = openStoreForTest(t, dir)
				}
				return bot
			}
			bot := create()
			if err := bot.setGuessAccess(51, false); err != nil {
				t.Fatal(err)
			}
			if err := bot.setGuessAccess(-100000000002, true); err != nil {
				t.Fatal(err)
			}
			if bot.store != nil {
				if err := bot.store.Close(); err != nil {
					t.Fatal(err)
				}
			}
			restarted := create()
			state, err := restarted.readRuntimeState()
			if err != nil || state == nil {
				t.Fatal("failed to load guess access", err)
			}
			restarted.applyRuntimeState(state)
			if restarted.guess.access.allows(51) || !restarted.guess.access.allows(-100000000002) {
				t.Fatal("lost allow or revoke on restart")
			}
			for _, id := range []int64{51, -100000000002} {
				if err := restarted.setGuessAccess(id, id > 0); err != nil {
					t.Fatal(err)
				}
			}
			state, err = restarted.readRuntimeState()
			if err != nil || state == nil || len(state.GuessAccessOverrides) != 0 {
				t.Fatal("stale overrides masked the config", err)
			}
		})
	}
}

func TestGuessAccessConfirmUpdatedConfig(t *testing.T) {
	bot := &TelegramBot{stateFile: filepath.Join(t.TempDir(), "state.json")}
	bot.guess.access = newGuessAccess(structs.ConfigSet{TelegramGuessPrivateUserIDs: []int64{51}})
	bot.applyRuntimeState(&telegramPersistedState{GuessAccessOverrides: map[int64]bool{51: true, -82: false}})
	if err := bot.setGuessAccess(51, true); err != nil {
		t.Fatal(err)
	}
	if err := bot.setGuessAccess(-82, false); err != nil {
		t.Fatal(err)
	}
	state, err := bot.readRuntimeState()
	if err != nil || state == nil || len(state.GuessAccessOverrides) != 0 {
		t.Fatal("confirming the updated config left stale permissions", err)
	}
}

func TestGuessAccessChecksEachReply(t *testing.T) {
	withConfigForTest(t, func() { Config.TelegramGuessEnabled = nil })
	bot, game, round := newGuessRoundForTest()
	defer game.revoke()
	bot.guess.access = newGuessAccess(structs.ConfigSet{TelegramGuessPrivateUserIDs: []int64{1}})
	if !bot.handleGuessReply(guessReplyForTest(1)) || game.current != round {
		t.Fatal("private approval let a player answer in an unapproved group")
	}
	bot.guess.access = newGuessAccess(structs.ConfigSet{TelegramGuessGroupChatIDs: []int64{-20}})
	bot.userBlacklist = map[int64]bool{1: true}
	if !bot.handleGuessReply(guessReplyForTest(1)) || game.current != round {
		t.Fatal("blocked user won a round in an approved group")
	}
	if !bot.handleGuessReply(guessReplyForTest(2)) || game.current != nil || round.result.userID != 2 {
		t.Fatal("a group member without private approval could not answer")
	}
}

func TestGuessAccessRevokesOnlyTheSelectedChat(t *testing.T) {
	bot, group, _ := newGuessRoundForTest()
	defer group.revoke()
	_, private, _ := newGuessRoundForTest()
	defer private.revoke()
	private.bot, private.chatID, private.accessID = bot, group.owner, group.owner
	bot.guess.games[private.chatID] = private
	bot.guess.access = newGuessAccess(structs.ConfigSet{
		TelegramGuessPrivateUserIDs: []int64{group.owner},
		TelegramGuessGroupChatIDs:   []int64{group.chatID},
	})
	bot.stateFile = t.TempDir()
	if err := bot.setGuessAccess(group.owner, false); err == nil || private.ctx.Err() != nil || !bot.guess.access.allows(group.owner) {
		t.Fatal("a failed write revoked private access")
	}
	bot.stateFile = filepath.Join(bot.stateFile, "state.json")
	if err := bot.setGuessAccess(group.owner, false); err != nil {
		t.Fatal(err)
	}
	if private.ctx.Err() == nil || group.ctx.Err() != nil || !bot.guess.access.allows(group.chatID) {
		t.Fatal("revoking the host's private access affected group play")
	}
	if err := bot.setGuessAccess(group.owner, true); err != nil {
		t.Fatal(err)
	}
	if private.ctx.Err() == nil || !bot.guess.access.allows(group.owner) {
		t.Fatal("restoring access should allow new games without resuming a revoked game")
	}
}

func TestGuessAccessRevokesQueuedResults(t *testing.T) {
	for _, phase := range []string{"between", "final"} {
		t.Run(phase, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				bot, game, round := newGuessRoundForTest()
				defer game.revoke()
				bot.stateFile = filepath.Join(t.TempDir(), "state.json")
				bot.sendLimiter = newTelegramSendLimiter(time.Second, 0)
				bot.sendLimiter.blockFor(time.Minute)
				done := make(chan struct{})
				go func() {
					defer close(done)
					if phase == "between" {
						_, _ = game.intermission(round.voiceID, "answer", "board", round.song)
					} else {
						game.cancel() // A normal stop still queues a final message.
						game.finish("answer", round.song, nil)
					}
				}()
				synctest.Wait()
				select {
				case <-done:
					t.Fatal("no result waiting for the Telegram rate limiter")
				default:
				}
				if err := bot.setGuessAccess(game.chatID, false); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				select {
				case <-done:
				default:
					t.Fatal("revoking access left a pending answer")
				}
			})
		})
	}
}

func TestGuessAccessSaveFailureAndConcurrentChanges(t *testing.T) {
	bot := &TelegramBot{stateFile: t.TempDir()}
	if err := bot.setGuessAccess(33, true); err == nil || bot.guess.access.allows(33) {
		t.Fatal("a failed write granted access")
	}
	bot.stateFile = filepath.Join(bot.stateFile, "state.json")
	var writes sync.WaitGroup
	for id := int64(1); id <= 12; id++ {
		writes.Go(func() {
			if err := bot.setGuessAccess(id, true); err != nil {
				t.Error(err)
			}
		})
		writes.Go(func() {
			if err := bot.saveRuntimeStateNow(); err != nil {
				t.Error(err)
			}
		})
	}
	writes.Wait()
	state, err := bot.readRuntimeState()
	if err != nil || state == nil || len(state.GuessAccessOverrides) != 12 || !maps.Equal(state.GuessAccessOverrides, bot.guess.snapshotAccess()) {
		t.Fatal("lost concurrent game allowlist changes", err)
	}
}

func TestGuessAccessManagement(t *testing.T) {
	bot := &TelegramBot{adminUsers: map[int64]bool{99: true}, stateFile: filepath.Join(t.TempDir(), "state.json")}
	private := Chat{ID: 99, Type: "private"}
	group := Chat{ID: -55, Type: "group"}
	command := func(chat Chat, user int64, args string) string {
		return bot.guessAccessCommand(chat, user, strings.Fields(args))
	}
	for _, args := range []string{"allow private 0", "allow private -55", "allow group 99", "allow private 1 2", "allow group abc", "allow group", "allow private 99999999999999999999", "remove unknown 3"} {
		if text := command(private, 99, args); !strings.Contains(text, "/guess allow") {
			t.Errorf("invalid arguments %s: %q", args, text)
		}
	}
	for _, action := range []string{"allow", "remove", "access"} {
		if text := command(group, 7, action+" group"); !strings.Contains(text, "只有 Bot 管理员") {
			t.Fatal("non-admin managed a list", text)
		}
	}
	bot.allowedChats = map[int64]bool{private.ID: true}
	command(group, 99, "allow group")
	bot.allowedChats = nil
	if len(bot.guess.snapshotAccess()) != 0 {
		t.Fatal("unexpected mutation")
	}
	for _, tc := range []struct {
		chat Chat
		args string
		id   int64
	}{
		{group, "allow group", -55}, {private, "allow private", 99}, {private, "allow private 7", 7}, {private, "allow group -100123", -100123},
	} {
		text := command(tc.chat, 99, tc.args)
		if !strings.Contains(text, fmt.Sprint(tc.id)) || !bot.guess.access.listed(tc.id) {
			t.Fatal("failed to add", tc, text)
		}
	}
	if text := command(private, 99, "access"); !strings.Contains(text, "2 人") || !strings.Contains(text, "2 个群") {
		t.Fatal(text)
	}
	if text := command(private, 99, "access group -55"); !strings.Contains(text, "-55 · 已在名单内") {
		t.Fatal(text)
	}
	if text := command(private, 99, "access private 33"); !strings.Contains(text, "33 · 不在名单内") || bot.guess.access.allows(33) {
		t.Fatal(text)
	}
	if text := command(private, 99, "remove group -55"); !strings.Contains(text, "不在名单内") || bot.guess.access.allows(-55) {
		t.Fatal(text)
	}
	if !bot.guess.access.allows(7) || bot.isUserWhitelisted(7) || bot.isUserWhitelistEnabled() || len(bot.allowedChats) != 0 {
		t.Fatal("game permissions changed global permissions")
	}
}
