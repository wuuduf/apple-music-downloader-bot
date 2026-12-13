package app

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/wuuduf/applemusic-telegram-bot/utils/ampapi"
)

type releaseState struct {
	Since   string          `json:"since"`
	Seen    map[string]bool `json:"seen"`
	Pending []miniCard      `json:"pending,omitempty"`
}

func (state *releaseState) observe(albums []miniCard, today string, initial bool) {
	for _, album := range albums {
		if !miniID.MatchString(album.ID) || state.Seen[album.ID] || album.Date > today {
			continue
		}
		if _, err := time.Parse(time.DateOnly, album.Date); err != nil {
			continue
		}
		if album.Date < state.Since {
			continue
		}
		state.Seen[album.ID] = true
		if !initial {
			state.Pending = append(state.Pending, album)
		}
	}
}

func (app *miniApp) fetchArtist(ctx context.Context, store, id string) (miniCard, error) {
	result, err := ampapi.ArtistProfile(ctx, store, id, app.bot.searchLanguage(), app.bot.currentAppleToken())
	if err != nil || len(result.Data) != 1 || result.Data[0].ID != id {
		return miniCard{}, miniCatalogError
	}
	attr := result.Data[0].Attributes
	return miniCard{Kind: "artist", ID: id, Storefront: store, Name: attr.Name,
		Artist: strings.Join(attr.GenreNames, " · "), Cover: miniArtwork(attr.Artwork.URL)}, nil
}

func (app *miniApp) fetchReleases(ctx context.Context, store, id string) ([]miniCard, error) {
	result, err := ampapi.ArtistAlbumsPage(ctx, store, id, app.bot.searchLanguage(), app.bot.currentAppleToken(), 50, 0)
	if err != nil {
		return nil, miniCatalogError
	}
	albums := make([]miniCard, 0, len(result.Data))
	for _, album := range result.Data {
		albums = append(albums, miniAlbumCard(store, album))
	}
	return albums, nil
}

func (app *miniApp) subscriptions(request *http.Request, owner int64) (any, error) {
	offset, err := miniOffset(request)
	if err != nil {
		return nil, err
	}
	return miniList[miniCard](app.db, `SELECT value FROM mini_subscriptions WHERE owner=? ORDER BY rowid DESC LIMIT ? OFFSET ?`, owner, offset)
}

func (app *miniApp) subscription(request *http.Request, owner int64) (any, error) {
	ctx := request.Context()
	store, id := request.URL.Query().Get("storefront"), request.PathValue("id")
	if !miniStore.MatchString(store) || !miniID.MatchString(id) {
		return nil, miniInvalid
	}
	if request.Method == http.MethodDelete {
		_, err := app.db.ExecContext(ctx, `DELETE FROM mini_subscriptions WHERE owner=? AND storefront=? AND artist=?`, owner, store, id)
		return map[string]bool{"subscribed": false}, err
	}
	var subscribed bool
	err := app.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM mini_subscriptions WHERE owner=? AND storefront=? AND artist=?)`, owner, store, id).Scan(&subscribed)
	if err != nil || request.Method != http.MethodPut || subscribed {
		return map[string]bool{"subscribed": subscribed}, err
	}
	artist, err := app.artist(ctx, store, id)
	if err != nil {
		return nil, err
	}
	albums, err := app.releases(ctx, store, id)
	if err != nil {
		return nil, err
	}
	state := releaseState{Since: time.Now().UTC().Format(time.DateOnly), Seen: make(map[string]bool)}
	state.observe(albums, state.Since, true)
	card, err := json.Marshal(artist)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(state)
	if err != nil {
		return nil, err
	}
	_, err = app.db.ExecContext(ctx, `INSERT INTO mini_subscriptions(owner,storefront,artist,generation,value,releases)
		VALUES(?,?,?,?,?,?) ON CONFLICT(owner,storefront,artist) DO NOTHING`, owner, store, id, rand.Text(), string(card), string(data))
	return map[string]bool{"subscribed": true}, err
}

type miniSubscription struct {
	owner      int64
	generation string
	artist     miniCard
	state      releaseState
}

func (app *miniApp) releaseGroups(ctx context.Context) (map[[2]string][]miniSubscription, error) {
	rows, err := app.db.QueryContext(ctx, `SELECT owner,generation,value,releases FROM mini_subscriptions`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	groups := make(map[[2]string][]miniSubscription)
	for rows.Next() {
		var sub miniSubscription
		var card, data []byte
		if err := rows.Scan(&sub.owner, &sub.generation, &card, &data); err != nil {
			return nil, err
		}
		if json.Unmarshal(card, &sub.artist) != nil || json.Unmarshal(data, &sub.state) != nil || sub.state.Seen == nil {
			logErrorf("invalid mini subscription state")
			continue
		}
		if app.permitted(sub.owner) {
			key := [2]string{sub.artist.Storefront, sub.artist.ID}
			groups[key] = append(groups[key], sub)
		}
	}
	return groups, rows.Err()
}

func (app *miniApp) checkReleases(ctx context.Context) error {
	groups, err := app.releaseGroups(ctx)
	if err != nil {
		return err
	}
	for key, subscribers := range groups {
		if err := ctx.Err(); err != nil {
			return err
		}
		fetchCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
		albums, err := app.releases(fetchCtx, key[0], key[1])
		cancel()
		if err != nil {
			logErrorf("mini release lookup failed for %s/%s: %v", key[0], key[1], err)
			albums = nil
		}
		for _, sub := range subscribers {
			sub.state.observe(albums, time.Now().UTC().Format(time.DateOnly), false)
			if len(sub.state.Pending) > 0 {
				if err := app.deliverReleases(ctx, sub); err != nil && ctx.Err() == nil {
					logErrorf("mini release notification failed for %s/%s: %v", key[0], key[1], err)
				}
			}
		}
	}
	return ctx.Err()
}

func (app *miniApp) deliverReleases(ctx context.Context, sub miniSubscription) error {
	for {
		data, err := json.Marshal(sub.state)
		if err != nil {
			return err
		}
		result, err := app.db.ExecContext(ctx, `UPDATE mini_subscriptions SET releases=?
			WHERE owner=? AND storefront=? AND artist=? AND generation=?`, string(data), sub.owner, sub.artist.Storefront, sub.artist.ID, sub.generation)
		if err != nil {
			return err
		}
		if count, err := result.RowsAffected(); err != nil || count == 0 || len(sub.state.Pending) == 0 || !app.permitted(sub.owner) || ctx.Err() != nil {
			return err
		}
		album := sub.state.Pending[0]
		text := fmt.Sprintf("新发行 · %s\n《%s》 · %s\nhttps://music.apple.com/%s/album/%s",
			sub.artist.Name, album.Name, album.Date, sub.artist.Storefront, album.ID)
		if err := app.notify(sub.owner, text, nil); err != nil {
			return err
		}
		sub.state.Pending = sub.state.Pending[1:]
	}
}
