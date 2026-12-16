package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

func (game *guessGame) preparationProblem(err error) string {
	switch {
	case errors.Is(err, errGuessBusy):
		return game.text("服务器暂时繁忙，请稍后再开局。", "Server busy. Please try again later.")
	case errors.Is(err, context.DeadlineExceeded):
		return game.text("准备题目超时，请稍后重试或换一个题库。", "Clip preparation timed out. Try again or choose another pool.")
	case errors.Is(err, errQuietGuessClip), errors.Is(err, errShortGuessClip):
		return fmt.Sprintf(game.text("找不到足够长的有声片段。请换题库或提供至少 %d 秒的音频。", "No audible clip long enough. Choose another pool or provide at least %d seconds of audio."), guessClipSeconds(game.options.mode))
	case errors.Is(err, errMissingGuessFile):
		return game.text("本地音频已移除或无法读取，请检查题库目录。", "Local files are missing or unreadable. Check the pool directory.")
	case err == nil && game.source.local:
		return game.text("本地题库没有可用歌曲。请检查目录，文件名应为「歌手 - 歌名.m4a」。", "No local songs found. Use filenames like Artist - Title.m4a.")
	case err == nil && game.source.fullTracks():
		return game.text("题库中没有匹配的本地音频，请检查歌曲 ID 和文件名。", "No matching local files. Check the song IDs and filenames.")
	case err == nil:
		return game.text("没有可用的试听歌曲，请换一个题库。", "No playable songs. Choose another pool.")
	case game.source.local:
		return game.text("无法读取本地题库，请检查目录权限、音频格式和 FFmpeg。", "Check local directory access, audio format and FFmpeg.")
	default:
		return game.text("出题失败，请检查题库、音源和 FFmpeg 后重试。", "Could not prepare a clip. Check the pool, audio and FFmpeg.")
	}
}

func (game *guessGame) settings() string {
	rounds := game.text("无限", "Free play")
	if game.options.rounds > 0 {
		rounds = fmt.Sprintf(game.text("%d 轮", "%d rounds"), game.options.rounds)
	}
	return strings.Join([]string{"🎧 " + game.source.label, guessModeLabel(game.lang, game.options.mode), rounds}, " · ") +
		game.text("\n/guess 查看进度，发起人可用 /guess stop 结束。", "\nCheck progress with /guess. The host can end with /guess stop.")
}

func (game *guessGame) roundLabel(number int) string {
	if game.options.rounds > 0 {
		return fmt.Sprintf(game.text("第 %d / %d 题", "Round %d / %d"), number, game.options.rounds)
	}
	return fmt.Sprintf(game.text("第 %d 题", "Round %d"), number)
}

func (game *guessGame) status() (string, int) {
	game.mu.Lock()
	defer game.mu.Unlock()
	if game.ctx.Err() != nil {
		return game.text("正在结算本局。", "Finishing this game."), 0
	}
	if round := game.current; round != nil {
		seconds := max(0, (time.Until(round.deadline)+time.Second-1)/time.Second)
		return game.roundLabel(round.number) + fmt.Sprintf(game.text(" · 还剩 %d 秒\n回复上方语音，输入「歌手 - 歌名」。",
			" · %d seconds left\nReply to the voice above with artist - title."), seconds), round.voiceID
	}
	if game.waitingID > 0 {
		if game.options.rounds == 0 {
			return game.text("等待发起人选择 /guess next 继续或 /guess stop 结束。", "Waiting for the host to choose /guess next or /guess stop."), game.waitingID
		}
		return game.text("即将自动进入下一题。", "The next song starts shortly."), game.waitingID
	}
	return game.text("正在准备题目，请稍等。", "Preparing a clip. Please wait."), 0
}

func (game *guessGame) caption(number int) string {
	return "🎧 " + game.roundLabel(number) + game.text(" · 限时 60 秒\n请回复这条语音，输入「歌手 - 歌名」或「歌手 / 歌名」。",
		" · 60 seconds\nReply to this voice with artist - title or artist / title.")
}

func (game *guessGame) questionKeys() InlineKeyboardMarkup {
	return InlineKeyboardMarkup{InlineKeyboard: [][]InlineKeyboardButton{
		{{Text: game.text("提示", "Hint"), CallbackData: "guess:hint"},
			{Text: game.text("本局榜", "Scores"), CallbackData: "guess:board"}},
		{{Text: game.text("跳过", "Skip"), CallbackData: "guess:skip"},
			{Text: game.text("结束游戏", "End game"), CallbackData: "guess:stop"}},
	}}
}

