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

// GetMediaItem looks up a single media item by id. The second return value is
// false when the item does not exist any more (HTTP 404).
func GetMediaItem(ctx context.Context, client *http.Client, id string) (MediaItemRef, bool, error) {
	endpoint := listMediaItemsURL + "/" + url.PathEscape(id)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return MediaItemRef{}, false, fmt.Errorf("get media item request: %w", err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return MediaItemRef{}, false, fmt.Errorf("get media item: %w", err)
	}

	respBytes, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return MediaItemRef{}, false, fmt.Errorf("read media item response: %w", err)
	}

	if resp.StatusCode == http.StatusNotFound {
		return MediaItemRef{}, false, nil
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return MediaItemRef{}, false, fmt.Errorf("rate limited")
	}
	if resp.StatusCode != http.StatusOK {
		return MediaItemRef{}, false, fmt.Errorf("get media item: status %d: %s", resp.StatusCode, string(respBytes))
	}

	var body struct {
		ID       string `json:"id"`
		Filename string `json:"filename"`
	}
	if err := json.Unmarshal(respBytes, &body); err != nil {
		return MediaItemRef{}, false, fmt.Errorf("decode media item response: %w", err)
	}

	return MediaItemRef{ID: body.ID, Filename: body.Filename}, true, nil
}

// ListMediaItems returns the media items this app created in the user's
// library. Note that Google truncates this listing for large accounts (it
// returned 619 of 37.5k items in testing), so prefer GetMediaItem when the
// question is whether one specific file was uploaded.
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
