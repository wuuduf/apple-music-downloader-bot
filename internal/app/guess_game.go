package app

import (
	"context"
	"errors"
	"math/rand/v2"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	guessTimeLimit  = 60 * time.Second
	guessNextDelay  = 5 * time.Second
	guessIdleLimit  = 110 * time.Second
	guessMaxGames   = 32
	guessMaxWorkers = 2
)

var errGuessBusy = errors.New("guess workers unavailable")

type guessManager struct {
	prefetching atomic.Bool
	mu          sync.Mutex
	access      guessAccess
	wg          sync.WaitGroup
	closed      bool
	workers     chan struct{}
	games       map[int64]*guessGame
	panels      map[string]guessPanel
	recaps      map[string]guessRecap
	history     map[int64]guessHistory
	catalog     map[string]guessCatalogEntry
	scores      map[int64]guessScores
}

type guessOptions struct {
	source int
	mode   string
	rounds int
}

type guessGame struct {
	// A normal stop cancels play but still sends the results. Revocation
	// cancels both play and any pending delivery of answers or results.
	accessID  int64
	accessCtx context.Context
	revoke    context.CancelFunc
	bot       *TelegramBot
	chatID    int64
	owner     int64
	lang      string
	options   guessOptions
	source    guessSource
	ctx       context.Context
	cancel    context.CancelFunc

	mu        sync.Mutex
	current   *guessRound
	waitingID int
	next      chan struct{}
	standings string
}

type guessRound struct {
	number   int
	voiceID  int
	song     guessSong
	start    time.Time
	deadline time.Time
	done     chan struct{}
	feedback time.Time
	result   guessResult
}

type guessResult struct {
	userID  int64
	name    string
	ms      int64
	skipped bool
}

func (manager *guessManager) active() int {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	return len(manager.games)
}

func (manager *guessManager) game(chatID int64) *guessGame {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	return manager.games[chatID]
}

func (manager *guessManager) stop() {
	manager.mu.Lock()
	manager.closed = true
	for _, game := range manager.games {
		game.revoke()
	}
	manager.mu.Unlock()
	manager.wg.Wait()
}

func (manager *guessManager) release(game *guessGame) {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	if manager.games[game.chatID] == game {
		delete(manager.games, game.chatID)
	}
}

func (bot *TelegramBot) startGuess(chat Chat, owner int64, options guessOptions, menuID int) string {
	chatID := chat.ID
	accessID := guessAccessID(chat, owner)
	lang := bot.getChatLanguage(chatID)
	if !guessEnabled() || !bot.isAllowedChat(chatID) || !bot.isAllowedUser(owner) {
		return guessText(lang, "猜歌不可用。", "Game unavailable.")
	}
	sources := guessSources(lang)
	if !options.valid(sources) {
		return guessText(lang, "设置失效，请重新发送 /guess", "Invalid settings. Send /guess again.")
	}
	if _, err := exec.LookPath(ffmpegBinary()); err != nil {
		return guessText(lang, "暂时不能出题，请管理员检查 FFmpeg。", "Ask the admin to check FFmpeg.")
	}
	manager := &bot.guess
	manager.mu.Lock()
	defer manager.mu.Unlock()
	if !manager.access.allows(accessID) {
		return bot.guessDenied(chat, owner)
	}
	if manager.games[chatID] != nil {
		return guessText(lang, "这里已经开局了，回复当前语音就能参与。", "Already playing. Reply to the current voice message.")
	}
	if manager.closed || bot.isShuttingDown() || len(manager.games) >= guessMaxGames {
		return guessText(lang, "当前对局已满，请稍后再试。", "Too many games right now. Try again later.")
	}
	if manager.games == nil {
		manager.games = make(map[int64]*guessGame)
		manager.workers = make(chan struct{}, guessMaxWorkers)
	}
	accessCtx, revoke := context.WithCancel(bot.shutdownContext())
	ctx, cancel := context.WithCancel(accessCtx)
	game := &guessGame{bot: bot, chatID: chatID, owner: owner, accessID: accessID, lang: lang, options: options,
		source: sources[options.source], accessCtx: accessCtx, revoke: revoke, ctx: ctx, cancel: cancel}
	manager.games[chatID] = game
	delete(manager.panels, autoDeleteKey(chatID, menuID))
	manager.wg.Add(1)
	go func() {
		defer manager.wg.Done()
		defer manager.release(game)
		defer revoke()
		runWithRecovery("guess game", func(error) {
			game.finish(game.text("猜歌中断，请重新发送 /guess。", "Game interrupted. Send /guess again."), guessSong{}, nil)
		}, func() { game.play(menuID) })
	}()
	return ""
}

