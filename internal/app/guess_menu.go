package app

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

func guessText(lang, zh, en string) string {
	if lang == telegramLanguageEn {
		return en
	}
	return zh
}

func guessEnabled() bool {
	return Config.TelegramGuessEnabled == nil || *Config.TelegramGuessEnabled
}

func (options guessOptions) valid(sources []guessSource) bool {
	if options.source < 0 || options.source >= len(sources) || options.rounds < 0 || options.rounds > 20 {
		return false
	}
	return options.mode == guessRandom || options.mode == guessHard ||
		(options.mode == guessIntro && sources[options.source].fullTracks())
}

type guessPanel struct {
	owner   int64
	options guessOptions
}

func guessButton(label, action string, selected bool) InlineKeyboardButton {
	if selected {
		label = "✓ " + label
	}
	return InlineKeyboardButton{Text: label, CallbackData: "guess:" + action}
}

func guessModeLabel(lang, mode string) string {
	switch mode {
	case guessIntro:
		return guessText(lang, "前奏 15 秒", "Intro 15s")
	case guessHard:
		return guessText(lang, "困难 5 秒", "Hard 5s")
	default:
		return guessText(lang, "随机 15 秒", "Random 15s")
	}
}

func guessSetup(lang string, options guessOptions) (string, InlineKeyboardMarkup) {
	sources := guessSources(lang)
	text := guessText(lang, "🎧 听歌猜名\n回复题目语音，输入「歌手 - 歌名」。\n每题 60 秒，最先答对得 1 分。", "🎧 Guess the song\nReply to the voice with artist - title.\n60 seconds per song. First correct answer wins 1 point.")
	modes := []string{guessRandom, guessHard}
	if sources[options.source].fullTracks() {
		modes = append(modes, guessIntro)
		text += guessText(lang, "\n从本地完整歌曲截取，支持前奏。", "\nFull tracks with intro mode.")
	} else {
		text += guessText(lang, "\n从试听片段随机截取。", "\nRandom excerpts from previews.")
	}
	text += "\n\n" + guessText(lang, "题库 · ", "Pool · ") + sources[options.source].label
	var rows [][]InlineKeyboardButton
	var row []InlineKeyboardButton
	for index, source := range sources {
		row = append(row, guessButton(source.label, "source:"+strconv.Itoa(index), index == options.source))
		last := index == len(sources)-1
		nextSection := !last && (sources[index+1].local || source.playlist == "" && sources[index+1].playlist != "")
		if last || nextSection || source.store == "" || len(row) == 3 || source.playlist != "" && len(row) == 2 {
			rows = append(rows, row)
			row = nil
		}
	}
	for _, mode := range modes {
		row = append(row, guessButton(guessModeLabel(lang, mode), "mode:"+mode, mode == options.mode))
	}
	rows = append(rows, row)
	row = nil
	for _, rounds := range []int{5, 10, 20, 0} {
		label := fmt.Sprintf(guessText(lang, "%d 轮", "%d"), rounds)
		if rounds == 0 {
			label = guessText(lang, "无限", "Free")
		}
		row = append(row, guessButton(label, "rounds:"+strconv.Itoa(rounds), rounds == options.rounds))
	}
	rows = append(rows, row, []InlineKeyboardButton{
		guessButton(guessText(lang, "▶ 开始游戏", "▶ Start"), "start", false),
		{Text: guessText(lang, "累计榜", "All-time"), CallbackData: "guess:rank"},
	})
	return text, InlineKeyboardMarkup{InlineKeyboard: rows}
}

func (manager *guessManager) updatePanel(chatID int64, messageID int, owner int64, action, value string, sources []guessSource) (guessOptions, bool) {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	key := autoDeleteKey(chatID, messageID)
	panel, exists := manager.panels[key]
	if !exists || panel.owner != owner {
		return guessOptions{}, false
	}
	var err error
	switch action {
	case "source":
		panel.options.source, err = strconv.Atoi(value)
		if panel.options.mode == guessIntro && !panel.options.valid(sources) {
			panel.options.mode = guessRandom
		}
	case "mode":
		panel.options.mode = value
	case "rounds":
		panel.options.rounds, err = strconv.Atoi(value)
	case "start":
		return panel.options, value == "" && panel.options.valid(sources)
	default:
		return guessOptions{}, false
	}
	if err != nil || !panel.options.valid(sources) {
		return guessOptions{}, false
	}
	manager.panels[key] = panel
	return panel.options, true
}

