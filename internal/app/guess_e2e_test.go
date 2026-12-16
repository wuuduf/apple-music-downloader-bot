package app

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	nethttp "github.com/wuuduf/applemusic-telegram-bot/utils/nethttp"
	"github.com/wuuduf/applemusic-telegram-bot/utils/structs"
)

func newAllowedGuessEnv(t *testing.T, configure func()) *e2eEnv {
	t.Helper()
	return newE2EEnv(t, func() {
		Config.TelegramGuessPrivateUserIDs = []int64{e2eUserID, 8}
		Config.TelegramGuessGroupChatIDs = []int64{-110}
		configure()
	})
}

func guessTestServer(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client := nethttp.Client()
	previous := client.Transport
	client.Transport = hostRewriteTransport{target: server.URL}
	t.Cleanup(func() { client.Transport = previous })
}

func guessTestButton(t *testing.T, call fakeTelegramCall, text string) string {
	t.Helper()
	var markup InlineKeyboardMarkup
	if err := json.Unmarshal([]byte(call.Fields["reply_markup"]), &markup); err != nil {
		t.Fatal(err)
	}
	for _, row := range markup.InlineKeyboard {
		for _, button := range row {
			if strings.Contains(button.Text, text) {
				return button.CallbackData
			}
		}
	}
	t.Fatalf("missing button %q on %+v", text, markup)
	return ""
}

func waitGuessCall(t *testing.T, telegram *fakeTelegram, after int, method, contains string) fakeTelegramCall {
	t.Helper()
	return waitFor(t, telegram, method+" "+contains, func(calls []fakeTelegramCall) (fakeTelegramCall, bool) {
		for _, call := range calls[min(len(calls), after):] {
			if call.Method == method && strings.Contains(call.Fields["text"]+call.Fields["reply_markup"], contains) {
				return call, true
			}
		}
		return fakeTelegramCall{}, false
	})
}

func waitGuessPrompt(t *testing.T, telegram *fakeTelegram, bot *TelegramBot, chatID int64, after int) fakeTelegramCall {
	t.Helper()
	voice := waitGuessCall(t, telegram, after, "sendVoice", "")
	waitFor(t, telegram, "voice becomes active", func(_ []fakeTelegramCall) (bool, bool) {
		game := bot.guess.game(chatID)
		if game == nil {
			return false, false
		}
		game.mu.Lock()
		defer game.mu.Unlock()
		return true, game.current != nil && game.current.voiceID == voice.MessageID
	})
	return voice
}

func waitGuessRecap(t *testing.T, telegram *fakeTelegram, bot *TelegramBot, chatID int64, messageID int) {
	t.Helper()
	key := autoDeleteKey(chatID, messageID)
	waitFor(t, telegram, "active recap", func(_ []fakeTelegramCall) (bool, bool) {
		bot.guess.mu.Lock()
		defer bot.guess.mu.Unlock()
		_, ok := bot.guess.recaps[key]
		return true, ok && bot.guess.games[chatID] == nil
	})
}

func waitGuessIdle(t *testing.T, telegram *fakeTelegram, bot *TelegramBot) {
	t.Helper()
	waitFor(t, telegram, "game finished and released", func(_ []fakeTelegramCall) (bool, bool) {
		return true, bot.guess.active() == 0
	})
}