func (game *guessGame) text(zh, en string) string {
	return guessText(game.lang, zh, en)
}

func (game *guessGame) finish(text string, song guessSong, tracks []guessTrack) {
	if game.accessCtx.Err() != nil {
		return
	}
	manager := &game.bot.guess
	text = strings.TrimSpace(text)
	keys := game.finalKeys(song, len(tracks) > 0)
	id, err := game.bot.sendMessageWithReplyContext(game.accessCtx, game.chatID, text, keys, 0)
	if err != nil {
		if game.accessCtx.Err() == nil {
			logWarnf("guess results failed chat=%d: %v", game.chatID, game.bot.sanitizeTelegramErr(err))
		}
		return
	}
	if id > 0 && len(tracks) > 0 {
		manager.mu.Lock()
		if manager.recaps == nil {
			manager.recaps = make(map[string]guessRecap)
		}
		manager.recaps[autoDeleteKey(game.chatID, id)] = guessRecap{owner: game.owner, options: game.options, lang: game.lang,
			summary: text, keys: keys, tracks: tracks}
		manager.mu.Unlock()
	}
}

type guessQuestion struct {
	song guessSong
	clip []byte
	rest []guessSong
	err  error
}

func (game *guessGame) prepare(deck []guessSong) guessQuestion {
	ctx, cancel := context.WithTimeout(game.ctx, 35*time.Second)
	defer cancel()
	workers := game.bot.guess.workers
	select {
	case workers <- struct{}{}:
		defer func() { <-workers }()
	case <-ctx.Done():
		return guessQuestion{err: ctx.Err(), rest: deck}
	}
	if ok, _ := game.bot.resourceGuard.allow(); !ok {
		return guessQuestion{err: errGuessBusy, rest: deck}
	}
	if len(deck) == 0 {
		songs, err := game.bot.guessPool(ctx, game.source)
		if err != nil {
			return guessQuestion{err: err}
		}
		deck = songs
		game.bot.guess.preferNewSongs(game.chatID, deck)
	}
	maxAttempts := 5
	if len(deck) > 0 && deck[0].file != "" {
		maxAttempts = 20
	}
	var lastErr error
	for attempt := 0; attempt < maxAttempts && len(deck) > 0; attempt++ {
		if ctx.Err() != nil {
			return guessQuestion{err: ctx.Err(), rest: deck}
		}
		song := deck[0]
		deck = deck[1:]
		clip, err := game.bot.guessClip(ctx, song, game.options.mode)
		if err == nil {
			return guessQuestion{song: song, clip: clip, rest: deck}
		}
		lastErr = err
	}
	return guessQuestion{err: lastErr, rest: deck}
}

func (game *guessGame) prefetch(deck []guessSong, number int) <-chan guessQuestion {
	manager := &game.bot.guess
	if number >= game.options.rounds || len(deck) == 0 || game.ctx.Err() != nil ||
		len(manager.workers) != 0 || !manager.prefetching.CompareAndSwap(false, true) {
		return nil
	}
	ready := make(chan guessQuestion, 1)
	go func() {
		defer close(ready)
		defer manager.prefetching.Store(false)
		runWithRecovery("guess prefetch", nil, func() {
			ready <- game.prepare(deck)
		})
	}()
	return ready
}

func (game *guessGame) takeQuestion(deck []guessSong, pending <-chan guessQuestion) guessQuestion {
	if pending != nil {
		if question, ok := <-pending; ok {
			if question.err == nil || len(question.rest) == 0 || game.ctx.Err() != nil {
				return question
			}
			deck = question.rest
		}
	}
	return game.prepare(deck)
}

