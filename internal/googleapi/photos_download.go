package googleapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

var (
	errMediaNoBaseURL      = errors.New("media item has no base URL")
	errVideoNotReady       = errors.New("video is not ready")
	errMediaDownloadFailed = errors.New("media download failed")
)

// DownloadMedia fetches app-created media without writing a local path.
func (c *PhotosClient) DownloadMedia(ctx context.Context, item *PhotosMediaItem, video bool) (*http.Response, error) {
	if item == nil || strings.TrimSpace(item.BaseURL) == "" {
		return nil, errMediaNoBaseURL
	}
	suffix := "=d"

	if video || item.MediaMetadata != nil && item.MediaMetadata.Video != nil {
		if item.MediaMetadata != nil && item.MediaMetadata.Video != nil && item.MediaMetadata.Video.Status != "" && item.MediaMetadata.Video.Status != "READY" {
			return nil, errVideoNotReady
		}
		suffix = "=dv"
	}

	req, e := http.NewRequestWithContext(ctx, http.MethodGet, item.BaseURL+suffix, nil)
	if e != nil {
		return nil, fmt.Errorf("%w", e)
	}

	resp, e := c.client.Do(req)
	if e != nil {
		return nil, fmt.Errorf("%w", e)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_ = resp.Body.Close()
		return nil, &HTTPStatusError{Code: resp.StatusCode, Err: errMediaDownloadFailed}
	}

	return resp, nil
}