func (bot *TelegramBot) handleGuessCommand(chat Chat, owner int64, args []string, replyToID int) {
	chatID := chat.ID
	lang := bot.getChatLanguage(chatID)
	reply := func(text string) { _ = bot.sendMessageWithReply(chatID, text, nil, replyToID) }
	if len(args) > 0 {
		switch strings.ToLower(args[0]) {
		case "access", "allow", "remove":
			reply(bot.guessAccessCommand(chat, owner, args))
			return
		}
	}
	if !guessEnabled() {
		reply(guessText(lang, "管理员已关闭猜歌。", "The admin disabled this game."))
		return
	}
	if !bot.canGuess(chat, owner) {
		reply(bot.guessDenied(chat, owner))
		return
	}
	game := bot.guess.game(chatID)
	arg := strings.ToLower(strings.Join(args, " "))
	switch arg {
	case "rank":
		scores, err := bot.guessLeaders(chatID)
		if err != nil {
			reply(guessText(lang, "暂时无法读取积分。", "Unable to load scores."))
			return
		}
		text := guessText(lang, "🏆 本聊天累计榜 · 积分和最快用时\n", "🏆 Chat leaderboard · points and best time\n") + scores.ranking(lang, 10)
		keys := InlineKeyboardMarkup{InlineKeyboard: [][]InlineKeyboardButton{{
			guessButton(guessText(lang, "我的成绩", "My stats"), "me", false),
		}}}
		_ = bot.sendMessageWithReply(chatID, text, keys, replyToID)
	case "stop", "next", "skip":
		if game == nil {
			reply(guessText(lang, "还没有开局，发送 /guess 开始。", "No game yet. Send /guess to play."))
			return
		}
		if message := game.control(owner, 0, arg); message != "" {
			reply(message)
		}
	case "":
		if game != nil {
			status, target := game.status()
			if target > 0 {
				replyToID = target
			}
			reply(status)
			return
		}
		options := guessOptions{mode: guessRandom, rounds: 10}
		text, keys := guessSetup(lang, options)
		id, err := bot.sendMessageWithReplyReturn(chatID, text, keys, replyToID)
		if err == nil && id > 0 {
			bot.guess.mu.Lock()
			if bot.guess.panels == nil {
				bot.guess.panels = make(map[string]guessPanel)
			}
			bot.guess.panels[autoDeleteKey(chatID, id)] = guessPanel{owner, options}
			bot.guess.mu.Unlock()
		}
	default:
		source := 0
		if arg == "local" || strings.HasPrefix(arg, "local ") {
			sources := guessSources(lang)
			source = len(sources) - 1
			if !sources[source].local {
				reply(guessText(lang, "管理员尚未配置本地题库。发送 /guess 选择其他题库。", "No local pool configured. Send /guess to choose a pool."))
				return
			}
			arg = strings.TrimSpace(strings.TrimPrefix(arg, "local"))
			if arg == "" {
				arg = "10"
			}
		}
		rounds, err := strconv.Atoi(arg)
		if arg == "free" {
			rounds = 0
		} else if err != nil || rounds < 1 || rounds > 20 {
			reply(guessText(lang, "用法：/guess [local] [1-20|free] 或 /guess [rank|skip|next|stop]", "Usage: /guess [local] [1-20|free] or /guess [rank|skip|next|stop]"))
			return
		}
		if message := bot.startGuess(chat, owner, guessOptions{source: source, mode: guessRandom, rounds: rounds}, 0); message != "" {
			reply(message)
		}
	}
}

