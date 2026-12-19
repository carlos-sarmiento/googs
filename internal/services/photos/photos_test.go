package photos

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/googleapi"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

type provider struct{ client *http.Client }

func (p provider) Client(core.Account, ...string) (*http.Client, error) { return p.client, nil }
func TestSearchCompatibilityAndProviderOrdering(t *testing.T) {
	var body struct {
		PageSize  int                        `json:"pageSize"`
		PageToken string                     `json:"pageToken"`
		OrderBy   string                     `json:"orderBy"`
		Filters   map[string]json.RawMessage `json:"filters"`
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mediaItems:search" || r.Method != "POST" {
			t.Error("wrong provider route")
		}

		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}

		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"mediaItems":[{"id":"photo","baseUrl":"secret-url"}],"nextPageToken":"next"}`))
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, LibraryOptions: []googleapi.PhotosClientOption{googleapi.WithPhotosBaseURL(srv.URL)}}

	r := registry.New()
	if err := s.Register(r); err != nil {
		t.Fatal(err)
	}
	op, _ := r.Get("photos_search")

	result, err := op.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"personal","max":7,"page":"previous","order":"asc","media_type":"PHOTO","start_date":"2026-01-02","end_date":"2026-02-03","include_archived":true}`))
	if err != nil {
		t.Fatal(err)
	}

	if body.PageSize != 7 || body.PageToken != "previous" || body.OrderBy != "MediaMetadata.creation_time" {
		t.Fatalf("incorrect provider input: %+v", body)
	}

	if string(body.Filters["includeArchivedMedia"]) != "true" || string(body.Filters["mediaTypeFilter"]) != `{"mediaTypes":["PHOTO"]}` {
		t.Fatalf("filters lost: %+v", body.Filters)
	}

	var date struct {
		Ranges []struct {
			Start struct{ Year, Month, Day int } `json:"startDate"`
			End   struct{ Year, Month, Day int } `json:"endDate"`
		} `json:"ranges"`
	}
	if err := json.Unmarshal(body.Filters["dateFilter"], &date); err != nil || len(date.Ranges) != 1 || date.Ranges[0].Start.Year != 2026 || date.Ranges[0].Start.Month != 1 || date.Ranges[0].Start.Day != 2 || date.Ranges[0].End.Month != 2 || date.Ranges[0].End.Day != 3 {
		t.Fatalf("date filter lost: %+v %v", date, err)
	}

	page := result.(registry.Page[*googleapi.PhotosMediaItem])
	if page.Items[0].BaseURL != "" || page.Complete || page.NextPageToken != "next" {
		t.Fatalf("unsafe or incomplete result: %+v", page)
	}
}

func TestSearchRejectsIncompatibleFieldsBeforeProvider(t *testing.T) {
	s := Service{}

	r := registry.New()
	if err := s.Register(r); err != nil {
		t.Fatal(err)
	}

	op, _ := r.Get("photos_search")
	for _, body := range []string{
		`{"account":"p","max":7,"page_size":8}`,
		`{"account":"p","page":"a","page_token":"b"}`,
		`{"account":"p","order":"asc","order_by":"desc"}`,
		`{"account":"p","album":"a","album_id":"b"}`,
		`{"account":"p","media_type":"NOT_MEDIA"}`,
		`{"account":"p","start_date":"2026-02-30"}`,
		`{"account":"p","start_date":"2026-11-02","end_date":"2026-11-01"}`,
		`{"account":"p","album":"a","media_type":"PHOTO"}`,
	} {
		if err := op.Validate(json.RawMessage(body)); err == nil {
			t.Errorf("accepted %s", body)
		}
	}

	album, _ := r.Get("photos_albums_list")
	if err := album.Validate(json.RawMessage(`{"account":"p","max":51}`)); err == nil {
		t.Fatal("album size >50 accepted")
	}
}

func TestRepeatedLibraryPageTokenIsAnError(t *testing.T) {
	_, err := libraryPages(context.Background(), LibraryListInput{AllPages: true}, func(string, int64) (*googleapi.PhotosMediaItemsResponse, error) {
		return &googleapi.PhotosMediaItemsResponse{NextPageToken: "repeated"}, nil
	})
	if err == nil {
		t.Fatal("repeated token reported as successful complete output")
	}
}

func TestLibraryPageDefaultsMatchSource(t *testing.T) {
	in, err := (LibraryListInput{}).normalized()
	if err != nil || in.PageSize != 25 {
		t.Fatalf("library default=%d err=%v", in.PageSize, err)
	}

	n, err := pageSize(0)
	if err != nil || n != 50 {
		t.Fatalf("picker default=%d err=%v", n, err)
	}
}