func TestGuessE2EAccessAndRevocation(t *testing.T) {
	dir := t.TempDir()
	makeGuessSample(t, dir, "Singer - Unreleased answer", 18)
	env := newE2EEnv(t, func() {
		Config.TelegramGuessLocalDir = dir
		Config.TelegramGuessPrivateUserIDs = nil
		Config.TelegramGuessGroupChatIDs = nil
	})
	runtime := env.start()
	telegram, bot := env.telegram, runtime.bot
	private := Chat{ID: e2eChatID, Type: "private"}
	admin := Chat{ID: e2eAdminID, Type: "private"}
	group := Chat{ID: -1006543210123, Type: "supergroup"}
	seq := 5000
	say := func(chat Chat, user int64, text, want string) fakeTelegramCall {
		t.Helper()
		before := telegram.callCount()
		seq++
		telegram.push(Update{Message: &Message{MessageID: seq, Chat: chat, From: &User{ID: user}, Text: text}})
		return telegram.waitForMessage(t, before, want)
	}
	tapDenied := func(chat Chat, user int64, id int, data, want string) {
		t.Helper()
		before := telegram.callCount()
		seq++
		telegram.push(Update{CallbackQuery: &CallbackQuery{ID: strconv.Itoa(seq), From: &User{ID: user},
			Message: &Message{Chat: chat, MessageID: id}, Data: data}})
		waitGuessCall(t, telegram, before, "answerCallbackQuery", want)
	}
	say(private, private.ID, "/guess local 1", "private allowlist")
	say(group, private.ID, "/guess rank", "猜歌群聊白名单")
	say(group, private.ID, "/guess allow group", "只有 Bot 管理员")
	say(private, private.ID, "/amwhoami", strconv.FormatInt(private.ID, 10))
	say(admin, admin.ID, "/guess allow private 42", "42 · 已在名单内")
	panel := say(private, private.ID, "/guess", "Guess the song")
	say(group, private.ID, "/guess local 1", "猜歌群聊白名单")
	say(admin, admin.ID, "/guess remove private 42", "42 · 不在名单内")
	key := autoDeleteKey(private.ID, panel.MessageID)
	deadline := func() time.Time {
		bot.autoDeleteMu.Lock()
		defer bot.autoDeleteMu.Unlock()
		return bot.autoDeleteDeadline[key]
	}
	expires := deadline()
	for _, data := range []string{guessTestButton(t, panel, "Start"), "guess:rank", "guess:me", "guess:again", "guess:tracks:0", "guess:mode:hard"} {
		tapDenied(private, private.ID, panel.MessageID, data, "private allowlist")
	}
	if expires.IsZero() || !deadline().Equal(expires) || bot.guess.active() != 0 {
		t.Fatal("denied buttons extended or started a game")
	}
	say(group, admin.ID, "/guess allow group", "-1006543210123 · 已在名单内")
	say(private, private.ID, "/guess rank", "private allowlist")
	before := telegram.callCount()
	say(group, private.ID, "/guess local 1", "本地题库")
	voice := waitGuessPrompt(t, telegram, bot, group.ID, before)
	say(admin, admin.ID, "/guess remove group -1006543210123", "-1006543210123 · 不在名单内")
	waitGuessIdle(t, telegram, bot)
	tapDenied(group, private.ID, voice.MessageID, "guess:hint", "猜歌群聊白名单")
	say(group, private.ID, "/guess 5", "猜歌群聊白名单")
	say(admin, admin.ID, "/guess allow private 42", "42 · 已在名单内")
	runtime.stop()
	calls, _, _ := telegram.snapshot()
	if countGuessVoices(calls) != 1 {
		t.Fatal("unexpected voice delivery")
	}
	for _, call := range calls {
		if strings.Contains(call.Fields["text"], "Unreleased answer") || strings.Contains(call.Fields["text"], "本局结束") {
			t.Fatal("revocation revealed the answer")
		}
	}
	restarted := env.start()
	say(private, private.ID, "/guess rank", "Chat leaderboard")
	say(group, private.ID, "/guess rank", "猜歌群聊白名单")
	if scores, err := restarted.bot.guessLeaders(group.ID); err != nil || len(scores) != 0 {
		t.Fatal("revoked round scored", scores, err)
	}
	env.assertNoUnexpectedAppleRequests()
}

