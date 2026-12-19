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

func TestGetMessageBodyFormatPrefersRequestedAlternative(t *testing.T) {
	// A store notification whose text/plain part is a stub of the HTML part:
	// the items and tracking number exist only in the HTML alternative.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.URL.Query().Get("format") != "full" {
			t.Error("body_format must read the full message", r.URL)
		}

		json.NewEncoder(w).Encode(&api.Message{Id: "m", ThreadId: "t", Payload: &api.MessagePart{MimeType: "multipart/alternative", Parts: []*api.MessagePart{
			{MimeType: "text/plain", Body: &api.MessagePartBody{Data: base64.RawURLEncoding.EncodeToString([]byte("Shipped Items"))}},
			{MimeType: "text/html", Body: &api.MessagePartBody{Data: base64.RawURLEncoding.EncodeToString([]byte("<p>Shipped Items</p><p>Tracking #: 4PX0000000000CN</p>"))}},
		}}})
	}))
	defer srv.Close()
	s := Service{Accounts: testProvider{client: srv.Client()}, Endpoint: srv.URL + "/"}
	no := false

	get := func(in MessageInput) Message {
		t.Helper()

		result, e := s.Get(context.Background(), access(), in)
		if e != nil || result.Message == nil {
			t.Fatal(result, e)
		}

		return *result.Message
	}
	if m := get(MessageInput{MessageID: "m", SanitizeContent: &no}); m.Body != "Shipped Items" || m.BodyMIMEType != "text/plain" {
		t.Fatal("default display body must stay text/plain first", m.Body, m.BodyMIMEType)
	}

	if m := get(MessageInput{MessageID: "m", BodyFormat: "html", SanitizeContent: &no}); !strings.Contains(m.Body, "4PX0000000000CN") || m.BodyMIMEType != "text/html" {
		t.Fatal("html preference must return the HTML alternative", m.Body, m.BodyMIMEType)
	}

	if m := get(MessageInput{MessageID: "m", BodyFormat: "html"}); !strings.Contains(m.Body, "4PX0000000000CN") || strings.Contains(m.Body, "<p>") || m.BodyMIMEType != "text/plain" {
		t.Fatal("sanitized html preference must return sanitized text", m.Body, m.BodyMIMEType)
	}

	if m := get(MessageInput{MessageID: "m", Format: "full", BodyFormat: "text", SanitizeContent: &no}); m.Body != "Shipped Items" || m.BodyMIMEType != "text/plain" {
		t.Fatal(m.Body, m.BodyMIMEType)
	}

	for _, in := range []MessageInput{{MessageID: "m", BodyFormat: "pdf"}, {MessageID: "m", Format: "raw", BodyFormat: "markdown"}, {MessageID: "m", Format: "raw", BodyFormat: "html"}, {MessageID: "m", Format: "metadata", BodyFormat: "text"}} {
		if in.Validate() == nil {
			t.Fatal("invalid body_format input accepted", in)
		}
	}

	if (RawInput{MessageInput: MessageInput{MessageID: "m", BodyFormat: "html"}}).Validate() == nil {
		t.Fatal("raw export accepted a body_format it cannot honour")
	}

	if (RawInput{MessageInput: MessageInput{MessageID: "m"}}).Validate() != nil {
		t.Fatal("raw export rejected a plain request")
	}
}

func TestGetMessageMarkdownBodyConvertsHTMLAlternative(t *testing.T) {
	const page = `<table role="presentation"><tr><td><div style="display:none;max-height:0;overflow:hidden">preview &zwnj;&nbsp;</div>
<h2>Shipped</h2><p>Tracking #: <a href="https://t.example/track?id=4PX0000000000CN">4PX0000000000CN</a></p>
<img src="https://open.example/o.gif" width="1" height="1"></td></tr></table>`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(&api.Message{Id: "m", ThreadId: "t", Payload: &api.MessagePart{MimeType: "multipart/alternative", Parts: []*api.MessagePart{
			{MimeType: "text/plain", Body: &api.MessagePartBody{Data: base64.RawURLEncoding.EncodeToString([]byte("Shipped Items"))}},
			{MimeType: "text/html", Body: &api.MessagePartBody{Data: base64.RawURLEncoding.EncodeToString([]byte(page))}},
		}}})
	}))
	defer srv.Close()
	s := Service{Accounts: testProvider{client: srv.Client()}, Endpoint: srv.URL + "/"}
	no := false

	result, e := s.Get(context.Background(), access(), MessageInput{MessageID: "m", BodyFormat: "markdown", SanitizeContent: &no})
	if e != nil {
		t.Fatal(e)
	}

	if m := result.Message; m.BodyMIMEType != "text/markdown" || m.Body != "## Shipped\n\nTracking #: [4PX0000000000CN](https://t.example/track?id=4PX0000000000CN)" {
		t.Fatalf("%q %q", m.Body, m.BodyMIMEType)
	}
	// Sanitized (the default) keeps Markdown structure but drops link targets.
	result, e = s.Get(context.Background(), access(), MessageInput{MessageID: "m", BodyFormat: "markdown"})
	if e != nil {
		t.Fatal(e)
	}

	if m := result.Message; m.BodyMIMEType != "text/markdown" || m.Body != "## Shipped\n\nTracking #: 4PX0000000000CN" {
		t.Fatalf("%q %q", m.Body, m.BodyMIMEType)
	}
}

func TestGetMessageMarkdownBodyFallsBackToPlainText(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(&api.Message{Id: "m", ThreadId: "t", Payload: &api.MessagePart{MimeType: "text/plain", Body: &api.MessagePartBody{Data: base64.RawURLEncoding.EncodeToString([]byte("Order 10456\r\n\r\n\r\nTrack: https://t.example/x  \nThanks"))}}})
	}))
	defer srv.Close()
	s := Service{Accounts: testProvider{client: srv.Client()}, Endpoint: srv.URL + "/"}

	result, e := s.Get(context.Background(), access(), MessageInput{MessageID: "m", BodyFormat: "markdown"})
	if e != nil {
		t.Fatal(e)
	}

	if m := result.Message; m.BodyMIMEType != "text/plain" || m.Body != "Order 10456\n\nTrack: [url removed]\nThanks" {
		t.Fatalf("plain fallback must keep lines and mask URLs: %q %q", m.Body, m.BodyMIMEType)
	}
}

func TestGetMessageBodyFormatFallsBackToOnlyAlternative(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(&api.Message{Id: "m", ThreadId: "t", Payload: &api.MessagePart{MimeType: "text/plain", Body: &api.MessagePartBody{Data: base64.RawURLEncoding.EncodeToString([]byte("Tracking number: 123456789029"))}}})
	}))
	defer srv.Close()
	s := Service{Accounts: testProvider{client: srv.Client()}, Endpoint: srv.URL + "/"}
	no := false

	result, e := s.Get(context.Background(), access(), MessageInput{MessageID: "m", BodyFormat: "html", SanitizeContent: &no})
	if e != nil || result.Message.Body != "Tracking number: 123456789029" || result.Message.BodyMIMEType != "text/plain" {
		t.Fatal(result, e)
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
