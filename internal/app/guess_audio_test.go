package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func makeGuessSample(t *testing.T, dir, id string, seconds int) string {
	t.Helper()
	for _, program := range []string{ffmpegBinary(), "ffprobe"} {
		if _, err := exec.LookPath(program); err != nil {
			t.Skipf("audio integration test requires %s", program)
		}
	}
	file := filepath.Join(dir, id+".m4a")
	_, err := runExternalCommand(t.Context(), ffmpegBinary(), "-nostdin", "-v", "error", "-f", "lavfi",
		"-i", fmt.Sprintf("sine=frequency=440:duration=%d", seconds), "-c:a", "aac", "-ac", "2", "-b:a", "128k",
		"-metadata", "title=secret-title", "-metadata", "artist=secret-artist", "-metadata", "album=secret-album", file)
	if err != nil {
		t.Fatal(err)
	}
	return file
}

func verifyGuessAudio(t *testing.T, data []byte, seconds int) {
	t.Helper()
	if bytes.Contains(data, []byte("secret-")) || len(data) < 1000 || len(data) > seconds*6500 {
		t.Fatalf("bad clip size or leaked tags, %d bytes", len(data))
	}
	path := filepath.Join(t.TempDir(), "out.m4a")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	result, err := runExternalCommand(t.Context(), "ffprobe", "-v", "error", "-show_streams", "-show_format", "-of", "json", path)
	if err != nil {
		t.Fatal(err)
	}
	var probe struct {
		Streams []struct {
			Codec    string `json:"codec_name"`
			Profile  string
			Channels int
			Rate     string `json:"sample_rate"`
			Bitrate  string `json:"bit_rate"`
			Duration string
		}
	}
	if err := json.Unmarshal([]byte(result.Stdout), &probe); err != nil || len(probe.Streams) != 1 {
		t.Fatalf("bad probe: %s %v", result.Stdout, err)
	}
	stream := probe.Streams[0]
	duration, err := strconv.ParseFloat(stream.Duration, 64)
	bitrate, parseErr := strconv.Atoi(stream.Bitrate)
	if stream.Codec != "aac" || stream.Profile != "LC" || stream.Channels != 1 || stream.Rate != "24000" ||
		err != nil || math.Abs(duration-float64(seconds)) > 0.15 || parseErr != nil || bitrate < 20000 || bitrate > 45000 {
		t.Fatalf("unexpected audio stream: %+v", stream)
	}
	t.Logf("AAC-%s %s Hz mono, %d bps, %.3f s, %d bytes", stream.Profile, stream.Rate, bitrate, duration, len(data))
}

func TestGuessClipStart(t *testing.T) {
	for _, value := range []float64{0, 14.99, -1, math.NaN(), math.Inf(1)} {
		if _, err := guessClipStart(value, guessRandom); err == nil {
			t.Fatalf("accepted duration %.2f", value)
		}
	}
	for _, mode := range []string{guessRandom, guessHard, guessIntro} {
		if offset, err := guessClipStart(float64(guessClipSeconds(mode)), mode); err != nil || offset != 0 {
			t.Fatal("exact-length track", offset, err)
		}
		distinct := map[float64]bool{}
		for range 100 {
			offset, err := guessClipStart(213, mode)
			if err != nil || offset < 0 || offset > float64(213-guessClipSeconds(mode)) || mode == guessIntro && offset != 0 {
				t.Fatal(mode, offset, err)
			}
			distinct[offset] = true
		}
		if mode != guessIntro && len(distinct) == 1 {
			t.Fatal("offset never varied")
		}
	}
}

