package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wuuduf/applemusic-telegram-bot/utils/structs"
	"gopkg.in/yaml.v2"
)

func TestGuessExampleAndDisabledConfig(t *testing.T) {
	payload, err := os.ReadFile("../../config.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var example structs.ConfigSet
	if err := yaml.Unmarshal(payload, &example); err != nil {
		t.Fatal(err)
	}
	if example.TelegramGuessEnabled == nil || !*example.TelegramGuessEnabled ||
		example.TelegramGuessPrivateWhitelistEnabled == nil || !*example.TelegramGuessPrivateWhitelistEnabled ||
		example.TelegramGuessGroupWhitelistEnabled == nil || !*example.TelegramGuessGroupWhitelistEnabled ||
		len(example.TelegramGuessPrivateUserIDs) != 0 || len(example.TelegramGuessGroupChatIDs) != 0 ||
		strings.Join(example.TelegramGuessStorefronts, ",") != "cn,hk,tw" ||
		len(example.TelegramGuessPlaylists) != 0 || example.TelegramGuessAudioDir != "" || example.TelegramGuessLocalDir != "" {
		t.Fatal("example is inconsistent with the default game")
	}
	var disabled structs.ConfigSet
	if err := yaml.Unmarshal([]byte(`telegram-guess-enabled: false
telegram-guess-storefronts: [hk]
telegram-guess-playlists:
  - name: "歌单一"
    url: "https://music.apple.com/hk/playlist/music/pl.sample"
telegram-guess-audio-dir: "/music-quiz"
`), &disabled); err != nil {
		t.Fatal(err)
	}
	withConfigForTest(t, func() { Config = disabled })
	if sources := guessSources("zh"); len(sources) != 2 || sources[0].store != "hk" || sources[1].playlist != "pl.sample" || Config.TelegramGuessAudioDir != "/music-quiz" {
		t.Fatal(sources)
	}
	server := newFakeTelegram(t)
	bot := &TelegramBot{client: server.server.Client(), apiBase: server.server.URL, token: e2eBotToken}
	defer bot.clearAllAutoDeleteMessages()
	bot.handleMessage(&Message{From: &User{ID: 5}, Chat: Chat{ID: 5, Type: "private"}, Text: "/guess 5"})
	calls, _, _ := server.snapshot()
	if len(calls) != 1 || !strings.Contains(calls[0].Fields["text"], "已关闭猜歌") || bot.guess.active() != 0 {
		t.Fatal("disabled mode started a game", describeCalls(calls))
	}
}

func TestGuessAnswers(t *testing.T) {
	for _, test := range []struct {
		artist, title, raw string
		correct, formatted bool
	}{
		{"周杰伦", "晴天", "周杰倫 - 晴天", true, true},
		{"周杰倫", "晴天", " 周杰伦／《晴天》 ", true, true},
		{"JAY-Z", "Song One", "jay-z—song one", true, true},
		{"AC/DC", "Back In Black", "AC/DC / BACK IN BLACK", true, true},
		{"Artist", "Two-Part", "Ａｒｔｉｓｔ－Two-Part", true, true},
		{"Artist", "Song", "Artist - Other", false, true},
		{"Artist", "Song", "Someone / Song", false, true},
		{"Artist", "Song", "ArtistSong", false, false},
		{"Artist", "Song", "Song", false, false},
		{"Artist", "Song", " - Song", false, false},
		{"Artist", "Song", "Artist/", false, false},
		{"Artist", "Song", "Artist - Song (Live)", false, true},
		{"周杰倫", "晴天（現場版）", "周杰伦 / 晴天", true, true},
		{"Artist", "Song (feat. Guest) [Live]", "Artist - Song", true, true},
		{"Artist", "Song (feat. Guest) [Live]", "Artist - Song (feat. Guest) [Live]", true, true},
		{"Artist", "Song [2011 Remaster]", "artist - song", true, true},
		{"Artist", "Song (Live)", "artist - song (Studio)", false, true},
		{"Artist", "Song (Part II)", "artist - song", false, true},
		{"Artist", "Song (Live Forever)", "artist - song", false, true},
		{"Artist", "Song (Live Atmosphere)", "artist - song", false, true},
		{"Artist", "Song (Feature)", "artist - song", false, true},
		{"Artist", "Song (Live at Riverside)", "artist - song", true, true},
		{"Artist", "Song (feat.Guest)", "artist - song", true, true},
		{"Artist", "(Live)", "Artist - (Live)", true, true},
		{"Artist", "Song (Live)", "Other - song", false, true},
		{"Artist", "Song", strings.Repeat("x", 3000), false, false},
	} {
		answer := newGuessAnswer(test.artist, test.title)
		verdict := answer.check(test.raw)
		correct, formatted := verdict == guessCorrect, verdict != guessInvalidFormat
		if correct != test.correct || formatted != test.formatted {
			t.Errorf("%q as %q => correct=%v, formatted=%v", test.raw, test.title, correct, formatted)
		}
	}
}

func TestGuessPartialAnswersAndHintTiming(t *testing.T) {
	answer := newGuessAnswer("AC/DC", "Two-Part (Live)")
	for text, want := range map[string]guessVerdict{
		"ac/dc / Two-Part":         guessCorrect,
		"ac/dc - wrong":            guessOnlyArtist,
		"other - two-part":         guessOnlyTitle,
		"ac/dc - extra / two-part": guessOnlyArtist,
		"other / wrong":            guessWrong,
		"two":                      guessInvalidFormat,
	} {
		if got := answer.check(text); got != want {
			t.Errorf("%q gave %d, want %d", text, got, want)
		}
	}
	synctest.Test(t, func(t *testing.T) {
		_, game, round := newGuessRoundForTest()
		defer game.cancel()
		round.song = guessSong{artist: "周杰倫", title: "夜的第七章 (Live)", year: "2006", answer: newGuessAnswer("周杰倫", "夜的第七章 (Live)")}
		hint := func() string { return game.control(4, round.voiceID, "hint") }
		time.Sleep(20*time.Second - time.Nanosecond)
		if text := hint(); !strings.Contains(text, "5 个字符") || strings.Contains(text, "夜") || strings.Contains(text, "周杰倫") {
			t.Fatal(text)
		}
		time.Sleep(time.Nanosecond)
		if text := hint(); !strings.Contains(text, "夜•••• · 2006") || strings.Contains(text, "周杰倫") {
			t.Fatal(text)
		}
		time.Sleep(20 * time.Second)
		if text := hint(); !strings.Contains(text, "夜•••章") || !strings.Contains(text, "周杰倫") {
			t.Fatal(text)
		}
		round.song.answer = newGuessAnswer("周杰倫", "雨")
		if text := hint(); strings.Contains(text, "雨") || !strings.Contains(text, "歌名 · •") {
			t.Fatal("single character title revealed", text)
		}
		time.Sleep(20 * time.Second)
		if text := hint(); !strings.Contains(text, "已结束") {
			t.Fatal(text)
		}
	})
}

func TestGuessOptionsAndSources(t *testing.T) {
	withConfigForTest(t, func() {
		Config.TelegramGuessStorefronts = []string{"CN", "hk", " cn ", "/?", "tw"}
		Config.TelegramGuessPlaylists = []structs.GuessPlaylist{
			{Name: "无效", URL: "https://example.com/cn/playlist/pl.demo"},
			{Name: "  我的\n歌单 ", URL: "https://music.apple.com/tw/playlist/music/pl.demo?l=zh"},
		}
		Config.TelegramGuessAudioDir = ""
	})
	sources := guessSources("zh")
	if len(sources) != 5 || sources[0].store != "" || sources[1].store != "cn" || sources[4].label != "我的 歌单" || sources[4].playlist != "pl.demo" {
		t.Fatal(sources)
	}
	options := guessOptions{mode: guessRandom, rounds: 10}
	for _, lang := range []string{"zh", "en"} {
		_, keys := guessSetup(lang, options)
		selected := 0
		for _, row := range keys.InlineKeyboard {
			if len(row) == 0 || len(row) > 4 {
				t.Fatalf("bad row %v", row)
			}
			for _, button := range row {
				if len(button.CallbackData) > 64 || button.Text == "" {
					t.Fatal(button)
				}
				if strings.HasPrefix(button.Text, "✓") {
					selected++
				}
			}
		}
		if selected != 3 {
			t.Fatalf("wanted 3 selected settings, got %d", selected)
		}
	}
	bot := &TelegramBot{}
	bot.guess.panels = map[string]guessPanel{autoDeleteKey(-1, 42): {owner: 7, options: options}}
	update := func(user int64, raw string) (guessOptions, bool) {
		action, value, _ := strings.Cut(raw, ":")
		return bot.guess.updatePanel(-1, 42, user, action, value, sources)
	}
	for _, raw := range []string{"source:-2", "source:6", "mode:intro", "rounds:21", "rounds:-1", "rounds:abc", "mode:junk", "other"} {
		if _, valid := update(7, raw); valid {
			t.Errorf("accepted %q", raw)
		}
	}
	if _, valid := update(99, "start"); valid {
		t.Fatal("another user controlled the panel")
	}
	for _, raw := range []string{"source:4", "mode:hard", "rounds:0"} {
		if _, valid := update(7, raw); !valid {
			t.Errorf("rejected %q", raw)
		}
	}
	if got, valid := update(7, "start"); !valid || got != (guessOptions{source: 4, mode: guessHard}) {
		t.Fatal("one selection overwrote another", got)
	}
	bot.clearPanelStateByMessage(-1, 42)
	if _, valid := update(7, "start"); valid {
		t.Fatal("accepted deleted panel")
	}
}

func TestGuessLocalPoolAndIntroSelection(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"周杰倫 - 晴天.m4a", "周杰伦 - 晴天 (Live).wav", "JAY-Z - Two-Part.FLAC",
		".Hidden - Title.mp3", "123.mp3", " - Blank.mp3", "Artist - .wav", "Artist - Text.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "Artist - Folder.mp3"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "123.mp3"), filepath.Join(dir, "Link - Song.mp3")); err != nil {
		t.Logf("symlink case unavailable: %v", err)
	}
	withConfigForTest(t, func() {
		Config.TelegramGuessLocalDir = dir
		Config.TelegramGuessAudioDir = ""
		Config.TelegramGuessStorefronts = []string{"cn"}
		Config.TelegramGuessPlaylists = nil
	})
	sources := guessSources("zh")
	if len(sources) != 2 || !sources[1].local || sources[1].label != "本地题库" {
		t.Fatal(sources)
	}
	bot := &TelegramBot{}
	deck, err := bot.guessPool(t.Context(), sources[1])
	if err != nil || len(deck) != 2 || deck[0].id == deck[1].id {
		t.Fatal(deck, err)
	}
	for _, song := range deck {
		if song.musicURL() != "" || song.preview != "" || filepath.Dir(song.file) != dir {
			t.Fatal("unexpected external source", song)
		}
		if song.answer.check("周杰伦 / 晴天") != guessCorrect && song.answer.check("jay-z - two-part") != guessCorrect {
			t.Fatal("unexpected song", song)
		}
	}
	bot.guess.panels = map[string]guessPanel{autoDeleteKey(1, 2): {owner: 3, options: guessOptions{mode: guessRandom}}}
	for _, step := range []struct{ action, value, mode string }{
		{"source", "1", guessRandom}, {"mode", guessIntro, guessIntro}, {"source", "0", guessRandom},
	} {
		got, ok := bot.guess.updatePanel(1, 2, 3, step.action, step.value, sources)
		if !ok || got.mode != step.mode {
			t.Fatalf("%+v yielded %+v, %v", step, got, ok)
		}
	}
}