func (game *guessGame) hint(round *guessRound, elapsed time.Duration) string {
	artist := round.song.artist
	first, _ := utf8.DecodeRuneInString(artist)
	title := []rune(round.song.answer.title)
	text := fmt.Sprintf(game.text("歌手以「%c」开头，歌名主体有 %d 个字符。", "Artist starts with %c. Core title length: %d."), first, len(title))
	if elapsed < guessTimeLimit/3 {
		return text + game.text("\n第 20 秒起可查看歌名线索。", "\nTitle clue available after 20s.")
	}
	lastHint := elapsed >= 2*guessTimeLimit/3
	for index := range title {
		if index == 0 && len(title) > 1 || lastHint && len(title) >= 4 && index == len(title)-1 {
			continue
		}
		title[index] = '•'
	}
	if lastHint {
		text = game.text("歌手 · ", "Artist · ") + guessLabel(artist, 48)
	}
	text += game.text("\n歌名 · ", "\nTitle · ") + guessLabel(string(title), 40)
	if round.song.year != "" {
		text += " · " + round.song.year
	}
	if !lastHint {
		text += game.text("\n第 40 秒起可查看歌手。", "\nArtist available after 40s.")
	}
	return text
}

func (game *guessGame) reveal(song guessSong, result guessResult) string {
	headline := game.text("⏱ 时间到", "⏱ Time's up")
	if result.userID != 0 {
		headline = fmt.Sprintf(game.text("🎉 %s 答对了！+1 分 · %.1f 秒", "🎉 %s got it! +1 point · %.1fs"), result.name, float64(result.ms)/1000)
	} else if result.skipped {
		headline = game.text("已跳过", "Skipped")
	}
	text := headline + "\n🎵 " + song.artist + " - " + song.title
	if album := strings.Trim(strings.Join([]string{song.album, song.year}, " · "), " ·"); album != "" {
		text += "\n" + album
	}
	return text
}

func (song guessSong) musicURL() string {
	if song.store == "" || song.id == "" {
		return ""
	}
	return "https://music.apple.com/" + song.store + "/song/" + song.id
}

func (game *guessGame) withSongLink(rows [][]InlineKeyboardButton, song guessSong) InlineKeyboardMarkup {
	if link := song.musicURL(); link != "" {
		rows = append(rows, []InlineKeyboardButton{{Text: game.text("在 Apple Music 打开", "Open in Apple Music"), Url: link}})
	}
	return InlineKeyboardMarkup{InlineKeyboard: rows}
}

func (game *guessGame) betweenKeys(song guessSong) InlineKeyboardMarkup {
	return game.withSongLink([][]InlineKeyboardButton{
		{{Text: game.text("下一题", "Next"), CallbackData: "guess:next"},
			{Text: game.text("结束游戏", "End game"), CallbackData: "guess:stop"}},
	}, song)
}

func (game *guessGame) summary(match *guessMatch) string {
	text := fmt.Sprintf(game.text("🏆 本局结束 · 共 %d 题\n答对 %d　超时 %d　跳过 %d", "🏆 Game over · %d rounds\nSolved %d · Timeouts %d · Skipped %d"),
		match.total, match.answered, match.total-match.answered-match.skipped, match.skipped)
	if match.answered > 0 {
		text += fmt.Sprintf(game.text("\n最快答对 · %s　%.1f 秒", "\nFastest · %s   %.1fs"), match.fastest.name, float64(match.fastest.ms)/1000)
		if match.bestStreak > 1 {
			text += fmt.Sprintf(game.text("\n最高连对 · %s　%d 题", "\nBest streak · %s   %d"), match.bestName, match.bestStreak)
		}
		text += game.text("\n\n本局排名 · 积分和最快用时\n", "\n\nScores · points and best time\n") + match.scores.ranking(game.lang, 10)
	}
	return text
}

func (game *guessGame) finalKeys(song guessSong, played bool) InlineKeyboardMarkup {
	rows := [][]InlineKeyboardButton{{
		{Text: game.text("重新选题", "New setup"), CallbackData: "guess:menu"},
		{Text: game.text("累计榜", "All-time"), CallbackData: "guess:rank"},
	}}
	if played {
		rows = append(rows, []InlineKeyboardButton{
			{Text: game.text("本场歌单", "Track list"), CallbackData: "guess:tracks:0"},
			{Text: game.text("原设置再来", "Play again"), CallbackData: "guess:again"},
		})
	}
	return game.withSongLink(rows, song)
}
