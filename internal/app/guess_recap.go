package app

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

const (
	guessTrackLimit = 20
	guessPageSize   = 5
)

type guessTrack struct {
	number int
	name   string
	url    string
}

type guessMatch struct {
	total, answered, skipped int
	scores                   guessScores
	fastest                  guessResult
	lastWinner               int64
	streak, bestStreak       int
	bestName                 string
	tracks                   []guessTrack
}

func (match *guessMatch) record(song guessSong, result guessResult) {
	match.total++
	if len(match.tracks) == guessTrackLimit {
		match.tracks = slices.Delete(match.tracks, 0, 1)
	}
	match.tracks = append(match.tracks, guessTrack{match.total, song.artist + " - " + song.title, song.musicURL()})
	if result.userID == 0 {
		match.lastWinner, match.streak = 0, 0
		if result.skipped {
			match.skipped++
		}
		return
	}
	if match.scores == nil {
		match.scores = make(guessScores)
	}
	match.scores.award(result)
	match.answered++
	if match.fastest.userID == 0 || result.ms < match.fastest.ms {
		match.fastest = result
	}
	if match.lastWinner != result.userID {
		match.lastWinner, match.streak = result.userID, 0
	}
	match.streak++
	if match.streak > match.bestStreak {
		match.bestName, match.bestStreak = result.name, match.streak
	}
}

type guessRecap struct {
	owner   int64
	options guessOptions
	lang    string
	summary string
	keys    InlineKeyboardMarkup
	tracks  []guessTrack
}

func (recap guessRecap) trackPage(page int) (string, InlineKeyboardMarkup, bool) {
	pages := (len(recap.tracks) + guessPageSize - 1) / guessPageSize
	if page < 0 || page >= pages {
		return "", InlineKeyboardMarkup{}, false
	}
	start := page * guessPageSize
	tracks := recap.tracks[start:min(start+guessPageSize, len(recap.tracks))]
	lang := recap.lang
	heading := guessText(lang, "本场歌单", "Track list")
	if recap.tracks[0].number > 1 {
		heading = guessText(lang, "最近 20 题", "Last 20 songs")
	}
	var text strings.Builder
	fmt.Fprintf(&text, "🎵 %s · %d / %d\n", heading, page+1, pages)
	var links, nav []InlineKeyboardButton
	for _, track := range tracks {
		fmt.Fprintf(&text, "\n%d. %s", track.number, track.name)
		if track.url != "" {
			links = append(links, InlineKeyboardButton{Text: "♫ " + strconv.Itoa(track.number), Url: track.url})
		}
	}
	var rows [][]InlineKeyboardButton
	if len(links) > 0 {
		text.WriteString(guessText(lang, "\n\n选曲号在 Apple Music 打开。", "\n\nChoose a track number to open Apple Music."))
		rows = append(rows, links)
	}
	if page > 0 {
		nav = append(nav, guessButton(guessText(lang, "‹ 上一页", "‹ Prev"), "tracks:"+strconv.Itoa(page-1), false))
	}
	nav = append(nav, guessButton(guessText(lang, "返回结算", "Results"), "results", false))
	if page+1 < pages {
		nav = append(nav, guessButton(guessText(lang, "下一页 ›", "Next ›"), "tracks:"+strconv.Itoa(page+1), false))
	}
	return text.String(), InlineKeyboardMarkup{InlineKeyboard: append(rows, nav)}, true
}

func (bot *TelegramBot) showGuessRecap(chat Chat, userID int64, messageID int, action, value string, answer func(string)) {
	chatID := chat.ID
	bot.guess.mu.Lock()
	recap, ok := bot.guess.recaps[autoDeleteKey(chatID, messageID)]
	bot.guess.mu.Unlock()
	if !ok {
		answer(guessText(bot.getChatLanguage(chatID), "结算已过期，请发送 /guess 开新局。", "Results expired. Send /guess to play."))
		return
	}
	text, keys := recap.summary, recap.keys
	switch action {
	case "again":
		if userID != recap.owner && !bot.isAdminUser(userID) {
			answer(guessText(recap.lang, "请发起人再开一局，或用 /guess 自己开局。", "Only the host or a bot admin can replay. Try /guess."))
			return
		}
		answer(bot.startGuess(chat, userID, recap.options, 0))
		return
	case "tracks":
		page, err := strconv.Atoi(value)
		text, keys, ok = recap.trackPage(page)
		if err != nil || !ok {
			answer(guessText(recap.lang, "没有这一页。", "No such page."))
			return
		}
	}
	answer("")
	if err := bot.editMessageText(chatID, messageID, text, keys); err != nil && !bot.isShuttingDown() {
		logWarnf("guess recap failed chat=%d: %v", chatID, bot.sanitizeTelegramErr(err))
	}
}
