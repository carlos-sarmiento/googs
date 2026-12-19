// Package photos provides native Google Photos operations; no CLI is involved.
package photos

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/carlos-sarmiento/googs/internal/accounts"
	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/googleapi"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

var (
	errDownloadFailed         = errors.New("download failed")
	errInvalidMediaCreation   = errors.New("invalid media creation result")
	errMediaCreationToken     = errors.New("media creation result does not match upload token")
	errMediaCreationMissingID = errors.New("media creation result missing ID")
)

const (
	PickerScope = "https://www.googleapis.com/auth/photospicker.mediaitems.readonly"
	ReadScope   = "https://www.googleapis.com/auth/photoslibrary.readonly.appcreateddata"
	WriteScope  = "https://www.googleapis.com/auth/photoslibrary.appendonly"
)

type Service struct {
	Accounts       accounts.Provider
	Transfers      *transfers.Store
	PickerOptions  []googleapi.PhotosPickerClientOption
	LibraryOptions []googleapi.PhotosClientOption
}

func (s *Service) picker(a core.Account) (*googleapi.PhotosPickerClient, error) {
	c, e := s.Accounts.Client(a, PickerScope)
	if e != nil {
		return nil, fmt.Errorf("%w", e)
	}

	return googleapi.NewPhotosPickerClient(c, s.PickerOptions...), nil
}

func (s *Service) library(a core.Account, write bool) (*googleapi.PhotosClient, error) {
	scope := ReadScope
	if write {
		scope = WriteScope
	}

	c, e := s.Accounts.Client(a, scope)
	if e != nil {
		return nil, fmt.Errorf("%w", e)
	}

	return googleapi.NewPhotosClient(c, s.LibraryOptions...), nil
}

type CreateInput struct {
	registry.MutationInput
	MaxItems int64 `json:"max_items,omitempty"`
}
type SessionInput struct {
	registry.AccountInput
	SessionID string `json:"session_id"`
}
type WaitInput struct {
	SessionInput
	TimeoutMS int64 `json:"timeout_ms,omitempty"`
}
type ListInput struct {
	SessionInput
	PageSize  int64  `json:"page_size,omitempty"`
	PageToken string `json:"page_token,omitempty"`
	AllPages  bool   `json:"all_pages,omitempty"`
}
type DownloadInput struct {
	SessionInput
	MediaItemID string `json:"media_item_id"`
}
type DeleteInput struct {
	registry.MutationInput
	SessionID string `json:"session_id"`
}
type GetInput struct {
	registry.AccountInput
	MediaItemID string `json:"media_item_id"`
}
type LibraryDownloadInput struct {
	GetInput
	Video bool `json:"video,omitempty"`
}
type LibraryListInput struct {
	registry.AccountInput
	PageSize  int64  `json:"page_size,omitempty"`
	PageToken string `json:"page_token,omitempty"`
	Max       *int64 `json:"max,omitempty"`
	Page      string `json:"page,omitempty"`
	AllPages  bool   `json:"all_pages,omitempty"`
}
type (
	AlbumListInput struct{ LibraryListInput }
	SearchInput    struct {
		LibraryListInput
		AlbumID         string `json:"album_id,omitempty"`
		Album           string `json:"album,omitempty"`
		Order           string `json:"order,omitempty"`
		MediaType       string `json:"media_type,omitempty"`
		StartDate       string `json:"start_date,omitempty"`
		EndDate         string `json:"end_date,omitempty"`
		IncludeArchived bool   `json:"include_archived,omitempty"`
		OrderBy         string `json:"order_by,omitempty"`
	}
)

type AlbumCreateInput struct {
	registry.MutationInput
	Title string `json:"title"`
}
type UploadInput struct {
	registry.MutationInput
	UploadIDs   []string `json:"upload_ids"`
	AlbumID     string   `json:"album_id,omitempty"`
	Description string   `json:"description,omitempty"`
}
type Uploaded struct {
	UploadID  string                     `json:"upload_id"`
	MediaItem *googleapi.PhotosMediaItem `json:"media_item,omitempty"`
	Error     string                     `json:"error,omitempty"`
}
type UploadResult struct {
	Items []Uploaded `json:"items"`
}
type Deleted struct {
	Deleted bool `json:"deleted"`
}