func (game *guessGame) play(menuID int) {
	bot := game.bot
	if game.accessCtx.Err() != nil {
		return
	}
	loading := game.settings()
	if menuID > 0 {
		_ = bot.editMessageTextWithMode(game.ctx, game.chatID, menuID, loading, InlineKeyboardMarkup{InlineKeyboard: [][]InlineKeyboardButton{}}, false)
	} else {
		_, _ = bot.sendMessageWithReplyContext(game.ctx, game.chatID, loading, nil, 0)
	}

	var match guessMatch
	var deck, played []guessSong
	var pending <-chan guessQuestion
	defer func() {
		if pending != nil {
			game.cancel()
			<-pending
		}
	}()
	var reason string
	var lastSong guessSong
	for game.ctx.Err() == nil {
		if !bot.isAllowedChat(game.chatID) || !bot.isAllowedUser(game.owner) {
			return
		}
		if match.total > 0 && len(deck) == 0 {
			if game.options.rounds > 0 || len(played) < 2 {
				reason = game.text("本题库已出完。", "No more unique songs.")
				break
			}
			last := played[len(played)-1].id
			rand.Shuffle(len(played), func(first, second int) { played[first], played[second] = played[second], played[first] })
			if played[0].id == last {
				played[0], played[1] = played[1], played[0]
			}
			deck, played = played, nil
		}
		question := game.takeQuestion(deck, pending)
		pending = nil
		if game.ctx.Err() != nil {
			break
		}
		if len(question.clip) == 0 {
			if question.err != nil {
				logWarnf("guess preparation failed chat=%d: %v", game.chatID, bot.sanitizeTelegramErr(question.err))
			}
			if game.options.rounds == 0 && len(played) > 1 && len(question.rest) == 0 {
				deck = nil
				continue
			}
			reason = game.preparationProblem(question.err)
			break
		}
		song := question.song
		deck = question.rest
		round, err := game.ask(match.total+1, song, question.clip)
		if err != nil {
			if game.ctx.Err() == nil {
				logWarnf("guess sendVoice failed chat=%d: %v", game.chatID, bot.sanitizeTelegramErr(err))
				switch {
				case isTelegramRateLimitError(err):
					reason = game.text("Telegram 暂时限制发消息，请稍后再开局。", "Telegram rate limit reached. Try again later.")
				case errors.Is(err, context.DeadlineExceeded):
					reason = game.text("语音发送超时，请稍后再开局。", "Voice upload timed out. Try again later.")
				default:
					reason = game.text("语音发送失败，请检查 Bot 的语音发送权限。", "Voice upload failed. Check bot permissions.")
				}
			}
			break
		}
		bot.guess.rememberSong(game.chatID, song)
		played = append(played, song)
		pending = game.prefetch(deck, match.total+1)
		result := game.awaitAnswer(round)
		if result.userID == 0 && game.ctx.Err() != nil {
			result.skipped = true
		}
		match.record(song, result)
		var note string
		if result.userID > 0 {
			if err := bot.saveGuessPoint(game.chatID, result); err != nil {
				logErrorf("guess score save failed: %v", err)
				note = game.text("\n本题仅计入本局，累计积分保存失败。", "\nThis point could not be saved to the all-time board.")
			}
		}
		if game.accessCtx.Err() != nil {
			return
		}
		board := match.scores.ranking(game.lang, 5)
		game.mu.Lock()
		game.standings = board
		game.mu.Unlock()
		reveal := game.reveal(song, result) + note
		if game.ctx.Err() != nil || match.total == game.options.rounds || (len(deck) == 0 && (game.options.rounds > 0 || len(played) < 2)) {
			lastSong = song
			reason = reveal
			if game.ctx.Err() == nil && match.total != game.options.rounds {
				reason += game.text("\n本题库已出完。", "\nNo more unique songs.")
			}
			break
		}
		proceed, err := game.intermission(round.voiceID, reveal, board, song)
		if err != nil {
			if game.accessCtx.Err() != nil {
				return
			}
			logWarnf("guess reveal failed chat=%d: %v", game.chatID, bot.sanitizeTelegramErr(err))
			reason = reveal
			lastSong = song
			break
		}
		if !proceed {
			break
		}
	}
	if match.total > 0 {
		reason += "\n\n" + game.summary(&match)
	}
	if reason == "" {
		reason = game.text("已结束猜歌。", "Game ended.")
	}
	game.finish(reason, lastSong, match.tracks)
}