func newGuessRoundForTest() (*TelegramBot, *guessGame, *guessRound) {
	bot := &TelegramBot{adminUsers: map[int64]bool{99: true}}
	bot.guess.access = newGuessAccess(structs.ConfigSet{TelegramGuessGroupChatIDs: []int64{-20}})
	accessCtx, revoke := context.WithCancel(context.Background())
	ctx, cancel := context.WithCancel(accessCtx)
	now := time.Now()
	round := &guessRound{voiceID: 7, song: guessSong{artist: "歌手", title: "晴天", answer: newGuessAnswer("歌手", "晴天")},
		start: now, deadline: now.Add(guessTimeLimit), done: make(chan struct{})}
	game := &guessGame{bot: bot, chatID: -20, accessID: -20, owner: 1, lang: "zh", options: guessOptions{rounds: 10},
		accessCtx: accessCtx, revoke: revoke, ctx: ctx, cancel: cancel, current: round}
	bot.guess.games = map[int64]*guessGame{-20: game}
	return bot, game, round
}

func guessReplyForTest(userID int64) *Message {
	return &Message{From: &User{ID: userID, FirstName: "Player"}, Chat: Chat{ID: -20, Type: "group"},
		Text: "歌手 / 晴天", ReplyToMessage: &Message{MessageID: 7}}
}

