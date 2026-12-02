package sync

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

var listMediaItemsURL = "https://photoslibrary.googleapis.com/v1/mediaItems"

const listPageSize = 100

// MediaItemRef identifies one media item created by this app in the user's
// Google Photos library.
type MediaItemRef struct {
	ID       string
	Filename string
}

// ListMediaItems returns every media item this app created in the user's
// library. The API pages the results, so this walks the whole library.
func ListMediaItems(ctx context.Context, client *http.Client) ([]MediaItemRef, error) {
	var items []MediaItemRef
	pageToken := ""

	for {
		endpoint := fmt.Sprintf("%s?pageSize=%d", listMediaItemsURL, listPageSize)
		if pageToken != "" {
			endpoint += "&pageToken=" + url.QueryEscape(pageToken)
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, fmt.Errorf("list media items request: %w", err)
		}

		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("list media items: %w", err)
		}

		respBytes, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("read list response: %w", err)
		}

		if resp.StatusCode == http.StatusTooManyRequests {
			return nil, fmt.Errorf("rate limited")
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("list media items: status %d: %s", resp.StatusCode, string(respBytes))
		}

		var body struct {
			MediaItems []struct {
				ID       string `json:"id"`
				Filename string `json:"filename"`
			} `json:"mediaItems"`
			NextPageToken string `json:"nextPageToken"`
		}
		if err := json.Unmarshal(respBytes, &body); err != nil {
			return nil, fmt.Errorf("decode list response: %w", err)
		}

		for _, item := range body.MediaItems {
			if item.ID == "" {
				continue
			}
			items = append(items, MediaItemRef{ID: item.ID, Filename: item.Filename})
		}

		if body.NextPageToken == "" {
			return items, nil
		}
		pageToken = body.NextPageToken
	}
}