func TestGuessAudioEncodingAndIsolation(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	withConfigForTest(t, func() { Config.TelegramGuessAudioDir = dir })
	bot := &TelegramBot{}
	song := guessSong{file: makeGuessSample(t, dir, "10000", 27)}
	for _, mode := range []string{guessRandom, guessIntro, guessHard} {
		clip, err := bot.guessClip(t.Context(), song, mode)
		if err != nil {
			t.Fatal(mode, err)
		}
		verifyGuessAudio(t, clip, guessClipSeconds(mode))
	}
	short := guessSong{file: makeGuessSample(t, dir, "10001", 4)}
	if _, err := bot.guessClip(t.Context(), short, guessRandom); err == nil {
		t.Fatal("accepted a four-second input")
	}
	if _, err := bot.guessClip(t.Context(), guessSong{preview: "https://audio-ssl.itunes.apple.com/song.m4a"}, guessRandom); err == nil {
		t.Fatal("local-only game used a remote preview")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := bot.guessClip(ctx, song, guessRandom); err == nil {
		t.Fatal("canceled clip succeeded")
	}
	found, err := filepath.Glob(filepath.Join(dir, "amdl-guess-*"))
	if err != nil || len(found) > 0 {
		t.Fatal("temporary data left behind", found, err)
	}
}

func TestGuessSilentClips(t *testing.T) {
	dir := t.TempDir()
	valid := makeGuessSample(t, dir, "valid", 24)
	quiet := filepath.Join(dir, "quiet.wav")
	_, err := runExternalCommand(t.Context(), ffmpegBinary(), "-nostdin", "-v", "error", "-f", "lavfi",
		"-i", "anullsrc=r=24000:cl=mono:d=32", quiet)
	if err != nil {
		t.Fatal(err)
	}
	bot := &TelegramBot{}
	for _, mode := range []string{guessRandom, guessIntro, guessHard} {
		if clip, err := bot.guessClip(t.Context(), guessSong{file: quiet}, mode); !errors.Is(err, errQuietGuessClip) || len(clip) != 0 {
			t.Fatalf("%s: expected a rejected silent clip, got %d bytes, %v", mode, len(clip), err)
		}
	}
	bot.guess.workers = make(chan struct{}, 2)
	game := &guessGame{bot: bot, ctx: t.Context(), options: guessOptions{mode: guessIntro}}
	removed := filepath.Join(dir, "gone.mp3")
	link := filepath.Join(dir, "link.m4a")
	if err := os.Symlink(valid, link); err != nil {
		t.Logf("symlink case unavailable: %v", err)
	} else if _, err := bot.guessClip(t.Context(), guessSong{file: link}, guessRandom); !errors.Is(err, errMissingGuessFile) {
		t.Fatal("accepted a link swapped into the local pool", err)
	}
	short := makeGuessSample(t, dir, "short", 3)
	question := game.prepare([]guessSong{{file: quiet}, {file: link}, {file: removed}, {file: short}, {file: removed}, {file: valid}})
	if question.err != nil || question.song.file != valid || len(question.rest) != 0 {
		t.Fatal("bad track consumed a round or stopped play", question.err)
	}
	verifyGuessAudio(t, question.clip, 15)
	empty := game.prepare([]guessSong{{file: short}})
	if !errors.Is(empty.err, errShortGuessClip) || !strings.Contains(game.preparationProblem(empty.err), "15 秒") {
		t.Fatal("expected a useful duration error", empty.err)
	}
}

func TestGuessLongQuietIntro(t *testing.T) {
	dir := t.TempDir()
	source := makeGuessSample(t, dir, "tone", 25)
	file := filepath.Join(dir, "quiet-start.wav")
	_, err := runExternalCommand(t.Context(), ffmpegBinary(), "-nostdin", "-v", "error", "-i", source,
		"-af", "adelay=12000:all=1", "-ac", "1", "-ar", "24000", file)
	if err != nil {
		t.Fatal(err)
	}
	bot := &TelegramBot{}
	song := guessSong{file: file}
	if _, err := bot.guessClip(t.Context(), song, guessIntro); !errors.Is(err, errQuietGuessClip) {
		t.Fatalf("sent an intro with only three audible seconds: %v", err)
	}
	for _, mode := range []string{guessRandom, guessHard} {
		clip, err := bot.guessClip(t.Context(), song, mode)
		if err != nil {
			t.Fatal("missed usable music after silence", err)
		}
		verifyGuessAudio(t, clip, guessClipSeconds(mode))
	}
}

type guessVoiceTransport func(*http.Request) (*http.Response, error)

func (transport guessVoiceTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return transport(request)
}

func TestGuessVoiceRetry(t *testing.T) {
	const limited = `{"ok":false,"error_code":429,"parameters":{"retry_after":2}}`
	const accepted = `{"ok":true,"result":{"message_id":19}}`
	for _, test := range []struct {
		name          string
		status        int
		first, second string
		attempts      int
		delay         time.Duration
		cancel        bool
	}{
		{"retry once", 429, limited, accepted, 2, 2 * time.Second, false},
		{"still limited", 200, limited, limited, 2, 2 * time.Second, false},
		{"no explicit delay", 429, `{"ok":false,"description":"retry after 2"}`, "", 1, 0, false},
		{"uncertain result", 502, "bad gateway", "", 1, 0, false},
		{"cancel wait", 429, limited, "", 1, time.Second, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				var original []byte
				calls := 0
				transport := guessVoiceTransport(func(request *http.Request) (*http.Response, error) {
					calls++
					defer request.Body.Close()
					body, err := io.ReadAll(request.Body)
					if err != nil || !bytes.Contains(body, []byte("quiz audio")) || int64(len(body)) != request.ContentLength {
						t.Fatal("invalid request body", err)
					}
					code, response := test.status, test.first
					if calls == 1 {
						original = body
					} else {
						if !bytes.Equal(body, original) || calls > 2 {
							t.Fatal("unexpected replay")
						}
						code, response = 200, test.second
					}
					return &http.Response{StatusCode: code, Status: http.StatusText(code), Body: io.NopCloser(strings.NewReader(response))}, nil
				})
				bot := &TelegramBot{apiBase: "https://telegram.invalid", client: &http.Client{Transport: transport}}
				defer bot.clearAllAutoDeleteMessages()
				ctx := t.Context()
				if test.cancel {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, time.Second)
					defer cancel()
				}
				id, err := bot.sendGuessVoice(ctx, 42, []byte("quiz audio"), 15, "caption", InlineKeyboardMarkup{})
				if calls != test.attempts || time.Since(start) != test.delay || (err == nil) != (test.second == accepted) ||
					(err == nil && id != 19) || (test.cancel && !errors.Is(err, context.DeadlineExceeded)) {
					t.Fatalf("calls=%d elapsed=%s message=%d err=%v", calls, time.Since(start), id, err)
				}
			})
		})
	}
}

