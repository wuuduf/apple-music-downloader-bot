package ampapi

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
)

// SearchResp represents the top-level response from the search API.
type SearchResp struct {
	Results SearchResults `json:"results"`
}

// SearchResults contains the different types of search results.
type SearchResults struct {
	Songs   *SongResults   `json:"songs,omitempty"`
	Albums  *AlbumResults  `json:"albums,omitempty"`
	Artists *ArtistResults `json:"artists,omitempty"`
}

// SongResults contains a list of song search results.
type SongResults struct {
	Href string         `json:"href"`
	Next string         `json:"next"`
	Data []SongRespData `json:"data"`
}

// AlbumResults contains a list of album search results.
type AlbumResults struct {
	Href string          `json:"href"`
	Next string          `json:"next"`
	Data []AlbumRespData `json:"data"`
}

// ArtistResults contains a list of artist search results.
type ArtistResults struct {
	Href string `json:"href"`
	Next string `json:"next"`
	Data []struct {
		ID         string `json:"id"`
		Type       string `json:"type"`
		Href       string `json:"href"`
		Attributes struct {
			Name    string `json:"name"`
			Artwork struct {
				URL string `json:"url"`
			} `json:"artwork"`
			GenreNames []string `json:"genreNames"`
			URL        string   `json:"url"`
		} `json:"attributes"`
	} `json:"data"`
}

func catalogPage(ctx context.Context, path, language, token string, limit, offset int, query url.Values, result any) error {
	return doJSONWithRetry(ctx, token, result, func(token string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL(path), nil)
		if err != nil {
			return nil, err
		}
		setAppleMusicHeaders(req, token, "")
		if language != "" {
			query.Set("l", language)
		}
		if limit > 0 {
			query.Set("limit", fmt.Sprint(limit))
			query.Set("offset", fmt.Sprint(offset))
		}
		req.URL.RawQuery = query.Encode()
		return req, nil
	})
}

func ArtistProfile(ctx context.Context, storefront, id, language, token string) (*ArtistResults, error) {
	result := new(ArtistResults)
	path := fmt.Sprintf("/v1/catalog/%s/artists/%s", storefront, id)
	err := catalogPage(ctx, path, language, token, 0, 0, url.Values{}, result)
	return result, err
}

func ArtistAlbumsPage(ctx context.Context, storefront, id, language, token string, limit, offset int) (*AlbumResults, error) {
	result := new(AlbumResults)
	path := fmt.Sprintf("/v1/catalog/%s/artists/%s/albums", storefront, id)
	err := catalogPage(ctx, path, language, token, limit, offset, url.Values{}, result)
	return result, err
}

func ChartsPage(ctx context.Context, storefront, types, language, token string, limit, offset int) (SearchResults, error) {
	var response struct {
		Results struct {
			Albums []AlbumResults `json:"albums"`
			Songs  []SongResults  `json:"songs"`
		} `json:"results"`
	}
	path := fmt.Sprintf("/v1/catalog/%s/charts", storefront)
	err := catalogPage(ctx, path, language, token, limit, offset, url.Values{"types": {types}, "chart": {"most-played"}}, &response)
	var result SearchResults
	if len(response.Results.Albums) > 0 {
		result.Albums = &response.Results.Albums[0]
	}
	if len(response.Results.Songs) > 0 {
		result.Songs = &response.Results.Songs[0]
	}
	return result, err
}

// Search performs a search query against the Apple Music API.
func Search(storefront, term, types, language, token string, limit, offset int) (*SearchResp, error) {
	return SearchWithContext(context.Background(), storefront, term, types, language, token, limit, offset)
}

func SearchWithContext(ctx context.Context, storefront, term, types, language, token string, limit, offset int) (*SearchResp, error) {
	obj := new(SearchResp)
	err := doJSONWithRetry(ctx, token, obj, func(token string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL(fmt.Sprintf("/v1/catalog/%s/search", storefront)), nil)
		if err != nil {
			return nil, err
		}
		setAppleMusicHeaders(req, token, "")
		query := url.Values{}
		query.Set("term", term)
		query.Set("types", types)
		query.Set("limit", fmt.Sprintf("%d", limit))
		query.Set("offset", fmt.Sprintf("%d", offset))
		query.Set("l", language)
		req.URL.RawQuery = query.Encode()
		return req, nil
	})
	if err != nil {
		return nil, err
	}
	return obj, nil
}