func TestGuessE2EChartVoiceScoringAndRestart(t *testing.T) {
	env := newAllowedGuessEnv(t, func() {
		Config.TelegramGuessStorefronts = nil
		Config.TelegramGuessPlaylists = nil
		Config.TelegramGuessAudioDir = ""
		Config.TelegramRateLimitEnabled = boolPtr(true)
		Config.TelegramRateLimitPerUserDailyQuota = 1
	})
	sample, err := os.ReadFile(makeGuessSample(t, t.TempDir(), "demo", 24))
	if err != nil {
		t.Fatal(err)
	}
	var charts, previews atomic.Int64
	requestsReady := make(chan struct{})
	guessTestServer(t, func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/v1/catalog/cn/charts", "/v1/catalog/hk/charts", "/v1/catalog/tw/charts":
			if charts.Add(1) == 3 {
				close(requestsReady)
			}
			select {
			case <-requestsReady:
			case <-time.After(3 * time.Second):
				t.Error("region requests were serialized")
			}
			if request.URL.Path == "/v1/catalog/hk/charts" {
				http.NotFound(writer, request)
				return
			}
			if request.URL.Query().Get("types") != "songs" || request.URL.Query().Get("chart") != "most-played" {
				t.Errorf("unexpected chart query %q", request.URL.RawQuery)
			}
			_, _ = io.WriteString(writer, `{"results":{"songs":[{"data":[
				{"type":"songs","id":"12345","attributes":{"name":"晴天","artistName":"周杰倫","albumName":"葉惠美","releaseDate":"2003-07-31","previews":[{"url":"https://audio-ssl.itunes.apple.com/game.m4a"}]}},
				{"type":"music-videos","id":"777","attributes":{"artistName":"bad","name":"excluded"}},
				{"type":"songs","id":"111","attributes":{"artistName":"missing","name":"unplayable"}}
			]}]}}`)
		case "/game.m4a":
			previews.Add(1)
			_, _ = writer.Write(sample)
		default:
			t.Errorf("unexpected request %s", request.URL.Path)
			http.NotFound(writer, request)
		}
	})
	runtime := env.start()
	telegram := env.telegram
	telegram.sendText(e2eUserID, "/guess")
	menu := telegram.waitForMessage(t, 0, "Guess the song")
	start := guessTestButton(t, menu, "Start")
	telegram.tapButton(8, menu.MessageID, start)
	waitGuessCall(t, telegram, 0, "answerCallbackQuery", "your own panel")
	if runtime.bot.guess.active() != 0 || charts.Load() != 0 {
		t.Fatal("another player started the host's game")
	}
	telegram.tapButton(e2eUserID, menu.MessageID, start)
	voice := waitGuessPrompt(t, telegram, runtime.bot, e2eChatID, 0)
	if charts.Load() != 3 || previews.Load() != 1 || voice.FileName != "clip.m4a" || voice.FileType != "audio/mp4" || voice.FileField != "voice" ||
		voice.Fields["duration"] != "15" || !strings.Contains(voice.Fields["caption"], "1 / 10") || voice.Fields["protect_content"] != "true" {
		t.Fatal(charts.Load(), previews.Load(), voice.Fields)
	}
	for _, value := range []string{"晴天", "周杰", "葉惠美", "12345", "game.m4a"} {
		if strings.Contains(fmt.Sprint(voice.Fields), value) {
			t.Fatalf("question disclosed %s", value)
		}
	}
	verifyGuessAudio(t, voice.File, 15)
	telegram.sendText(e2eUserID, "周杰伦 - 晴天")
	telegram.tapButton(e2eUserID, voice.MessageID, guessTestButton(t, voice, "Hint"))
	waitGuessCall(t, telegram, 0, "answerCallbackQuery", "Artist starts with 周")
	reply := func(id int, text string) {
		telegram.push(Update{Message: &Message{MessageID: id, Chat: Chat{ID: e2eChatID, Type: "private"},
			From: &User{ID: e2eUserID, FirstName: "Alex"}, Text: text, ReplyToMessage: &Message{MessageID: voice.MessageID}}})
	}
	reply(2001, "周杰伦 - 其他")
	telegram.waitForMessage(t, 0, "Right artist! Try another title. No penalty.")
	reply(2002, "周杰伦 ／ 晴天")
	reply(2003, "周杰伦 / 晴天")
	result := telegram.waitForMessage(t, 0, "Alex got it!")
	if !strings.Contains(result.Fields["reply_markup"], "https://music.apple.com/cn/song/12345") {
		t.Fatal("missing final song link or duplicate changed region", result.Fields["reply_markup"])
	}
	for _, phrase := range []string{"Game over", "+1 point", "周杰倫 - 晴天", "葉惠美 · 2003", "No more unique songs"} {
		if !strings.Contains(result.Fields["text"], phrase) {
			t.Fatalf("missing %q in %q", phrase, result.Fields["text"])
		}
	}
	if status := runtime.bot.userLimiter.Status(e2eUserID); status.Available != 1 || status.DailyUsed != 0 {
		t.Fatal("game charged download quota", status)
	}
	if calls, _, _ := telegram.snapshot(); len(uploadedAudio(calls)) != 0 || runtime.bot.trackedRequestCount() != 0 {
		t.Fatal("game triggered a full download")
	}
	runtime.stop()
	restarted := env.start()
	scores, err := restarted.bot.guessLeaders(e2eChatID)
	if err != nil || scores[e2eUserID].Points != 1 || restarted.bot.guess.active() > 0 {
		t.Fatal("unexpected scores or stale game", scores, err)
	}
	telegram.sendText(e2eUserID, "/guess rank")
	rank := telegram.waitForMessage(t, 0, "Chat leaderboard")
	if !strings.Contains(rank.Fields["text"], "Alex") {
		t.Fatal(rank.Fields)
	}
	before := telegram.callCount()
	stats := guessTestButton(t, rank, "My stats")
	telegram.tapButton(e2eUserID, rank.MessageID, stats)
	waitGuessCall(t, telegram, before, "answerCallbackQuery", "Chat rank · 1 of 1")
	telegram.tapButton(8, rank.MessageID, stats)
	waitGuessCall(t, telegram, before, "answerCallbackQuery", "No points in this chat yet")
	calls, _, _ := telegram.snapshot()
	for _, call := range calls[before:] {
		if call.Method == "sendMessage" || call.Method == "editMessageText" {
			t.Fatal("personal rank appeared in chat")
		}
	}
}