func invalid(message string) error { return core.E("invalid_argument", 400, message) }
func pageSize(n int64) (int64, error) {
	if n == 0 {
		return 50, nil
	}

	if n < 1 || n > 100 {
		return 0, invalid("page_size must be 1 through 100")
	}

	return n, nil
}

func (s *Service) Create(ctx context.Context, a core.Access, in CreateInput) (*googleapi.PhotosPickerSession, error) {
	if in.MaxItems < 0 || in.MaxItems > 2000 {
		return nil, invalid("max_items must be 0 through 2000")
	}

	c, e := s.picker(a.Account)
	if e != nil {
		return nil, e
	}

	return wrapResult(c.CreateSession(ctx, in.MaxItems))
}

func (s *Service) GetSession(ctx context.Context, a core.Access, in SessionInput) (*googleapi.PhotosPickerSession, error) {
	c, e := s.picker(a.Account)
	if e != nil {
		return nil, e
	}

	return wrapResult(c.GetSession(ctx, in.SessionID))
}

func (s *Service) Delete(ctx context.Context, a core.Access, in DeleteInput) (Deleted, error) {
	c, e := s.picker(a.Account)
	if e != nil {
		return Deleted{}, e
	}
	e = c.DeleteSession(ctx, in.SessionID)

	return Deleted{Deleted: e == nil}, wrapErr(e)
}

func (s *Service) Wait(ctx context.Context, a core.Access, in WaitInput) (*googleapi.PhotosPickerSession, error) {
	if in.TimeoutMS < 0 || in.TimeoutMS > 1800000 {
		return nil, invalid("timeout_ms must be 0 through 1800000")
	}

	timeout := time.Duration(in.TimeoutMS) * time.Millisecond
	if timeout == 0 {
		timeout = 5 * time.Minute
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	c, e := s.picker(a.Account)
	if e != nil {
		return nil, e
	}
	var providerDeadline time.Time

	for {
		session, e := c.GetSession(ctx, in.SessionID)
		if e != nil {
			return nil, fmt.Errorf("%w", e)
		}

		if session.MediaItemsSet {
			return session, nil
		}

		if session.PollingConfig == nil {
			return nil, core.E("provider_error", 502, "Google omitted picker polling configuration")
		}

		interval, e := time.ParseDuration(session.PollingConfig.PollInterval)
		if e != nil || interval <= 0 {
			return nil, core.E("provider_error", 502, "invalid picker polling interval")
		}

		remaining, e := time.ParseDuration(session.PollingConfig.TimeoutIn)
		if e != nil || remaining <= 0 {
			return nil, core.E("deadline_exceeded", 504, "picker session timed out")
		}

		d := time.Now().Add(remaining)
		if providerDeadline.IsZero() || d.Before(providerDeadline) {
			providerDeadline = d
		}

		interval = min(interval, time.Until(providerDeadline))
		if interval <= 0 {
			return nil, core.E("deadline_exceeded", 504, "picker session timed out")
		}

		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, wrapErr(ctx.Err())
		case <-timer.C:
		}

		if !time.Now().Before(providerDeadline) {
			return nil, core.E("deadline_exceeded", 504, "picker session timed out")
		}
	}
}

func (s *Service) List(ctx context.Context, a core.Access, in ListInput) (registry.Page[*googleapi.PhotosPickerMediaItem], error) {
	out := registry.Page[*googleapi.PhotosPickerMediaItem]{Items: []*googleapi.PhotosPickerMediaItem{}}

	n, e := pageSize(in.PageSize)
	if e != nil {
		return out, e
	}

	c, e := s.picker(a.Account)
	if e != nil {
		return out, e
	}
	token := in.PageToken

	seen := map[string]bool{}
	for {
		if seen[token] {
			return out, core.E("provider_error", 502, "Google repeated a page token")
		}
		seen[token] = true

		p, e := c.ListMediaItems(ctx, in.SessionID, n, token)
		if e != nil {
			return out, fmt.Errorf("%w", e)
		}

		for _, item := range p.MediaItems {
			if item != nil && item.MediaFile != nil {
				item.MediaFile.BaseURL = ""
			}
			out.Items = append(out.Items, item)
		}
		out.NextPageToken = p.NextPageToken

		out.Complete = p.NextPageToken == ""
		if !in.AllPages || out.Complete {
			return out, nil
		}

		if len(out.Items) > 2000 {
			return out, core.E("result_too_large", 413, "picker item count exceeds supported limit")
		}
		token = p.NextPageToken
	}
}