func TestGuessRoundOneWinnerUnderContention(t *testing.T) {
	bot, game, round := newGuessRoundForTest()
	defer game.cancel()
	outside := guessReplyForTest(1)
	outside.Chat.ID = -21
	if bot.handleGuessReply(outside) {
		t.Fatal("accepted a reply in another chat")
	}
	outside.Chat.ID = -20
	outside.ReplyToMessage.MessageID = 8
	if bot.handleGuessReply(outside) {
		t.Fatal("accepted a reply to a different message")
	}
	botUser := guessReplyForTest(1)
	botUser.From.IsBot = true
	bot.handleGuessReply(botUser)
	wrong := guessReplyForTest(3)
	wrong.Text = "歌手 - 阴天"
	bot.handleGuessReply(wrong)
	if game.control(4, 7, "skip") == "" || game.control(4, 7, "stop") == "" || game.control(1, 9, "skip") == "" {
		t.Fatal("another player or an old button controlled the game")
	}
	if game.current != round || !bot.dailyRestartTaskLoad().hasPendingWork() {
		t.Fatal("lost active round")
	}
	var players sync.WaitGroup
	for player := int64(10); player < 100; player++ {
		players.Go(func() { bot.handleGuessReply(guessReplyForTest(player)) })
	}
	players.Wait()
	result := game.awaitAnswer(round)
	if result.userID < 10 || result.userID >= 100 || result.skipped || result.ms <= 0 {
		t.Fatalf("unexpected result %+v", result)
	}
	if bot.handleGuessReply(guessReplyForTest(55)) || game.control(99, 7, "skip") == "" {
		t.Fatal("closed round accepted another answer or a skip")
	}
}