func TestGuessE2EGroupPlaylistManualProgress(t *testing.T) {
	dir := t.TempDir()
	for _, id := range []string{"11001", "11002"} {
		makeGuessSample(t, dir, id, 19)
	}
	env := newAllowedGuessEnv(t, func() {
		Config.TelegramGuessAudioDir = dir
		Config.TelegramGuessStorefronts = []string{"cn"}
		Config.TelegramGuessPlaylists = []structs.GuessPlaylist{{Name: "自选歌单", URL: "https://music.apple.com/hk/playlist/music/pl.test"}}
	})
	guessTestServer(t, func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/v1/catalog/hk/playlists/pl.test/tracks" {
			t.Errorf("unexpected request %s", request.URL.Path)
			http.NotFound(writer, request)
			return
		}
		switch request.URL.Query().Get("offset") {
		case "0":
			_, _ = io.WriteString(writer, `{"data":[{"type":"songs","id":"11001","attributes":{"artistName":"歌手","name":"第一首"}}],"next":"next-page"}`)
		case "1":
			_, _ = io.WriteString(writer, `{"data":[{"type":"songs","id":"11002","attributes":{"artistName":"歌手","name":"第二首"}}]}`)
		default:
			t.Error("invalid page")
		}
	})
	runtime := env.start()
	bot, telegram := runtime.bot, env.telegram
	chat := Chat{ID: -110, Type: "supergroup"}
	sequence := 3000
	say := func(user int64, text string, replyID int) {
		sequence++
		message := &Message{MessageID: sequence, From: &User{ID: user, FirstName: "Jelly"}, Chat: chat, Text: text}
		if replyID > 0 {
			message.ReplyToMessage = &Message{MessageID: replyID}
		}
		telegram.push(Update{Message: message})
	}
	tap := func(user int64, messageID int, data string) {
		sequence++
		telegram.push(Update{CallbackQuery: &CallbackQuery{ID: strconv.Itoa(sequence),
			From: &User{ID: user}, Message: &Message{MessageID: messageID, Chat: chat}, Data: data}})
	}
	say(1, "/guess@test_bot", 0)
	panel := telegram.waitForMessage(t, 0, "听歌猜名")
	settings := panel
	for _, selection := range []string{"自选歌单", "前奏 15 秒", "无限"} {
		before := telegram.callCount()
		tap(1, panel.MessageID, guessTestButton(t, settings, selection))
		settings = waitGuessCall(t, telegram, before, "editMessageText", "✓ "+selection)
	}
	tap(1, panel.MessageID, guessTestButton(t, settings, "开始游戏"))
	first := waitGuessPrompt(t, telegram, bot, chat.ID, 0)
	if first.Fields["chat_id"] != "-110" || first.Fields["duration"] != "15" {
		t.Fatal(first.Fields)
	}
	skip := guessTestButton(t, first, "跳过")
	tap(2, first.MessageID, skip)
	waitGuessCall(t, telegram, 0, "answerCallbackQuery", "只有发起人")
	tap(1, first.MessageID, skip)
	intermission := telegram.waitForMessage(t, 0, "已跳过")
	waitFor(t, telegram, "waiting for host", func(_ []fakeTelegramCall) (bool, bool) {
		game := bot.guess.game(chat.ID)
		if game == nil {
			return false, false
		}
		game.mu.Lock()
		defer game.mu.Unlock()
		return true, game.waitingID == intermission.MessageID
	})
	before := telegram.callCount()
	tap(1, intermission.MessageID, guessTestButton(t, intermission, "下一题"))
	second := waitGuessPrompt(t, telegram, bot, chat.ID, before)
	title := "第一首"
	if strings.Contains(intermission.Fields["text"], title) {
		title = "第二首"
	}
	say(1, "歌手/"+title, first.MessageID)
	say(2, "歌手/"+title, second.MessageID)
	say(3, "歌手/"+title, second.MessageID)
	telegram.waitForMessage(t, before, "Jelly 答对了")
	say(1, "/guess stop", 0)
	telegram.waitForMessage(t, before, "答对 1　超时 0　跳过 1")
	waitGuessIdle(t, telegram, bot)
	scores, err := bot.guessLeaders(chat.ID)
	if err != nil || len(scores) != 1 || scores[2].Points != 1 {
		t.Fatal("wrong winner", scores, err)
	}
}