func safeName(name string) string {
	if name == "" || strings.ContainsAny(name, "/\\\r\n\x00") || name == "." || name == ".." {
		return "media"
	}

	return name
}

// mediaBound is the download reservation for a media item: a still image is
// at most Google Photos' 200 MB, anything else (video) may need the store's
// whole file limit.
func mediaBound(mimeType string, video bool) int64 {
	if !video && strings.HasPrefix(mimeType, "image/") {
		return transfers.PhotoMaxBytes
	}

	return math.MaxInt64
}

func (s *Service) Download(ctx context.Context, a core.Access, in DownloadInput) (transfers.Metadata, error) {
	c, e := s.picker(a.Account)
	if e != nil {
		return transfers.Metadata{}, e
	}

	item, e := c.FindMediaItem(ctx, in.SessionID, in.MediaItemID)
	if e != nil {
		return transfers.Metadata{}, fmt.Errorf("%w", e)
	}

	if item.MediaFile == nil {
		return transfers.Metadata{}, core.E("provider_error", 502, "selected media has no file")
	}

	typ := item.MediaFile.MimeType
	if typ == "" {
		typ = "application/octet-stream"
	}

	return wrapResult(s.Transfers.PrepareDownloadBounded(ctx, a, "photos.picker.download", "photos", safeName(item.MediaFile.Filename), typ, mediaBound(typ, false), func(job context.Context) (io.ReadCloser, error) {
		for attempt := 0; attempt < 2; attempt++ {
			current, e := c.FindMediaItem(job, in.SessionID, in.MediaItemID)
			if e != nil {
				return nil, fmt.Errorf("%w", e)
			}

			resp, e := c.DownloadMedia(job, current)
			if e == nil {
				return resp.Body, nil
			}

			var status *googleapi.HTTPStatusError
			if !errors.As(e, &status) || (status.Code != http.StatusUnauthorized && status.Code != http.StatusForbidden) {
				return nil, wrapErr(e)
			}

			if attempt == 1 {
				return nil, wrapErr(e)
			}
		}

		return nil, errDownloadFailed
	}))
}

func stripItem(item *googleapi.PhotosMediaItem) *googleapi.PhotosMediaItem {
	if item != nil {
		item.BaseURL = ""
	}

	return item
}

func (s *Service) Get(ctx context.Context, a core.Access, in GetInput) (*googleapi.PhotosMediaItem, error) {
	c, e := s.library(a.Account, false)
	if e != nil {
		return nil, e
	}
	item, e := c.GetMediaItem(ctx, in.MediaItemID)

	return stripItem(item), e
}

func (s *Service) LibraryDownload(ctx context.Context, a core.Access, in LibraryDownloadInput) (transfers.Metadata, error) {
	c, e := s.library(a.Account, false)
	if e != nil {
		return transfers.Metadata{}, e
	}

	item, e := c.GetMediaItem(ctx, in.MediaItemID)
	if e != nil {
		return transfers.Metadata{}, fmt.Errorf("%w", e)
	}

	typ := item.MimeType
	if typ == "" {
		typ = "application/octet-stream"
	}

	return wrapResult(s.Transfers.PrepareDownloadBounded(ctx, a, "photos.download", "photos", safeName(item.Filename), typ, mediaBound(typ, in.Video), func(job context.Context) (io.ReadCloser, error) {
		current, e := c.GetMediaItem(job, in.MediaItemID)
		if e != nil {
			return nil, fmt.Errorf("%w", e)
		}
		resp, e := c.DownloadMedia(job, current, in.Video)

		var status *googleapi.HTTPStatusError
		if errors.As(e, &status) && (status.Code == 401 || status.Code == 403) {
			current, e = c.GetMediaItem(job, in.MediaItemID)
			if e != nil {
				return nil, fmt.Errorf("%w", e)
			}
			resp, e = c.DownloadMedia(job, current, in.Video)
		}

		if e != nil {
			return nil, fmt.Errorf("%w", e)
		}

		return resp.Body, nil
	}))
}

