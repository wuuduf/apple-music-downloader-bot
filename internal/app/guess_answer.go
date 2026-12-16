package app

import (
	"fmt"
	"regexp"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/longbridgeapp/opencc"
	"golang.org/x/text/unicode/norm"
)

var guessSimplifier = sync.OnceValues(func() (*opencc.OpenCC, error) {
	return opencc.New("t2s")
})

func normalizeGuessText(value string) string {
	value = norm.NFKC.String(value)
	if strings.ContainsFunc(value, func(char rune) bool { return unicode.Is(unicode.Han, char) }) {
		if converter, err := guessSimplifier(); err == nil {
			if converted, err := converter.Convert(value); err == nil {
				value = converted
			}
		}
	}
	return value
}

func guessFold(value string) string {
	return compactGuessText(normalizeGuessText(value))
}

func compactGuessText(value string) string {
	return strings.Map(func(char rune) rune {
		switch {
		case unicode.IsSpace(char), unicode.Is(unicode.Cf, char), strings.ContainsRune("《》「」『』‘’“”\"'.,。!?:、", char):
			return -1
		case unicode.Is(unicode.Pd, char), char == '−':
			return '-'
		default:
			return unicode.ToLower(char)
		}
	}, value)
}

type guessAnswer struct {
	artist, title, fullTitle string
}

var guessTitleNote = regexp.MustCompile(`(?i)^(?:live(?: version| (?:at|in) .+)?|现场|现场版|演唱会版|(?:[12][0-9]{3} )?remaster(?:ed)?(?: [12][0-9]{3})?|(?:feat(?:uring)?|ft)(?:\. *| ).+)$`)

func newGuessAnswer(artist, title string) guessAnswer {
	title = strings.TrimSpace(normalizeGuessText(title))
	full := compactGuessText(title)
	for len(title) > 2 {
		var open byte
		switch title[len(title)-1] {
		case ')':
			open = '('
		case ']':
			open = '['
		}
		if open == 0 {
			break
		}
		index := strings.LastIndexByte(title, open)
		if index <= 0 || !guessTitleNote.MatchString(strings.Join(strings.Fields(title[index+1:len(title)-1]), " ")) {
			break
		}
		title = strings.TrimSpace(title[:index])
	}
	core := compactGuessText(title)
	if core == "" {
		core = full
	}
	return guessAnswer{artist: guessFold(artist), title: core, fullTitle: full}
}

type guessVerdict uint8

const (
	guessInvalidFormat guessVerdict = iota
	guessWrong
	guessOnlyArtist
	guessOnlyTitle
	guessCorrect
)

func (answer guessAnswer) check(raw string) guessVerdict {
	if len(raw) > 2048 || answer.artist == "" || answer.title == "" {
		return guessInvalidFormat
	}
	text := guessFold(raw)
	verdict := guessInvalidFormat
	for index, char := range text {
		if char != '-' && char != '/' || index == 0 || index == len(text)-1 {
			continue
		}
		artist := text[:index] == answer.artist
		title := text[index+1:] == answer.title || text[index+1:] == answer.fullTitle
		switch {
		case artist && title:
			return guessCorrect
		case artist:
			verdict = guessOnlyArtist
		case title && verdict != guessOnlyArtist:
			verdict = guessOnlyTitle
		case verdict == guessInvalidFormat:
			verdict = guessWrong
		}
	}
	return verdict
}

func guessLabel(value string, limit int) string {
	value = strings.Join(strings.Fields(value), " ")
	if utf8.RuneCountInString(value) > limit {
		return string([]rune(value)[:limit-1]) + "…"
	}
	return value
}

func guessPlayerName(user *User) string {
	if name := guessLabel(user.FirstName, 24); name != "" {
		return name
	}
	if name := guessLabel(user.Username, 24); name != "" {
		return "@" + name
	}
	return fmt.Sprintf("#%04d", user.ID%10000)
}
