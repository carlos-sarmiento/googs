package googleapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
)

// DownloadMedia fetches app-created media without writing a local path.
func (c *PhotosClient) DownloadMedia(ctx context.Context, item *PhotosMediaItem, video bool) (*http.Response, error) {
	if item == nil || strings.TrimSpace(item.BaseURL) == "" {
		return nil, errors.New("media item has no base URL")
	}
	suffix := "=d"
	if video || item.MediaMetadata != nil && item.MediaMetadata.Video != nil {
		if item.MediaMetadata != nil && item.MediaMetadata.Video != nil && item.MediaMetadata.Video.Status != "" && item.MediaMetadata.Video.Status != "READY" {
			return nil, errors.New("video is not ready")
		}
		suffix = "=dv"
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, item.BaseURL+suffix, nil)
	if e != nil {
		return nil, e
	}
	resp, e := c.client.Do(req)
	if e != nil {
		return nil, e
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		resp.Body.Close()
		return nil, &HTTPStatusError{Code: resp.StatusCode, Err: errors.New("media download failed")}
	}
	return resp, nil
}