func (s *Service) ListLibrary(ctx context.Context, a core.Access, in LibraryListInput) (registry.Page[*googleapi.PhotosMediaItem], error) {
	var err error

	in, err = in.normalized()
	if err != nil {
		return registry.Page[*googleapi.PhotosMediaItem]{}, err
	}

	c, e := s.library(a.Account, false)
	if e != nil {
		return registry.Page[*googleapi.PhotosMediaItem]{}, e
	}

	return libraryPages(ctx, in, func(token string, n int64) (*googleapi.PhotosMediaItemsResponse, error) {
		return c.ListMediaItems(ctx, googleapi.PhotosListOptions{PageSize: n, PageToken: token})
	})
}

func parseDate(raw string) (*googleapi.PhotosDate, error) {
	if raw == "" {
		return nil, nil //nolint:nilnil // nil date means no date filter
	}

	v, e := time.Parse("2006-01-02", raw)
	if e != nil {
		return nil, invalid("dates must be YYYY-MM-DD")
	}

	return &googleapi.PhotosDate{Year: v.Year(), Month: int(v.Month()), Day: v.Day()}, nil
}

func (s *Service) Search(ctx context.Context, a core.Access, in SearchInput) (registry.Page[*googleapi.PhotosMediaItem], error) {
	var out registry.Page[*googleapi.PhotosMediaItem]
	var e error

	in, e = in.normalized()
	if e != nil {
		return out, e
	}

	start, e := parseDate(in.StartDate)
	if e != nil {
		return out, e
	}

	end, e := parseDate(in.EndDate)
	if e != nil {
		return out, e
	}

	c, e := s.library(a.Account, false)
	if e != nil {
		return out, e
	}

	return libraryPages(ctx, in.LibraryListInput, func(token string, n int64) (*googleapi.PhotosMediaItemsResponse, error) {
		return c.SearchMediaItems(ctx, googleapi.PhotosSearchOptions{PageSize: n, PageToken: token, AlbumID: in.AlbumID, MediaType: in.MediaType, StartDate: start, EndDate: end, IncludeArchivedMedia: in.IncludeArchived, OrderBy: in.OrderBy})
	})
}

func libraryPages(ctx context.Context, in LibraryListInput, fetch func(string, int64) (*googleapi.PhotosMediaItemsResponse, error)) (registry.Page[*googleapi.PhotosMediaItem], error) {
	out := registry.Page[*googleapi.PhotosMediaItem]{Items: []*googleapi.PhotosMediaItem{}}

	n, e := pageSize(in.PageSize)
	if e != nil {
		return out, e
	}
	token := in.PageToken
	seen := map[string]bool{}

	for {
		if e = ctx.Err(); e != nil {
			return out, fmt.Errorf("%w", e)
		}

		if seen[token] {
			return out, core.E("provider_error", 502, "Google repeated a page token")
		}
		seen[token] = true

		p, e := fetch(token, n)
		if e != nil {
			return out, e
		}

		for _, item := range p.MediaItems {
			out.Items = append(out.Items, stripItem(item))
		}
		out.NextPageToken = p.NextPageToken

		out.Complete = p.NextPageToken == ""
		if !in.AllPages || out.Complete {
			return out, nil
		}

		if len(out.Items) > 100000 {
			return out, core.E("result_too_large", 413, "use paginated reads for this library")
		}
		token = p.NextPageToken
	}
}

func (s *Service) CreateAlbum(ctx context.Context, a core.Access, in AlbumCreateInput) (*googleapi.PhotosAlbum, error) {
	if strings.TrimSpace(in.Title) == "" {
		return nil, invalid("title is required")
	}

	c, e := s.library(a.Account, true)
	if e != nil {
		return nil, e
	}

	album, e := c.CreateAlbum(ctx, in.Title)
	if album != nil {
		album.CoverPhotoBaseURL = ""
	}

	return album, wrapErr(e)
}