func TestGuessE2EEmptyPoolStopAndShutdown(t *testing.T) {
	env := newAllowedGuessEnv(t, func() {
		Config.TelegramGuessStorefronts = []string{"cn"}
		Config.FFmpegPath = "go"
	})
	started, canceled := make(chan struct{}, 2), make(chan struct{}, 2)
	var calls atomic.Int64
	guessTestServer(t, func(writer http.ResponseWriter, request *http.Request) {
		if calls.Add(1) == 1 {
			_, _ = io.WriteString(writer, `{"results":{"songs":[{"data":[]}]}}`)
			return
		}
		started <- struct{}{}
		select {
		case <-request.Context().Done():
			canceled <- struct{}{}
		case <-time.After(5 * time.Second):
			t.Error("catalog request was not canceled")
		}
	})
	runtime := env.start()
	telegram := env.telegram
	telegram.sendText(e2eUserID, "/guess 1")
	telegram.waitForMessage(t, 0, "No playable songs")
	waitGuessIdle(t, telegram, runtime.bot)
	for attempt := range 2 {
		before := telegram.callCount()
		telegram.sendText(e2eUserID, "/guess free")
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("game did not start")
		}
		if attempt == 0 {
			telegram.sendText(e2eUserID, "/guess 5")
			telegram.waitForMessage(t, before, "Already playing")
			telegram.sendText(e2eUserID, "/guess stop")
			telegram.waitForMessage(t, before, "Game ended")
		} else {
			runtime.stop()
		}
		select {
		case <-canceled:
		case <-time.After(3 * time.Second):
			t.Fatal("game did not cancel its in-flight request")
		}
		waitGuessIdle(t, telegram, runtime.bot)
	}
	if calls.Load() != 3 {
		t.Fatal("unexpected catalog requests", calls.Load())
	}
}

