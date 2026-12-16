package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	guessRandom = "random"
	guessHard   = "hard"
	guessIntro  = "intro"
)

var (
	guessPeakPattern    = regexp.MustCompile(`max_volume:\s*(-?[0-9.]+|-inf) dB`)
	guessSilencePattern = regexp.MustCompile(`(?m)^\[[^\]]*silencedetect[^\]]*\].*\|\s*silence_duration:\s*([0-9.]+)`)
	errQuietGuessClip   = errors.New("guess clip is silent or too quiet")
	errShortGuessClip   = errors.New("audio too short for this round")
	errMissingGuessFile = errors.New("guess file is unavailable")
)

func guessClipSeconds(mode string) int {
	if mode == guessHard {
		return 5
	}
	return 15
}

func validGuessPreview(raw string) bool {
	address, err := url.Parse(raw)
	if err != nil || address.Scheme != "https" || address.User != nil || address.Port() != "" {
		return false
	}
	host := strings.ToLower(address.Hostname())
	return strings.HasSuffix(host, ".itunes.apple.com") || strings.HasSuffix(host, ".mzstatic.com")
}

func (bot *TelegramBot) fetchGuessPreview(ctx context.Context, raw, path string) error {
	if !validGuessPreview(raw) {
		return errors.New("invalid preview source")
	}
	client := *bot.appleHTTPClient()
	client.CheckRedirect = func(request *http.Request, via []*http.Request) error {
		if len(via) > 3 || !validGuessPreview(request.URL.String()) {
			return http.ErrUseLastResponse
		}
		return nil
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return err
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	const maxBytes = 8 << 20
	if response.StatusCode != http.StatusOK || response.ContentLength > maxBytes {
		return fmt.Errorf("preview unavailable (HTTP %d)", response.StatusCode)
	}
	var head [8]byte
	if _, err = io.ReadFull(response.Body, head[:]); err != nil || string(head[4:]) != "ftyp" {
		return errors.New("expected an M4A preview")
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	size, copyErr := io.Copy(file, io.LimitReader(io.MultiReader(bytes.NewReader(head[:]), response.Body), maxBytes+1))
	closeErr := file.Close()
	if size > maxBytes {
		return errors.New("oversized preview")
	}
	return errors.Join(copyErr, closeErr)
}

func guessClipStart(duration float64, mode string) (float64, error) {
	length := float64(guessClipSeconds(mode))
	if math.IsNaN(duration) || math.IsInf(duration, 0) || duration < length {
		return 0, errShortGuessClip
	}
	if mode == guessIntro {
		return 0, nil
	}
	return rand.Float64() * (duration - length), nil
}

func (bot *TelegramBot) guessClip(ctx context.Context, song guessSong, mode string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	dir, err := os.MkdirTemp("", "amdl-guess-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	input := song.file
	if input == "" {
		if mode == guessIntro || strings.TrimSpace(Config.TelegramGuessAudioDir) != "" {
			return nil, errors.New("full track required")
		}
		input = filepath.Join(dir, "sample.m4a")
		if err := bot.fetchGuessPreview(ctx, song.preview, input); err != nil {
			return nil, err
		}
	} else if info, err := os.Lstat(input); err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return nil, errMissingGuessFile
	}
	duration, err := getAudioDurationSeconds(ctx, input)
	if err != nil {
		return nil, err
	}
	start, err := guessClipStart(duration, mode)
	if err != nil {
		return nil, err
	}
	length := guessClipSeconds(mode)
	output := filepath.Join(dir, "clip.m4a")
	span := duration - float64(length)
	err = encodeGuessClip(ctx, input, output, start, length)
	if errors.Is(err, errQuietGuessClip) && mode != guessIntro && span >= 1 {
		other := math.Mod(start+span/2, span)
		err = encodeGuessClip(ctx, input, output, other, length)
	}
	if err != nil {
		return nil, err
	}
	actual, err := getAudioDurationSeconds(ctx, output)
	if err != nil || math.Abs(actual-float64(length)) > 0.15 {
		return nil, errors.New("incomplete audio clip")
	}
	return os.ReadFile(output)
}

func encodeGuessClip(ctx context.Context, input, output string, start float64, length int) error {
	result, err := runExternalCommand(ctx, ffmpegBinary(), "-nostdin", "-hide_banner", "-nostats", "-loglevel", "info", "-y",
		"-ss", strconv.FormatFloat(start, 'f', 3, 64), "-protocol_whitelist", "file", "-i", input,
		"-t", strconv.Itoa(length), "-map", "0:a:0", "-vn", "-map_metadata", "-1", "-map_metadata:s:a", "-1", "-map_chapters", "-1",
		"-af", "atrim=duration="+strconv.Itoa(length)+",aformat=channel_layouts=mono,silencedetect=noise=-50dB:d=1,volumedetect",
		"-ac", "1", "-ar", "24000", "-c:a", "aac", "-profile:a", "aac_low", "-b:a", "32k",
		"-movflags", "+faststart", output)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return fmt.Errorf("guess clip encoding failed (exit %d)", result.ExitCode)
	}
	peaks := guessPeakPattern.FindAllStringSubmatch(result.Stderr, -1)
	if len(peaks) == 0 {
		return errors.New("could not measure audio level")
	}
	peak, err := strconv.ParseFloat(peaks[len(peaks)-1][1], 64)
	if err != nil {
		return err
	}
	if peak < -55 {
		return errQuietGuessClip
	}
	var quietSeconds float64
	for _, match := range guessSilencePattern.FindAllStringSubmatch(result.Stderr, -1) {
		seconds, err := strconv.ParseFloat(match[1], 64)
		if err != nil {
			return err
		}
		quietSeconds += seconds
	}
	if quietSeconds >= float64(length)/2 {
		return errQuietGuessClip
	}
	return nil
}

func (bot *TelegramBot) sendGuessVoice(ctx context.Context, chatID int64, clip []byte, seconds int, caption string, keys InlineKeyboardMarkup) (int, error) {
	markup, err := json.Marshal(keys)
	if err != nil {
		return 0, err
	}
	fields := []multipartField{
		{"chat_id", strconv.FormatInt(chatID, 10)}, {"duration", strconv.Itoa(seconds)},
		{"caption", caption}, {"reply_markup", string(markup)}, {"protect_content", "true"},
	}
	contentType, prefix, suffix, err := buildMultipartSingleFileEnvelope(fields, "voice", "clip.m4a")
	if err != nil {
		return 0, err
	}
	id, err := bot.uploadGuessVoice(ctx, chatID, contentType, prefix, clip, suffix)
	if apiErr, ok := asTelegramAPIError(err); ok && apiErr.hasCode(http.StatusTooManyRequests) && apiErr.RetryAfter > 0 {
		if err := sleepWithContext(ctx, time.Duration(apiErr.RetryAfter)*time.Second); err != nil {
			return 0, err
		}
		return bot.uploadGuessVoice(ctx, chatID, contentType, prefix, clip, suffix)
	}
	return id, err
}

func (bot *TelegramBot) uploadGuessVoice(ctx context.Context, chatID int64, contentType string, prefix, clip, suffix []byte) (int, error) {
	if err := bot.waitTelegramSend(ctx, chatID); err != nil {
		return 0, err
	}
	body := io.MultiReader(bytes.NewReader(prefix), bytes.NewReader(clip), bytes.NewReader(suffix))
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, bot.apiURL("sendVoice"), body)
	if err != nil {
		return 0, err
	}
	request.Header.Set("Content-Type", contentType)
	request.ContentLength = int64(len(prefix) + len(clip) + len(suffix))
	response, err := bot.client.Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return 0, err
	}
	sent, err := decodeTelegramResponse[Message](bot, "sendVoice", response.StatusCode, response.Status, data, telegramAnswerErrorText("sendVoice"))
	if err != nil {
		return 0, err
	}
	if sent.MessageID <= 0 {
		return 0, errors.New("missing voice message id")
	}
	bot.scheduleAutoDeleteMessage(chatID, sent.MessageID, false)
	return sent.MessageID, nil
}