func (s *Service) ListAlbums(ctx context.Context, a core.Access, input AlbumListInput) (registry.Page[*googleapi.PhotosAlbum], error) {
	out := registry.Page[*googleapi.PhotosAlbum]{Items: []*googleapi.PhotosAlbum{}}
	if e := input.Validate(); e != nil {
		return out, e
	}
	in, _ := input.normalized()

	n, e := pageSize(in.PageSize)
	if e != nil {
		return out, e
	}

	c, e := s.library(a.Account, false)
	if e != nil {
		return out, e
	}
	token := in.PageToken

	seen := map[string]bool{}
	for {
		if seen[token] {
			return out, core.E("provider_error", 502, "Google repeated a page token")
		}
		seen[token] = true

		p, e := c.ListAlbums(ctx, n, token)
		if e != nil {
			return out, fmt.Errorf("%w", e)
		}

		for _, album := range p.Albums {
			if album != nil {
				album.CoverPhotoBaseURL = ""
			}
			out.Items = append(out.Items, album)
		}
		out.NextPageToken = p.NextPageToken

		out.Complete = p.NextPageToken == ""
		if !in.AllPages || out.Complete {
			return out, nil
		}

		if len(out.Items) > 100000 {
			return out, core.E("result_too_large", 413, "use paginated reads for albums")
		}
		token = p.NextPageToken
	}
}

func (s *Service) Upload(ctx context.Context, a core.Access, in UploadInput) (UploadResult, error) {
	out := UploadResult{Items: []Uploaded{}}
	if len(in.UploadIDs) == 0 || len(in.UploadIDs) > 50 || len([]rune(in.Description)) > 1000 {
		return out, invalid("upload requires 1 through 50 files and at most 1000 description characters")
	}

	c, e := s.library(a.Account, true)
	if e != nil {
		return out, e
	}

	seen := map[string]bool{}
	for _, id := range in.UploadIDs {
		if seen[id] {
			return out, invalid("duplicate upload ID")
		}
		seen[id] = true

		m, e := s.Transfers.Status(ctx, id, a)
		if e != nil {
			return out, fmt.Errorf("%w", e)
		}

		if !strings.HasPrefix(m.MIMEType, "image/") && !strings.HasPrefix(m.MIMEType, "video/") {
			return out, invalid("Photos accepts only image and video uploads")
		}
	}
	// Each item has its own explicit outcome; a transport ambiguity aborts and
	// leaves its claim held. The outer mutation ledger prevents blind replay.
	for _, id := range in.UploadIDs {
		f, m, e := s.Transfers.OpenUpload(ctx, id, a, "photos.upload")
		if e != nil {
			return out, fmt.Errorf("%w", e)
		}
		token, e := c.UploadBytes(ctx, f, m.Size, m.MIMEType, m.Filename)
		_ = f.Close()

		if e != nil {
			return out, fmt.Errorf("%w", e)
		}

		result, e := c.BatchCreateMediaItems(ctx, in.AlbumID, []googleapi.PhotosNewMediaItem{{UploadToken: token, FileName: m.Filename, Description: in.Description}})
		if e != nil {
			return out, fmt.Errorf("%w", e)
		}

		if len(result.NewMediaItemResults) != 1 || result.NewMediaItemResults[0] == nil {
			return out, errInvalidMediaCreation
		}

		item := result.NewMediaItemResults[0]
		if item.UploadToken != token {
			return out, errMediaCreationToken
		}

		if item.Status != nil && item.Status.Code != 0 {
			out.Items = append(out.Items, Uploaded{UploadID: id, Error: "Google rejected this media item"})
			if e = s.Transfers.FinishUpload(ctx, id, a, false, true); e != nil {
				return out, fmt.Errorf("%w", e)
			}

			continue
		}

		if item.MediaItem == nil || item.MediaItem.ID == "" {
			return out, errMediaCreationMissingID
		}

		if e = s.Transfers.FinishUpload(ctx, id, a, true, false); e != nil {
			return out, fmt.Errorf("%w", e)
		}
		out.Items = append(out.Items, Uploaded{UploadID: id, MediaItem: stripItem(item.MediaItem)})
	}

	return out, nil
}

