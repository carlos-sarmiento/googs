package gmail

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	api "google.golang.org/api/gmail/v1"
	people "google.golang.org/api/people/v1"
)

func TestMessageSearchBodyPreferenceCountTimezoneAndIndexedAttachments(t *testing.T) {
	lists, gets := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/messages") {
			lists++
			if r.URL.Query().Get("q") != "subject:test" {
				t.Error(r.URL)
			}
			if r.URL.Query().Get("maxResults") == "500" {
				json.NewEncoder(w).Encode(&api.ListMessagesResponse{Messages: []*api.Message{{Id: "one"}, {Id: "two"}}})
			} else {
				json.NewEncoder(w).Encode(&api.ListMessagesResponse{Messages: []*api.Message{{Id: "one"}}, NextPageToken: "next"})
			}
			return
		}
		gets++
		if r.URL.Query().Get("format") != "full" {
			t.Error("full did not imply include_body")
		}
		json.NewEncoder(w).Encode(&api.Message{Id: "one", InternalDate: 1700000000000, Payload: &api.MessagePart{Headers: []*api.MessagePartHeader{{Name: "To", Value: "to@example.test"}, {Name: "Cc", Value: "cc@example.test"}}, Parts: []*api.MessagePart{{MimeType: "text/plain", Body: &api.MessagePartBody{Data: base64.RawURLEncoding.EncodeToString([]byte("plain body"))}}, {MimeType: "text/html", Body: &api.MessagePartBody{Data: base64.RawURLEncoding.EncodeToString([]byte("<b>HTML body</b>"))}}, {Filename: "file.bin", Body: &api.MessagePartBody{AttachmentId: "attachment", Size: 3}}}}})
	}))
	defer srv.Close()
	s := Service{Accounts: testProvider{client: srv.Client()}, Endpoint: srv.URL + "/"}
	no := false
	result, e := s.Search(context.Background(), access(), SearchInput{ListInput: ListInput{Max: 1}, Query: "subject:test", Full: true, BodyFormat: "html", Count: true, Timezone: "America/Chicago", Headers: []string{"To"}, SanitizeContent: &no, IncludeAttachments: true, UseIndexedAttachmentIDs: true})
	if e != nil {
		t.Fatal(e)
	}
	if result.TotalMatches == nil || *result.TotalMatches != 2 || result.Complete || result.NextPageToken != "next" || len(result.Items) != 1 || lists != 2 || gets != 1 {
		t.Fatal(result, lists, gets)
	}
	item := result.Items[0]
	date, e := time.Parse(time.RFC3339, item.Date)
	if e != nil || date.UnixMilli() != 1700000000000 || !strings.HasSuffix(item.Date, "-06:00") || item.Body != "<b>HTML body</b>" || item.Headers["To"] != "to@example.test" || item.Headers["Cc"] != "" || item.Attachments[0].ID != "0" {
		t.Fatal(item, e)
	}
}
func TestThreadSearchContactExpansionOldestAndWholeCount(t *testing.T) {
	contacts, gmailLists := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "searchContacts") {
			contacts++
			if r.URL.Query().Get("query") == "" {
				w.Write([]byte(`{}`))
				return
			}
			json.NewEncoder(w).Encode(&people.SearchResponse{Results: []*people.SearchResult{{Person: &people.Person{Names: []*people.Name{{DisplayName: "Alice"}}, EmailAddresses: []*people.EmailAddress{{Value: "alice@example.test"}, {Value: "other@example.test"}, {Value: "ALICE@example.test"}}}}}})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/threads") {
			gmailLists++
			if r.URL.Query().Get("q") != "is:unread from:(alice@example.test OR other@example.test)" {
				t.Error(r.URL)
			}
			next := ""
			id := "two"
			if r.URL.Query().Get("pageToken") == "" {
				id = "one"
				next = "next"
			}
			json.NewEncoder(w).Encode(&api.ListThreadsResponse{Threads: []*api.Thread{{Id: id}}, NextPageToken: next})
			return
		}
		json.NewEncoder(w).Encode(&api.Thread{Id: "thread", Messages: []*api.Message{{Id: "new", InternalDate: 1700003600000}, {Id: "old", InternalDate: 1700000000000}}})
	}))
	defer srv.Close()
	s := Service{Accounts: testProvider{client: srv.Client()}, Endpoint: srv.URL + "/", PeopleEndpoint: srv.URL + "/"}
	result, e := s.SearchThreads(context.Background(), access(), ThreadSearchInput{ListInput: ListInput{Max: 1, All: true}, Query: "is:unread", FromContact: "Alice", Oldest: true, Timezone: "UTC", Count: true})
	if e != nil {
		t.Fatal(e)
	}
	if len(result.Items) != 2 || result.TotalMatches == nil || *result.TotalMatches != 2 || contacts != 2 || gmailLists != 2 || result.Items[0].InternalDateMS != 1700000000000 || !strings.HasSuffix(result.Items[0].Date, "Z") {
		t.Fatal(result, contacts, gmailLists)
	}
}
func TestContactSearchAmbiguityStopsBeforeGmail(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !strings.Contains(r.URL.Path, "searchContacts") {
			t.Fatal("ambiguous contact reached Gmail")
		}
		if r.URL.Query().Get("query") == "" {
			w.Write([]byte(`{}`))
			return
		}
		json.NewEncoder(w).Encode(&people.SearchResponse{Results: []*people.SearchResult{{Person: &people.Person{Names: []*people.Name{{DisplayName: "Alice"}}}}, {Person: &people.Person{Names: []*people.Name{{DisplayName: "Alice"}}}}}})
	}))
	defer srv.Close()
	s := Service{Accounts: testProvider{client: srv.Client()}, Endpoint: srv.URL + "/", PeopleEndpoint: srv.URL + "/"}
	if _, e := s.SearchThreads(context.Background(), access(), ThreadSearchInput{FromContact: "Alice"}); e == nil {
		t.Fatal("ambiguous contact accepted")
	}
}