func TestGuessClockAndControls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bot, game, round := newGuessRoundForTest()
		defer game.cancel()
		round.number = 2
		time.Sleep(41*time.Second + 300*time.Millisecond)
		if text, id := game.status(); id != 7 || !strings.Contains(text, "第 2 / 10 题 · 还剩 19 秒") {
			t.Fatal(text, id)
		}
		time.Sleep(time.Until(round.deadline))
		bot.handleGuessReply(guessReplyForTest(1))
		if result := game.awaitAnswer(round); result.userID != 0 || result.skipped {
			t.Fatal("accepted late answer", result)
		}
		start := time.Now()
		if !game.awaitNext(10) || time.Since(start) != 5*time.Second {
			t.Fatal("fixed game did not advance in five seconds")
		}
		game.options.rounds = 0
		proceed := make(chan bool)
		go func() { proceed <- game.awaitNext(12) }()
		synctest.Wait()
		if text, id := game.status(); id != 12 || !strings.Contains(text, "/guess next") {
			t.Fatal(text, id)
		}
		if game.control(1, 10, "next") == "" || game.control(2, 12, "next") == "" {
			t.Fatal("stale or unauthorized next")
		}
		if game.control(1, 12, "next") != "" || !<-proceed {
			t.Fatal("host could not advance free play")
		}
		if game.control(1, 12, "next") == "" || game.awaitNext(15) {
			t.Fatal("duplicate next accepted or idle game kept alive")
		}
	})
	synctest.Test(t, func(t *testing.T) {
		_, game, round := newGuessRoundForTest()
		defer game.cancel()
		if game.control(99, 7, "skip") != "" || !game.awaitAnswer(round).skipped {
			t.Fatal("admin could not skip")
		}
		if game.control(1, 0, "stop") != "" || game.ctx.Err() == nil {
			t.Fatal("host could not end game")
		}
	})
}