func TestGuessPreviewRestrictions(t *testing.T) {
	for _, raw := range []string{"http://audio-ssl.itunes.apple.com/1", "https://host.invalid/test", "file:///tmp/test", "https://i.mzstatic.com:4444/1", "https://user@i.mzstatic.com/test", "https://i.mzstatic.com.fake/test"} {
		if validGuessPreview(raw) {
			t.Fatal("unexpected source", raw)
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Authorization") != "" || request.Header.Get("Media-User-Token") != "" {
			t.Error("preview request included credentials")
		}
		switch request.URL.Path {
		case "/location":
			http.Redirect(writer, request, "https://test.invalid/unexpected", http.StatusFound)
		case "/bad":
			_, _ = writer.Write([]byte("not an audio file"))
		case "/large":
			writer.Header().Set("Content-Length", "999999999")
			writer.WriteHeader(http.StatusOK)
		default:
			t.Error("unexpected redirect followed")
		}
	}))
	defer server.Close()
	bot := &TelegramBot{appleClient: &http.Client{Transport: hostRewriteTransport{target: server.URL}}}
	for _, name := range []string{"location", "bad", "large"} {
		err := bot.fetchGuessPreview(t.Context(), "https://audio-ssl.itunes.apple.com/"+name, filepath.Join(t.TempDir(), "sample.m4a"))
		if err == nil {
			t.Fatal("accepted", name)
		}
	}
}

func TestGuessDeckDeduplicatesAfterSourceFiltering(t *testing.T) {
	const raw = "https://audio-ssl.itunes.apple.com/track.m4a"
	songs := []guessSong{
		{id: "1", isrc: "AB", answer: newGuessAnswer("a", "one")},
		{id: "2", isrc: "AB", answer: newGuessAnswer("a", "one"), preview: raw},
		{id: "3", isrc: "AB", answer: newGuessAnswer("a", "another"), preview: raw},
		{id: "4", isrc: "CD", answer: newGuessAnswer("a", "one"), preview: raw},
		{id: "2", answer: newGuessAnswer("b", "two"), preview: raw},
		{id: "5", answer: newGuessAnswer("b", "two"), preview: raw},
		{id: "6", answer: newGuessAnswer("c", "three"), preview: raw},
	}
	deck := guessDeck(songs, "")
	if len(deck) != 3 {
		t.Fatal(deck)
	}
	for _, song := range deck {
		if !strings.Contains("256", song.id) {
			t.Fatal("wrong duplicate retained", song.id)
		}
	}
	dir := t.TempDir()
	writeSizedFileForTest(t, dir, "1.wav", 4)
	writeSizedFileForTest(t, dir, "4.m4a", 4)
	deck = guessDeck(songs, dir)
	if len(deck) != 1 || deck[0].id != "1" || filepath.Base(deck[0].file) != "1.wav" {
		t.Fatal(deck)
	}
}