func (game *guessGame) ask(number int, song guessSong, clip []byte) (*guessRound, error) {
	ctx, cancel := context.WithTimeout(game.ctx, 25*time.Second)
	defer cancel()
	seconds := guessClipSeconds(game.options.mode)
	id, err := game.bot.sendGuessVoice(ctx, game.chatID, clip, seconds, game.caption(number), game.questionKeys())
	if err != nil {
		return nil, err
	}
	now := time.Now()
	round := &guessRound{number: number, voiceID: id, song: song, start: now, deadline: now.Add(guessTimeLimit), done: make(chan struct{})}
	game.mu.Lock()
	game.current = round
	game.mu.Unlock()
	return round, nil
}

func (game *guessGame) awaitAnswer(round *guessRound) guessResult {
	timer := time.NewTimer(time.Until(round.deadline))
	defer timer.Stop()
	select {
	case <-round.done:
	case <-timer.C:
	case <-game.ctx.Done():
	}
	game.mu.Lock()
	defer game.mu.Unlock()
	game.current = nil
	return round.result
}

func (game *guessGame) resolveLocked(result guessResult) {
	game.current.result = result
	close(game.current.done)
	game.current = nil
}

func (game *guessGame) intermission(voiceID int, reveal, board string, song guessSong) (bool, error) {
	text := reveal + "\n\n" + board
	if game.options.rounds > 0 {
		text += game.text("\n\n5 秒后自动进入下一题", "\n\nNext song in 5 seconds")
	} else {
		text += game.text("\n\n请发起人选择下一题或结束。", "\n\nHost, choose Next or End.")
	}
	id, err := game.bot.sendMessageWithReplyContext(game.accessCtx, game.chatID, text, game.betweenKeys(song), voiceID)
	if err != nil {
		return false, err
	}
	if id <= 0 {
		return false, errors.New("missing result message id")
	}
	return game.awaitNext(id), nil
}

func (game *guessGame) awaitNext(messageID int) bool {
	game.mu.Lock()
	next := make(chan struct{})
	game.next = next
	game.waitingID = messageID
	game.mu.Unlock()
	defer func() {
		game.mu.Lock()
		game.waitingID = 0
		game.next = nil
		game.mu.Unlock()
	}()
	delay := guessNextDelay
	if game.options.rounds == 0 {
		delay = guessIdleLimit
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-game.ctx.Done():
		return false
	case <-next:
		return true
	case <-timer.C:
		return game.options.rounds > 0
	}
}

func (bot *TelegramBot) handleGuessReply(message *Message) bool {
	game := bot.guess.game(message.Chat.ID)
	if game == nil || message.ReplyToMessage == nil {
		return false
	}
	userID := messageUserID(message)
	eligible := message.From != nil && !message.From.IsBot && guessAccessID(message.Chat, userID) == game.accessID && bot.canGuess(message.Chat, userID)
	game.mu.Lock()
	round := game.current
	if round == nil || message.ReplyToMessage.MessageID != round.voiceID {
		game.mu.Unlock()
		return false
	}
	now := time.Now()
	if !eligible || !now.Before(round.deadline) || game.ctx.Err() != nil {
		game.mu.Unlock()
		return true
	}
	verdict := round.song.answer.check(message.Text)
	if verdict == guessCorrect {
		game.resolveLocked(guessResult{userID: message.From.ID, name: guessPlayerName(message.From), ms: max(1, now.Sub(round.start).Milliseconds())})
		game.mu.Unlock()
		return true
	}
	feedback := (message.Chat.Type == "private" || verdict == guessInvalidFormat) && now.Sub(round.feedback) >= 3*time.Second
	if feedback {
		round.feedback = now
	}
	game.mu.Unlock()
	if feedback {
		text := game.text("再听听，答错不扣分。", "Try again. No penalty.")
		switch verdict {
		case guessInvalidFormat:
			text = game.text("请回复语音，格式为 歌手 - 歌名 或 歌手 / 歌名。", "Reply to the voice with artist - title or artist / title.")
		case guessOnlyArtist:
			text = game.text("歌手对了，再猜猜歌名。答错不扣分。", "Right artist! Try another title. No penalty.")
		case guessOnlyTitle:
			text = game.text("歌名对了，再猜猜歌手。答错不扣分。", "Right title! Try another artist. No penalty.")
		}
		_, _ = bot.sendMessageWithReplyContext(game.ctx, message.Chat.ID, text, nil, message.MessageID)
	}
	return true
}
