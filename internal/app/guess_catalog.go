package app

import (
	"cmp"
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wuuduf/applemusic-telegram-bot/utils/ampapi"
)

type guessSource struct {
	label    string
	store    string
	playlist string
	local    bool
}

func (source guessSource) fullTracks() bool {
	return source.local || strings.TrimSpace(Config.TelegramGuessAudioDir) != ""
}

type guessSong struct {
	id, store, artist, title, album, year, isrc string
	preview, file                               string
	answer                                      guessAnswer
}

type guessSongKey struct {
	artist, title string
}

func (song guessSong) key() guessSongKey {
	return guessSongKey{song.answer.artist, song.answer.title}
}

type guessHistory struct {
	recent  []guessSongKey
	updated time.Time
}

func (manager *guessManager) rememberSong(chatID int64, song guessSong) {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	const maxRecentChats = 512
	if manager.history == nil {
		manager.history = make(map[int64]guessHistory)
	}
	history, exists := manager.history[chatID]
	if !exists && len(manager.history) >= maxRecentChats {
		var oldest int64
		for id, entry := range manager.history {
			if oldest == 0 || entry.updated.Before(manager.history[oldest].updated) {
				oldest = id
			}
		}
		delete(manager.history, oldest)
	}
	if len(history.recent) == guessTrackLimit {
		history.recent = slices.Delete(history.recent, 0, 1)
	}
	history.recent = append(history.recent, song.key())
	history.updated = time.Now()
	manager.history[chatID] = history
}

func (manager *guessManager) preferNewSongs(chatID int64, deck []guessSong) {
	manager.mu.Lock()
	recent := slices.Clone(manager.history[chatID].recent)
	manager.mu.Unlock()
	if len(recent) == 0 || len(deck) < 2 {
		return
	}
	priority := make(map[guessSongKey]int, len(recent))
	for _, key := range recent {
		priority[key] = 1
	}
	priority[recent[len(recent)-1]] = 2
	slices.SortStableFunc(deck, func(left, right guessSong) int {
		return cmp.Compare(priority[left.key()], priority[right.key()])
	})
}

type guessCatalogEntry struct {
	songs   []guessSong
	expires time.Time
}

func guessSources(lang string) []guessSource {
	stores := make([]string, 0, 6)
	for _, raw := range Config.TelegramGuessStorefronts {
		if store := normalizeMetadataStorefront(raw); store != "" && !slices.Contains(stores, store) {
			stores = append(stores, store)
		}
		if len(stores) == 6 {
			break
		}
	}
	if len(stores) == 0 {
		stores = []string{"cn", "hk", "tw"}
	}
	var sources []guessSource
	if len(stores) > 1 {
		sources = append(sources, guessSource{label: guessText(lang, "热门混合", "Mix")})
	}
	for _, store := range stores {
		label := strings.ToUpper(store)
		if lang != telegramLanguageEn {
			switch store {
			case "cn":
				label = "大陆榜"
			case "hk":
				label = "香港榜"
			case "tw":
				label = "台湾榜"
			default:
				label += " 榜"
			}
		}
		sources = append(sources, guessSource{label: label, store: store})
	}
	for index, item := range Config.TelegramGuessPlaylists {
		if index == 8 {
			break
		}
		store, id := checkUrlPlaylist(strings.TrimSpace(item.URL))
		store = normalizeMetadataStorefront(store)
		id, err := normalizeMediaIdentifier(mediaTypePlaylist, id)
		if err != nil || store == "" {
			continue
		}
		name := guessLabel(item.Name, 16)
		if name == "" {
			name = fmt.Sprintf(guessText(lang, "歌单 %d", "Playlist %d"), index+1)
		}
		sources = append(sources, guessSource{label: name, store: store, playlist: id})
	}
	if strings.TrimSpace(Config.TelegramGuessLocalDir) != "" {
		sources = append(sources, guessSource{label: guessText(lang, "本地题库", "Local songs"), local: true})
	}
	return sources
}