func TestGuessNewSongsBeforeRecent(t *testing.T) {
	manager := &guessManager{}
	track := func(title string) guessSong {
		return guessSong{title: title, answer: newGuessAnswer("周杰倫", title)}
	}
	manager.rememberSong(1, track("稻香"))
	manager.rememberSong(1, track("晴天 (Live)"))
	deck := []guessSong{track("晴天"), track("稻香"), track("夜曲"), track("七里香")}
	manager.preferNewSongs(2, deck)
	if deck[0].title != "晴天" {
		t.Fatal("one chat affected another")
	}
	manager.preferNewSongs(1, deck)
	for index, title := range []string{"夜曲", "七里香", "稻香", "晴天"} {
		if deck[index].title != title {
			t.Fatalf("unexpected order: %+v", deck)
		}
	}
	for index := 0; index < guessTrackLimit; index++ {
		manager.rememberSong(1, track(fmt.Sprint(index)))
	}
	if len(manager.history[1].recent) != guessTrackLimit || manager.history[1].recent[0].title != "0" {
		t.Fatal("unbounded or stale history")
	}
}

func TestGuessRecapStreakAndPages(t *testing.T) {
	var match guessMatch
	game := guessGame{lang: "zh"}
	for index, result := range []guessResult{
		{userID: 1, name: "Amy", ms: 2100}, {userID: 1, name: "Amy", ms: 2400}, {},
		{userID: 1, name: "Amy", ms: 2800}, {skipped: true}, {userID: 1, name: "Amy", ms: 3200},
		{userID: 2, name: "Ben", ms: 1100},
	} {
		match.record(guessSong{artist: "歌手", title: fmt.Sprint(index + 1), store: "hk", id: fmt.Sprint(index + 1)}, result)
	}
	text := game.summary(&match)
	for _, want := range []string{"答对 5　超时 1　跳过 1", "最高连对 · Amy　2 题", "最快答对 · Ben　1.1 秒", "Amy　4 分"} {
		if !strings.Contains(text, want) {
			t.Fatal(text)
		}
	}
	recap := guessRecap{lang: "zh", tracks: match.tracks}
	text, keys, ok := recap.trackPage(1)
	if !ok || !strings.Contains(text, "6. 歌手 - 6") || strings.Contains(text, "5. 歌手") ||
		len(keys.InlineKeyboard[0]) != 2 || keys.InlineKeyboard[0][0].Url != "https://music.apple.com/hk/song/6" {
		t.Fatal(text, keys)
	}
	for _, page := range []int{-1, 2, 1 << 30} {
		if _, _, ok := recap.trackPage(page); ok {
			t.Fatalf("accepted page %d", page)
		}
	}
	for index := 8; index <= 28; index++ {
		match.record(guessSong{artist: "A", title: fmt.Sprint(index)}, guessResult{skipped: true})
	}
	recap.tracks = match.tracks
	text, keys, ok = recap.trackPage(0)
	if !ok || len(match.tracks) != 20 || match.tracks[0].number != 9 || match.tracks[19].number != 28 ||
		!strings.Contains(text, "最近 20 题") || len(keys.InlineKeyboard) != 1 || keys.InlineKeyboard[0][0].Url != "" {
		t.Fatal(text, keys)
	}
}