func TestGuessE2EFixedGamePrefetchAndStop(t *testing.T) {
	env := newAllowedGuessEnv(t, func() {
		Config.TelegramGuessStorefronts = []string{"cn"}
		Config.TelegramGuessAudioDir = ""
	})
	sample, err := os.ReadFile(makeGuessSample(t, t.TempDir(), "audio", 19))
	if err != nil {
		t.Fatal(err)
	}
	var fetched atomic.Int64
	started, canceled := make(chan struct{}), make(chan struct{})
	guessTestServer(t, func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/v1/catalog/cn/charts" {
			var songs []string
			for id := 11; id <= 13; id++ {
				songs = append(songs, fmt.Sprintf(`{"type":"songs","id":"%[1]d","attributes":{"artistName":"Singer","name":"Song%[1]d","previews":[{"url":"https://audio-ssl.itunes.apple.com/%[1]d.m4a"}]}}`, id))
			}
			_, _ = fmt.Fprintf(writer, `{"results":{"songs":[{"data":[%s]}]}}`, strings.Join(songs, ","))
			return
		}
		switch fetched.Add(1) {
		case 1, 2:
			_, _ = writer.Write(sample)
		case 3:
			close(started)
			select {
			case <-request.Context().Done():
				close(canceled)
			case <-time.After(5 * time.Second):
				t.Error("stop did not cancel speculative preparation")
			}
		default:
			t.Error("fetched more than three tracks")
		}
	})
	runtime := env.start()
	telegram, bot := env.telegram, runtime.bot
	telegram.sendText(e2eUserID, "/guess 3")
	first := waitGuessPrompt(t, telegram, bot, e2eChatID, 0)
	waitFor(t, telegram, "second clip ready before first answer", func(_ []fakeTelegramCall) (bool, bool) {
		return true, fetched.Load() == 2 && !bot.guess.prefetching.Load()
	})
	bot.guess.mu.Lock()
	heard := len(bot.guess.history[e2eChatID].recent)
	bot.guess.mu.Unlock()
	if heard != 1 {
		t.Fatalf("prefetch added to playing history, got %d items", heard)
	}
	if calls, _, _ := telegram.snapshot(); countGuessVoices(calls) != 1 {
		t.Fatal("unrevealed round was sent")
	}
	before := telegram.callCount()
	telegram.tapButton(e2eUserID, first.MessageID, guessTestButton(t, first, "Skip"))
	telegram.waitForMessage(t, before, "Next song in 5 seconds")
	telegram.sendText(e2eUserID, "/guess next")
	second := waitGuessPrompt(t, telegram, bot, e2eChatID, before)
	if !strings.Contains(second.Fields["caption"], "2 / 3") {
		t.Fatal(second.Fields)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("third track never started")
	}
	telegram.sendText(e2eUserID, "/guess stop")
	telegram.waitForMessage(t, before, "Game over")
	select {
	case <-canceled:
	case <-time.After(3 * time.Second):
		t.Fatal("prefetch remained active")
	}
	runtime.stop()
	if calls, _, _ := telegram.snapshot(); countGuessVoices(calls) != 2 || len(bot.guess.workers) > 0 || bot.guess.active() != 0 {
		t.Fatal("unexpected delivery or worker after stop")
	}
}