func (s *Service) Register(r *registry.Registry) error {
	d := func(id, effect, description string) registry.Descriptor {
		return registry.Descriptor{ID: id, Name: strings.ReplaceAll(id, ".", "_"), Product: "photos", Effect: effect, Description: description, Sources: []string{id}, Preflight: func(ctx context.Context, a core.Access) error {
			scope := ReadScope
			if strings.HasPrefix(id, "photos.picker.") {
				scope = PickerScope
			} else if effect != "read" {
				scope = WriteScope
			}
			_, e := s.Accounts.Client(a.Account, scope)

			return wrapErr(e)
		}, AcceptsUpload: id == "photos.upload", MutatesProvider: effect != "read"}
	}

	registrations := []func() error{
		func() error {
			return registry.Add(r, d("photos.picker.create", "write", "Create a Google Photos selection session. Return its picker URI for the user to open."), s.Create)
		},
		func() error {
			return registry.Add(r, d("photos.picker.get", "read", "Read a Photos selection session."), s.GetSession)
		},
		func() error {
			return registry.Add(r, d("photos.picker.wait", "read", "Wait using Google's polling interval for the user to finish selecting media."), s.Wait)
		},
		func() error {
			return registry.Add(r, d("photos.picker.list", "read", "List user-selected media with pagination. Content bytes are available through download transfers."), s.List)
		},
		func() error {
			return registry.Add(r, d("photos.picker.download", "read", "Prepare an out-of-band download of selected image or video bytes."), s.Download)
		},
		func() error {
			return registry.Add(r, d("photos.picker.delete", "destructive", "Delete a Photos selection session."), s.Delete)
		},
		func() error {
			return registry.Add(r, d("photos.get", "read", "Read an app-created media item's metadata."), s.Get)
		},
		func() error {
			return registry.Add(r, d("photos.list", "read", "List app-created media. This does not search the user's whole library; use Picker for personal photos."), s.ListLibrary)
		},
		func() error {
			return registry.Add(r, d("photos.search", "read", "Search app-created media with typed filters. Use Picker for personal photos."), s.Search)
		},
		func() error {
			return registry.Add(r, d("photos.download", "read", "Prepare an out-of-band download of an app-created media item."), s.LibraryDownload)
		},
		func() error {
			return registry.Add(r, d("photos.albums.create", "write", "Create an app-owned Google Photos album."), s.CreateAlbum)
		},
		func() error {
			return registry.Add(r, d("photos.albums.list", "read", "List app-created albums with pagination."), s.ListAlbums)
		},
		func() error {
			return registry.Add(r, d("photos.upload", "write", "Upload staged image or video handles and create app-owned media items."), s.Upload)
		},
	}
	for _, register := range registrations {
		if e := register(); e != nil {
			return e
		}
	}

	return nil
}

func (in CreateInput) Validate() error {
	if in.MaxItems < 0 || in.MaxItems > 2000 {
		return invalid("max_items must be 0 through 2000")
	}

	return nil
}

func (in SessionInput) Validate() error {
	if strings.TrimSpace(in.SessionID) == "" || len(in.SessionID) > 2048 {
		return invalid("session_id is required")
	}

	return nil
}

func (in WaitInput) Validate() error {
	if e := in.SessionInput.Validate(); e != nil {
		return e
	}

	if in.TimeoutMS < 0 || in.TimeoutMS > 1800000 {
		return invalid("timeout_ms is out of bounds")
	}

	return nil
}

func (in ListInput) Validate() error {
	if e := in.SessionInput.Validate(); e != nil {
		return e
	}
	_, e := pageSize(in.PageSize)

	return e
}