func TestGuessScorePersistence(t *testing.T) {
	dir := t.TempDir()
	previous := openStoreForTest(t, dir)
	if _, err := previous.db.Exec("DROP TABLE guess_scores; INSERT INTO mini_users(owner) VALUES(11); PRAGMA user_version=3"); err != nil {
		t.Fatal(err)
	}
	if err := previous.Close(); err != nil {
		t.Fatal(err)
	}
	store := openStoreForTest(t, dir)
	var owner int
	if err := store.db.QueryRow("SELECT owner FROM mini_users").Scan(&owner); err != nil || owner != 11 {
		t.Fatal("migration lost the existing owner", err)
	}
	bot := &TelegramBot{store: store}
	for index := range 12 {
		win := guessResult{userID: int64(index + 1), name: fmt.Sprintf("player%d", index), ms: int64(2000 - index*50)}
		if err := bot.saveGuessPoint(-1, win); err != nil {
			t.Fatal(err)
		}
	}
	if err := bot.saveGuessPoint(-1, guessResult{userID: 1, name: "renamed", ms: 4100}); err != nil {
		t.Fatal(err)
	}
	if err := bot.saveGuessPoint(2, guessResult{userID: 1, name: "private", ms: 23}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	bot.store = openStoreForTest(t, dir)
	scores, err := bot.guessLeaders(-1)
	if err != nil || len(scores) != 10 || scores[1] != (guessScore{Name: "renamed", Points: 2, BestMS: 2000}) {
		t.Fatal(scores, err)
	}
	if ranking := scores.ranking("zh", 2); !strings.HasPrefix(ranking, "1. renamed") || !strings.Contains(ranking, "2. player11") {
		t.Fatalf("unexpected tie-break order %q", ranking)
	}
	other, err := bot.guessLeaders(2)
	if err != nil || len(other) != 1 || other[1].Name != "private" {
		t.Fatal(other, err)
	}
	if got, err := bot.guessPlayerStanding(-1, 2); err != nil || got != (guessStanding{rank: 12, players: 12, points: 1, bestMS: 1950}) {
		t.Fatal("missing player outside top ten", got, err)
	}
}

func TestGuessStandingMatchesBothBackends(t *testing.T) {
	for _, bot := range []*TelegramBot{{}, {store: openStoreForTest(t, t.TempDir())}} {
		for _, id := range []int64{2, 3, 1, 3} {
			if err := bot.saveGuessPoint(-42, guessResult{userID: id, name: "player", ms: 1234}); err != nil {
				t.Fatal(err)
			}
		}
		for id, want := range map[int64]guessStanding{
			3: {rank: 1, players: 3, points: 2, bestMS: 1234}, 1: {rank: 2, players: 3, points: 1, bestMS: 1234},
			2: {rank: 3, players: 3, points: 1, bestMS: 1234}, 11: {},
		} {
			if got, err := bot.guessPlayerStanding(-42, id); err != nil || got != want {
				t.Fatal("inconsistent personal rank", id, got, want, err)
			}
		}
		if got, err := bot.guessPlayerStanding(-77, 1); err != nil || got != (guessStanding{}) {
			t.Fatal("scores crossed chat boundary", got, err)
		}
	}
}

func TestGuessLegacyScoreSnapshotAndImport(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	bot := &TelegramBot{stateFile: path}
	win := guessResult{userID: 12, name: "Alex", ms: 1340}
	if err := bot.saveGuessPoint(-3, win); err != nil {
		t.Fatal(err)
	}
	snapshot := bot.buildRuntimeStateSnapshot()
	if err := bot.saveGuessPoint(-3, win); err != nil {
		t.Fatal(err)
	}
	if snapshot.GuessScores[-3][12].Points != 1 {
		t.Fatal("score snapshot aliased mutable state")
	}
	if err := bot.saveRuntimeStateNow(); err != nil {
		t.Fatal(err)
	}
	payload, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	state, err := decodeRuntimeState(payload)
	if err != nil {
		t.Fatal(err)
	}
	restarted := &TelegramBot{}
	restarted.applyRuntimeState(&state)
	scores, err := restarted.guessLeaders(-3)
	if err != nil || scores[12].Points != 2 {
		t.Fatal(scores, err)
	}
	migrated := &TelegramBot{store: openStoreForTest(t, dir), stateFile: path}
	for range 2 {
		if err := migrated.importLegacyJSONIntoStore("", 10); err != nil {
			t.Fatal(err)
		}
		scores, err = migrated.guessLeaders(-3)
		if err != nil || scores[12].Points != 2 {
			t.Fatal(scores, err)
		}
	}
}