func (bot *TelegramBot) handleGuessCallback(callback *CallbackQuery) {
	chatID, messageID := callback.Message.Chat.ID, callback.Message.MessageID
	userID := callbackUserID(callback)
	lang := bot.getChatLanguage(chatID)
	answer := func(text string) {
		if text == "" {
			_ = bot.answerCallbackQuery(callback.ID)
			return
		}
		_ = bot.postTelegramJSON(bot.operationContext(), "answerCallbackQuery", map[string]any{
			"callback_query_id": callback.ID, "text": guessLabelLines(text, 190),
		})
	}
	if !guessEnabled() || callback.From == nil || callback.From.IsBot || messageID <= 0 {
		answer(guessText(lang, "猜歌不可用。", "Game unavailable."))
		return
	}
	chat := callback.Message.Chat
	if !bot.canGuess(chat, userID) {
		answer(bot.guessDenied(chat, userID))
		return
	}
	bot.markMessageInteraction(chatID, messageID)
	action, value, _ := strings.Cut(strings.TrimPrefix(strings.TrimSpace(callback.Data), "guess:"), ":")
	switch action {
	case "source", "mode", "rounds", "start":
		options, ok := bot.guess.updatePanel(chatID, messageID, userID, action, value, guessSources(lang))
		if !ok {
			answer(guessText(lang, "请用自己的 /guess 面板设置游戏。", "Open your own panel with /guess."))
			return
		}
		if action == "start" {
			answer(bot.startGuess(chat, userID, options, messageID))
			return
		}
		answer("")
		text, keys := guessSetup(lang, options)
		_ = bot.editMessageText(chatID, messageID, text, keys)
	case "tracks", "results", "again":
		bot.showGuessRecap(chat, userID, messageID, action, value, answer)
	case "me":
		standing, err := bot.guessPlayerStanding(chatID, userID)
		switch {
		case err != nil:
			answer(guessText(lang, "暂时无法读取积分。", "Unable to load scores."))
		case standing.points == 0:
			answer(guessText(lang, "你在本聊天还没有得分，发送 /guess 开始。", "No points in this chat yet. Send /guess to play."))
		default:
			answer(fmt.Sprintf(guessText(lang, "本聊天排名 · 第 %d / %d 名\n累计 %d 分 · 最快 %.1f 秒", "Chat rank · %d of %d\n%d points · Best %.1fs"),
				standing.rank, standing.players, standing.points, float64(standing.bestMS)/1000))
		}
	case "rank", "menu":
		answer("")
		var args []string
		if action == "rank" {
			args = []string{"rank"}
		}
		bot.handleGuessCommand(chat, userID, args, messageID)
	default:
		if game := bot.guess.game(chatID); game != nil {
			answer(game.control(userID, messageID, action))
		} else {
			answer(guessText(lang, "本局已结束，发送 /guess 再来一局。", "Game over. Send /guess to play again."))
		}
	}
}

func guessLabelLines(text string, limit int) string {
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	return string([]rune(text)[:limit-1]) + "…"
}

func (game *guessGame) control(userID int64, messageID int, action string) string {
	game.mu.Lock()
	defer game.mu.Unlock()
	round := game.current
	expired := game.text("这道题已结束。", "This round is over.")
	if game.ctx.Err() != nil || (messageID != 0 && messageID != game.waitingID && (round == nil || messageID != round.voiceID)) {
		return expired
	}
	if action == "board" {
		if game.standings == "" {
			return game.text("还没有人得分", "No points yet")
		}
		return game.standings
	}
	if action == "hint" {
		if round == nil || !time.Now().Before(round.deadline) {
			return expired
		}
		return game.hint(round, time.Since(round.start))
	}
	if userID != game.owner && !game.bot.isAdminUser(userID) {
		return game.text("只有发起人或 Bot 管理员可以操作。", "Only the host or a bot admin can do that.")
	}
	switch action {
	case "stop":
		game.cancel()
	case "skip":
		if round == nil || !time.Now().Before(round.deadline) {
			return expired
		}
		game.resolveLocked(guessResult{skipped: true})
	case "next":
		if game.next == nil {
			return game.text("请等本题结束后再继续。", "Wait for this round to finish.")
		}
		close(game.next)
		game.next = nil
	default:
		return expired
	}
	return ""
}