func (in DownloadInput) Validate() error {
	if e := in.SessionInput.Validate(); e != nil {
		return e
	}

	if strings.TrimSpace(in.MediaItemID) == "" || len(in.MediaItemID) > 2048 {
		return invalid("media_item_id is required")
	}

	return nil
}
func (in DeleteInput) Validate() error { return (SessionInput{SessionID: in.SessionID}).Validate() }
func (in GetInput) Validate() error {
	if strings.TrimSpace(in.MediaItemID) == "" || len(in.MediaItemID) > 2048 {
		return invalid("media_item_id is required")
	}

	return nil
}
func (in LibraryListInput) Validate() error { _, e := in.normalized(); return e }
func (in LibraryListInput) normalized() (LibraryListInput, error) {
	if in.Max != nil {
		if in.PageSize != 0 && in.PageSize != *in.Max {
			return in, invalid("max conflicts with page_size")
		}

		if *in.Max < 1 {
			return in, invalid("max must be positive")
		}
		in.PageSize = *in.Max
	}

	if in.Page != "" {
		if in.PageToken != "" && in.PageToken != in.Page {
			return in, invalid("page conflicts with page_token")
		}
		in.PageToken = in.Page
	}

	if in.PageSize == 0 {
		in.PageSize = 25
	}
	_, e := pageSize(in.PageSize)

	return in, e
}

func (in AlbumListInput) Validate() error {
	n, e := in.normalized()
	if e != nil {
		return e
	}

	if n.PageSize > 50 {
		return invalid("album page size cannot exceed 50")
	}

	return nil
}
func (in SearchInput) Validate() error { _, e := in.normalized(); return e }
func (in SearchInput) normalized() (SearchInput, error) {
	var e error

	in.LibraryListInput, e = in.LibraryListInput.normalized()
	if e != nil {
		return in, e
	}

	if in.PageSize == 0 {
		in.PageSize = 25
	}

	if in.Album != "" {
		if in.AlbumID != "" && in.AlbumID != in.Album {
			return in, invalid("album conflicts with album_id")
		}
		in.AlbumID = in.Album
	}

	in.MediaType = strings.ToUpper(strings.TrimSpace(in.MediaType))
	if in.MediaType != "" && in.MediaType != "PHOTO" && in.MediaType != "VIDEO" && in.MediaType != "ALL_MEDIA" {
		return in, invalid("media_type must be PHOTO, VIDEO, or ALL_MEDIA")
	}

	if _, e = parseDate(in.StartDate); e != nil {
		return in, e
	}

	if _, e = parseDate(in.EndDate); e != nil {
		return in, e
	}

	if in.StartDate != "" && in.EndDate != "" && in.StartDate > in.EndDate {
		return in, invalid("start_date must not follow end_date")
	}

	order := in.Order
	if order != "" && order != "asc" && order != "desc" {
		return in, invalid("order must be asc or desc")
	}

	canonical := func(v string) string {
		switch v {
		case "asc":
			return "MediaMetadata.creation_time"
		case "desc":
			return "MediaMetadata.creation_time desc"
		}

		return v
	}
	if order != "" && in.OrderBy != "" && canonical(order) != canonical(in.OrderBy) {
		return in, invalid("order conflicts with order_by")
	}

	if in.OrderBy == "" {
		in.OrderBy = canonical(order)
	} else {
		in.OrderBy = canonical(in.OrderBy)
	}

	if in.OrderBy != "" && in.OrderBy != "MediaMetadata.creation_time" && in.OrderBy != "MediaMetadata.creation_time desc" {
		return in, invalid("invalid order_by")
	}

	if in.AlbumID != "" {
		if in.StartDate != "" || in.EndDate != "" || in.IncludeArchived || in.MediaType != "" && in.MediaType != "ALL_MEDIA" || in.OrderBy != "" {
			return in, invalid("album search cannot be combined with filters or ordering")
		}
	} else if in.OrderBy == "" {
		in.OrderBy = "MediaMetadata.creation_time desc"
	}

	return in, nil
}

func (in AlbumCreateInput) Validate() error {
	if strings.TrimSpace(in.Title) == "" || len([]rune(in.Title)) > 500 {
		return invalid("album title must contain 1 through 500 characters")
	}

	return nil
}

func (in UploadInput) Validate() error {
	if len(in.UploadIDs) == 0 || len(in.UploadIDs) > 50 || len([]rune(in.Description)) > 1000 {
		return invalid("upload requires 1 through 50 files and at most 1000 description characters")
	}

	seen := map[string]bool{}
	for _, id := range in.UploadIDs {
		if id == "" || seen[id] {
			return invalid("upload IDs must be nonempty and unique")
		}
		seen[id] = true
	}

	return nil
}