func TestGuessE2EAutoAdvanceAndFreshReplay(t *testing.T) {
	dir := t.TempDir()
	for _, title := range []string{"One", "Two", "Three"} {
		makeGuessSample(t, dir, "Singer - "+title, 20)
	}
	env := newAllowedGuessEnv(t, func() {
		Config.TelegramGuessLocalDir = dir
		Config.TelegramGuessAudioDir = ""
	})
	runtime := env.start()
	bot, telegram := runtime.bot, env.telegram
	seen := make(map[string]bool)
	play := func(after, number int, correct bool) {
		t.Helper()
		voice := waitGuessPrompt(t, telegram, bot, e2eChatID, after)
		if !strings.Contains(voice.Fields["caption"], fmt.Sprintf("Round %d / 2", number)) {
			t.Fatal("wrong round", voice.Fields)
		}
		game := bot.guess.game(e2eChatID)
		game.mu.Lock()
		title := game.current.song.title
		game.mu.Unlock()
		if seen[title] {
			t.Fatalf("repeated %q before exhausting the pool", title)
		}
		seen[title] = true
		if correct {
			telegram.push(Update{Message: &Message{MessageID: 4100 + number, Chat: Chat{ID: e2eChatID, Type: "private"},
				From: &User{ID: e2eUserID, FirstName: "Alex"}, ReplyToMessage: &Message{MessageID: voice.MessageID}, Text: "singer / " + title}})
		}
	}
	telegram.sendText(e2eUserID, "/guess local 2")
	start := time.Now()
	play(0, 1, true)
	telegram.waitForMessage(t, 0, "Next song in 5 seconds")
	before := telegram.callCount()
	play(before, 2, true)
	if time.Since(start) < guessNextDelay {
		t.Fatal("advanced without waiting")
	}
	result := telegram.waitForMessage(t, before, "Game over")
	for _, phrase := range []string{"Best streak · Alex   2", "Solved 2", "Alex   2 pts"} {
		if !strings.Contains(result.Fields["text"], phrase) {
			t.Fatalf("missing %q in %s", phrase, result.Fields["text"])
		}
	}
	waitGuessRecap(t, telegram, bot, e2eChatID, result.MessageID)
	before = telegram.callCount()
	telegram.tapButton(e2eUserID, result.MessageID, guessTestButton(t, result, "Play again"))
	play(before, 1, false)
	telegram.sendText(e2eUserID, "/guess stop")
	telegram.waitForMessage(t, before, "Game over")
	scores, err := bot.guessLeaders(e2eChatID)
	if err != nil || scores[e2eUserID].Points != 2 || len(seen) != 3 {
		t.Fatal("wrong cumulative score or song count", scores, seen, err)
	}
	env.assertNoUnexpectedAppleRequests()
}

func TestGuessE2ELocalIntroRecapAndReplay(t *testing.T) {
	dir := t.TempDir()
	makeGuessSample(t, dir, "歌手 - 这首歌 (feat. Guest)", 18)
	env := newAllowedGuessEnv(t, func() {
		Config.TelegramGuessLocalDir = dir
		Config.TelegramGuessAudioDir = ""
	})
	guessTestServer(t, func(writer http.ResponseWriter, request *http.Request) {
		t.Error("local question contacted an external music service")
		http.NotFound(writer, request)
	})
	runtime := env.start()
	bot, telegram := runtime.bot, env.telegram
	telegram.sendText(e2eUserID, "/guess")
	panel := telegram.waitForMessage(t, 0, "Guess the song")
	if strings.Contains(panel.Fields["reply_markup"], "Intro") {
		t.Fatal("previews should not offer intro mode")
	}
	settings := panel
	for _, choice := range []string{"Local songs", "Intro 15s", "Free"} {
		before := telegram.callCount()
		telegram.tapButton(e2eUserID, panel.MessageID, guessTestButton(t, settings, choice))
		settings = waitGuessCall(t, telegram, before, "editMessageText", "✓ "+choice)
	}
	telegram.tapButton(e2eUserID, panel.MessageID, guessTestButton(t, settings, "Start"))
	first := waitGuessPrompt(t, telegram, bot, e2eChatID, 0)
	telegram.sendText(e2eUserID, "/guess")
	progress := telegram.waitForMessage(t, 0, "seconds left")
	if progress.Fields["reply_to_message_id"] != strconv.Itoa(first.MessageID) || strings.Contains(progress.Fields["text"], "这首歌") {
		t.Fatal(progress.Fields)
	}
	telegram.push(Update{Message: &Message{MessageID: 3101, From: &User{ID: e2eUserID, FirstName: "Alex"},
		Chat: Chat{ID: e2eChatID, Type: "private"}, Text: "歌手 - 这首歌", ReplyToMessage: &Message{MessageID: first.MessageID}}})
	result := telegram.waitForMessage(t, 0, "Game over")
	if !strings.Contains(result.Fields["text"], "Fastest · Alex") || strings.Contains(result.Fields["reply_markup"], "music.apple.com") {
		t.Fatal(result.Fields)
	}
	waitGuessRecap(t, telegram, bot, e2eChatID, result.MessageID)
	before := telegram.callCount()
	tracks := guessTestButton(t, result, "Track list")
	telegram.tapButton(8, result.MessageID, tracks)
	page := waitGuessCall(t, telegram, before, "editMessageText", "1. 歌手 - 这首歌")
	if page.Fields["message_id"] != strconv.Itoa(result.MessageID) || strings.Contains(fmt.Sprint(page.Fields), dir) ||
		strings.Contains(page.Fields["reply_markup"], "music.apple.com") {
		t.Fatal(page.Fields)
	}
	telegram.tapButton(8, result.MessageID, guessTestButton(t, page, "Results"))
	back := waitGuessCall(t, telegram, before, "editMessageText", "Game over")
	if back.Fields["text"] != result.Fields["text"] {
		t.Fatal("score changed while viewing songs", back.Fields)
	}
	again := guessTestButton(t, back, "Play again")
	telegram.tapButton(8, result.MessageID, again)
	waitGuessCall(t, telegram, before, "answerCallbackQuery", "Only the host")
	if bot.guess.active() != 0 {
		t.Fatal("another user replayed this game")
	}
	telegram.tapButton(e2eUserID, result.MessageID, again)
	second := waitGuessPrompt(t, telegram, bot, e2eChatID, before)
	replay := bot.guess.game(e2eChatID)
	if replay == nil || replay.options.mode != guessIntro || !replay.source.local || replay.options.rounds != 0 {
		t.Fatal("replay changed settings")
	}
	bot.clearPanelStateByMessage(e2eChatID, result.MessageID)
	telegram.tapButton(e2eUserID, result.MessageID, again)
	waitGuessCall(t, telegram, before, "answerCallbackQuery", "Results expired")
	telegram.tapButton(e2eUserID, second.MessageID, guessTestButton(t, second, "Skip"))
	telegram.waitForMessage(t, before, "Skipped 1")
	scores, err := bot.guessLeaders(e2eChatID)
	if err != nil || scores[e2eUserID].Points != 1 {
		t.Fatal("recap or replay duplicated score", scores, err)
	}
}