func (bot *TelegramBot) guessCatalog(ctx context.Context, source guessSource) ([]guessSong, error) {
	key := source.store + ":" + source.playlist
	manager := &bot.guess
	manager.mu.Lock()
	cached := manager.catalog[key]
	manager.mu.Unlock()
	if time.Now().Before(cached.expires) {
		return cached.songs, nil
	}

	var tracks []ampapi.SongRespData
	token := bot.currentAppleToken()
	if source.playlist == "" {
		result, err := ampapi.ChartsPage(ctx, source.store, "songs", "", token, 50, 0)
		if err != nil {
			return nil, err
		}
		if result.Songs != nil {
			tracks = result.Songs.Data
		}
	} else {
		for page := 0; page < 5; page++ {
			result, err := ampapi.PlaylistTracksPage(ctx, source.store, source.playlist, "", token, 100, len(tracks))
			if err != nil {
				if len(tracks) == 0 {
					return nil, err
				}
				break
			}
			tracks = append(tracks, result.Data...)
			if result.Next == "" || len(result.Data) == 0 {
				break
			}
		}
	}

	songs := make([]guessSong, 0, len(tracks))
	for _, track := range tracks {
		if track.Type != "songs" {
			continue
		}
		id, err := normalizeMediaIdentifier(mediaTypeSong, track.ID)
		if err != nil {
			continue
		}
		attr := track.Attributes
		song := guessSong{id: id, store: source.store, artist: guessLabel(attr.ArtistName, 128),
			title: guessLabel(attr.Name, 160), album: guessLabel(attr.AlbumName, 80), isrc: strings.ToUpper(strings.TrimSpace(attr.Isrc))}
		if len(attr.ReleaseDate) >= 4 && mediaIDNumericRe.MatchString(attr.ReleaseDate[:4]) {
			song.year = attr.ReleaseDate[:4]
		}
		for _, preview := range attr.Previews {
			if validGuessPreview(preview.URL) {
				song.preview = preview.URL
				break
			}
		}
		song.answer = newGuessAnswer(attr.ArtistName, attr.Name)
		if song.answer.artist != "" && song.answer.title != "" {
			songs = append(songs, song)
		}
	}
	if len(songs) > 0 {
		manager.mu.Lock()
		if manager.catalog == nil {
			manager.catalog = make(map[string]guessCatalogEntry)
		}
		manager.catalog[key] = guessCatalogEntry{songs: songs, expires: time.Now().Add(10 * time.Minute)}
		manager.mu.Unlock()
	}
	return songs, nil
}

func (bot *TelegramBot) guessPool(ctx context.Context, source guessSource) ([]guessSong, error) {
	if source.local {
		return localGuessDeck(ctx, strings.TrimSpace(Config.TelegramGuessLocalDir))
	}
	sources := []guessSource{source}
	if source.store == "" {
		sources = nil
		for _, item := range guessSources(telegramLanguageZh) {
			if item.store != "" && item.playlist == "" {
				sources = append(sources, item)
			}
		}
	}
	catalogCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	type page struct {
		tracks []guessSong
		err    error
	}
	pages := make([]page, len(sources))
	var requests sync.WaitGroup
	for index, item := range sources {
		requests.Go(func() {
			runWithRecovery("guess catalog", func(err error) { pages[index].err = err }, func() {
				pages[index].tracks, pages[index].err = bot.guessCatalog(catalogCtx, item)
			})
		})
	}
	requests.Wait()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var songs []guessSong
	var lastErr error
	for _, result := range pages {
		if result.err != nil {
			lastErr = result.err
		}
		songs = append(songs, result.tracks...)
	}
	if len(songs) == 0 && lastErr != nil {
		return nil, lastErr
	}
	return guessDeck(songs, strings.TrimSpace(Config.TelegramGuessAudioDir)), nil
}

var guessAudioExtensions = []string{".m4a", ".mp3", ".flac", ".wav"}

func localGuessDeck(ctx context.Context, dir string) ([]guessSong, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var songs []guessSong
	for index, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := entry.Name()
		ext := filepath.Ext(name)
		if strings.HasPrefix(name, ".") || !entry.Type().IsRegular() || !slices.Contains(guessAudioExtensions, strings.ToLower(ext)) {
			continue
		}
		artist, title, ok := strings.Cut(strings.TrimSuffix(name, ext), " - ")
		if !ok {
			continue
		}
		answer := newGuessAnswer(artist, title)
		if answer.artist == "" || answer.title == "" {
			continue
		}
		songs = append(songs, guessSong{id: strconv.Itoa(index + 1), artist: guessLabel(artist, 128),
			title: guessLabel(title, 160), file: filepath.Join(dir, name), answer: answer})
	}
	return guessDeck(songs, ""), nil
}

func guessDeck(songs []guessSong, dir string) []guessSong {
	deck := make([]guessSong, 0, len(songs))
	seenID := make(map[string]bool)
	seenISRC := make(map[string]bool)
	seenAnswer := make(map[guessSongKey]bool)
	for _, song := range songs {
		core := song.key()
		if seenID[song.id] || song.isrc != "" && seenISRC[song.isrc] || seenAnswer[core] {
			continue
		}
		if dir != "" {
			for _, extension := range guessAudioExtensions {
				file := filepath.Join(dir, song.id+extension)
				if info, err := os.Lstat(file); err == nil && info.Mode().IsRegular() {
					song.file = file
					break
				}
			}
			if song.file == "" {
				continue
			}
		} else if song.preview == "" && song.file == "" {
			continue
		}
		seenID[song.id], seenISRC[song.isrc], seenAnswer[core] = true, true, true
		deck = append(deck, song)
	}
	rand.Shuffle(len(deck), func(first, second int) { deck[first], deck[second] = deck[second], deck[first] })
	return deck
}