func TestGuessE2ELocalShutdownAfterWin(t *testing.T) {
	dir := t.TempDir()
	makeGuessSample(t, dir, "周杰倫 - 晴天 (Live)", 20)
	env := newAllowedGuessEnv(t, func() {
		Config.TelegramGuessLocalDir = dir
		Config.TelegramGuessAudioDir = ""
	})
	guessTestServer(t, func(writer http.ResponseWriter, request *http.Request) {
		t.Error("unexpected external request for local pool")
		http.NotFound(writer, request)
	})
	runtime := env.start()
	telegram := env.telegram
	telegram.sendText(e2eUserID, "/guess local 1")
	voice := waitGuessPrompt(t, telegram, runtime.bot, e2eChatID, 0)
	verifyGuessAudio(t, voice.File, 15)
	if voice.FileName != "clip.m4a" || strings.Contains(fmt.Sprint(voice.Fields), "晴天") ||
		!strings.Contains(voice.Fields["caption"], "1 / 1") {
		t.Fatal(voice.Fields)
	}
	if !runtime.bot.handleGuessReply(&Message{Chat: Chat{ID: e2eChatID, Type: "private"},
		From: &User{ID: e2eUserID, FirstName: "Alex"}, Text: "周杰伦 - 晴天", ReplyToMessage: &Message{MessageID: voice.MessageID}}) {
		t.Fatal("did not accept current reply")
	}
	runtime.stop()
	restarted := env.start()
	scores, err := restarted.bot.guessLeaders(e2eChatID)
	if err != nil || len(scores) != 1 || scores[e2eUserID].Points != 1 {
		t.Fatal("lost result during shutdown", scores, err)
	}
}

func countGuessVoices(calls []fakeTelegramCall) int {
	var count int
	for _, call := range calls {
		if call.Method == "sendVoice" {
			count++
		}
	}
	return count
}
