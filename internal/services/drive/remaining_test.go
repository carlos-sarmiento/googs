package drive

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

func TestChangesLifecyclePollingAndAdminPolicy(t *testing.T) {
	var watchID string
	var stopped bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		switch r.URL.Path {
		case "/changes/startPageToken":
			if r.URL.Query().Get("driveId") != "shared" {
				t.Error("missing shared-drive scope")
			}

			io.WriteString(w, `{"startPageToken":"start"}`)
		case "/changes":
			if r.URL.Query().Get("includeRemoved") != "false" || r.URL.Query().Get("driveId") != "shared" {
				t.Error("change options lost")
			}

			if r.URL.Query().Get("pageToken") == "next" {
				io.WriteString(w, `{"changes":[{"fileId":"other","removed":true}],"newStartPageToken":"fresh"}`)
			} else {
				io.WriteString(w, `{"changes":[{"fileId":"wanted","file":{"id":"wanted","webContentLink":"private"}}],"nextPageToken":"next"}`)
			}
		case "/changes/watch":
			var b map[string]any
			json.NewDecoder(r.Body).Decode(&b)

			watchID = b["id"].(string)
			if _, e := uuid.Parse(watchID); e != nil {
				t.Error("channel ID not generated")
			}

			if b["address"] != "https://hooks.example/drive" || b["token"] != "secret" || r.URL.Query().Get("pageToken") != "fresh" {
				t.Error("watch options lost")
			}

			io.WriteString(w, `{"id":"channel","resourceId":"resource","token":"secret"}`)
		case "/channels/stop":
			var b map[string]any
			json.NewDecoder(r.Body).Decode(&b)
			stopped = b["id"] == "channel" && b["resourceId"] == "resource"

			w.WriteHeader(204)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	s := Service{Accounts: fixtureProvider{srv.Client()}, Endpoint: srv.URL + "/"}
	ctx := context.Background()
	a := core.Access{}

	token, e := s.StartToken(ctx, a, StartTokenInput{DriveID: "shared"})
	if e != nil || token.StartPageToken != "start" {
		t.Fatal(token, e)
	}
	no := false

	in := ChangesInput{StartTokenInput: StartTokenInput{DriveID: "shared"}, Page: "start", Max: 7, All: true, IncludeRemoved: &no}
	if e = in.Validate(); e != nil {
		t.Fatal(e)
	}

	out, e := s.Changes(ctx, a, in)
	if e != nil || !out.Complete || len(out.Items) != 2 || out.NewStartPageToken != "fresh" || out.Items[0].File.WebContentLink != "" {
		t.Fatal("changes incomplete or leaked", out, e)
	}

	polled, e := s.Poll(ctx, a, PollInput{ChangesInput: in, FilterFile: "wanted", MaxIterations: 1})
	if e != nil || len(polled.Items) != 1 || polled.Items[0].FileId != "wanted" || polled.NewStartPageToken != "fresh" {
		t.Fatal("poll filtering/cursor lost", polled, e)
	}

	channel, e := s.WatchChanges(ctx, a, WatchInput{Token: "fresh", DriveID: "shared", WebhookURL: "https://hooks.example/drive", ChannelToken: "secret", ExpirationMS: 1999999999000})
	if e != nil || channel.Token != "" || watchID == "" {
		t.Fatal(channel, e)
	}

	if _, e = s.StopChanges(ctx, a, StopInput{ChannelID: "channel", ResourceID: "resource"}); e != nil || !stopped {
		t.Fatal("channel stop", e)
	}
	r := registry.New()
	s.Register(r)

	for _, id := range []string{"drive.changes.watch", "drive.changes.stop"} {
		d, _ := r.Operation(id)
		if d.Effect != "admin" || !d.MutatesProvider {
			t.Error("webhook must require admin", id)
		}
	}

	if (WatchInput{Token: "t", WebhookURL: "http://unsafe"}).Validate() == nil {
		t.Fatal("insecure callback accepted")
	}

	if (ChangesInput{Token: "a", Page: "b"}).Validate() == nil {
		t.Fatal("conflicting cursors accepted")
	}
}

func TestShareAliasesNotificationsAndPolicy(t *testing.T) {
	var body map[string]any
	var query string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.RawQuery
		json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"permission"}`)
	}))
	defer srv.Close()
	s := Service{Accounts: fixtureProvider{srv.Client()}, Endpoint: srv.URL + "/"}
	ctx := context.Background()
	a := core.Access{}
	yes := true

	in := ShareInput{FileID: "file", To: "domain", Domain: "example.com", Discoverable: &yes}
	if _, e := s.Share(ctx, a, in); e != nil {
		t.Fatal(e)
	}

	if body["type"] != "domain" || body["role"] != "reader" || body["allowFileDiscovery"] != true || !strings.Contains(query, "sendNotificationEmail=false") {
		t.Fatal("share defaults/options lost", body, query)
	}
	body = nil

	if _, e := s.Share(ctx, a, ShareInput{FileID: "file", Email: "user@example.com", Role: "writer", Notify: &yes}); e != nil {
		t.Fatal(e)
	}

	if body["emailAddress"] != "user@example.com" || body["type"] != "user" || !strings.Contains(query, "sendNotificationEmail=true") {
		t.Fatal("user share wrong")
	}
	r := registry.New()
	s.Register(r)

	d, _ := r.Operation("drive.share")
	for _, tc := range []struct{ raw, effect string }{{`{"file_id":"file","anyone":true}`, "destructive"}, {`{"file_id":"file","type":"user","email":"user@example.com"}`, "write"}, {`{"file_id":"file","type":"user","email":"user@example.com","role":"owner","transfer_ownership":true,"notify":true}`, "admin"}} {
		_, effect, e := d.Resolve(json.RawMessage(tc.raw))
		if e != nil || effect != tc.effect {
			t.Error("unsafe share policy", effect, e)
		}
	}

	for _, in := range []ShareInput{{FileID: "file", Anyone: true, Email: "user@example.com"}, {FileID: "file", To: "user", Email: "user@example.com", Discoverable: &yes}, {FileID: "file", To: "domain", Domain: "https://example.com"}, {FileID: "file", Type: "user", Email: "user@example.com", Role: "owner", TransferOwnership: true}} {
		if in.Validate() == nil {
			t.Error("invalid permission accepted", in)
		}
	}
}

func TestRawFieldProjectionAndMultipleURLs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.URL.Query().Get("fields") == "webViewLink" {
			if strings.HasSuffix(r.URL.Path, "/one") {
				io.WriteString(w, `{"webViewLink":"https://docs.google.com/document/d/one/edit"}`)
			} else {
				io.WriteString(w, `{}`)
			}

			return
		}

		io.WriteString(w, `{"id":"file","starred":false,"unknown":{"large":9007199254740993,"zero":0},"resourceKey":"key","properties":{"p":"v"},"webContentLink":"secret","thumbnailLink":"secret","exportLinks":{"x":"secret"},"contentHints":{"thumbnail":{"image":"BASE64","mimeType":"image/png"}}}`)
	}))
	defer srv.Close()
	s := Service{Accounts: fixtureProvider{srv.Client()}, Endpoint: srv.URL + "/"}
	ctx := context.Background()
	a := core.Access{}

	raw, e := s.Raw(ctx, a, GetInput{FileID: "file"})
	if e != nil {
		t.Fatal(e)
	}

	b, _ := json.Marshal(raw)
	if strings.Contains(string(b), "BASE64") || strings.Contains(string(b), "secret") || raw["resourceKey"] != nil || !strings.Contains(string(raw["unknown"]), "9007199254740993") {
		t.Fatal("raw loss/redaction failure", string(b))
	}

	raw, e = s.Raw(ctx, a, GetInput{FileID: "file", Fields: "*"})
	if e != nil || string(raw["resourceKey"]) != `"key"` {
		t.Fatal("explicit metadata projection lost resource key", e)
	}

	file, e := s.Get(ctx, a, GetInput{FileID: "file", Fields: "id,starred"})
	if e != nil {
		t.Fatal(e)
	}

	b, _ = json.Marshal(file)
	if !strings.Contains(string(b), `"starred":false`) {
		t.Fatal("explicit false metadata omitted", string(b))
	}

	urls, e := s.URL(ctx, a, URLInput{FileIDs: []string{"one", "two"}})
	if e != nil || len(urls.URLs) != 2 || urls.URLs[0].URL != "https://docs.google.com/document/d/one/edit" || urls.URLs[1].URL != "https://drive.google.com/file/d/two/view" {
		t.Fatal("URLs lost IDs or provider link", urls, e)
	}
}

func TestBulkZeroLimitIsUnlimitedAndDefaultIs500(t *testing.T) {
	files := make([]map[string]any, 501)
	for i := range files {
		files[i] = map[string]any{"id": fmt.Sprintf("file%d", i), "name": fmt.Sprintf("File %d", i), "mimeType": "text/plain"}
	}
	var reads, writes int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method != "GET" {
			writes++
		}

		if strings.HasSuffix(r.URL.Path, "/permissions") {
			reads++

			io.WriteString(w, `{"permissions":[]}`)

			return
		}

		json.NewEncoder(w).Encode(map[string]any{"files": files})
	}))
	defer srv.Close()

	s := Service{Accounts: fixtureProvider{srv.Client()}, Endpoint: srv.URL + "/"}
	if _, e := s.RemovePublic(context.Background(), core.Access{}, BulkInput{Parent: "root"}); e == nil || reads != 0 || writes != 0 {
		t.Fatal("default truncated bulk applied")
	}

	out, e := s.RemovePublic(context.Background(), core.Access{}, BulkInput{Parent: "root", Max: intPointer(0)})
	if e != nil || !out.Complete || reads != 501 || writes != 0 {
		t.Fatal("explicit zero ignored", reads, out, e)
	}
}

func TestFileLabelsTypedSettersExactIntegerWireAndRemoval(t *testing.T) {
	var body map[string]json.RawMessage

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			if r.URL.Query().Get("maxResults") != "7" || r.URL.Query().Get("pageToken") != "cursor" || !strings.Contains(r.URL.Query().Get("fields"), "nextPageToken") {
				t.Error("file label pagination options lost")
			}

			io.WriteString(w, `{"labels":[{"id":"label"}],"nextPageToken":"next"}`)

			return
		}

		if r.URL.Path != "/files/file/modifyLabels" {
			t.Error("wrong label mutation route")
		}

		json.NewDecoder(r.Body).Decode(&body)
		io.WriteString(w, `{"modifiedLabels":[{"id":"label"}]}`)
	}))
	defer srv.Close()
	s := Service{Accounts: fixtureProvider{srv.Client()}, Endpoint: srv.URL + "/"}
	r := registry.New()
	s.Register(r)
	d, _ := r.Operation("drive.labels.file.apply")

	args := json.RawMessage(`{"account":"p","request_id":"a65b60dd-7b21-4b6a-8727-a1b74925bb0b","file_id":"file","label_id":"labels/label","fields":[{"fieldId":"text","setTextValues":["value"]},{"fieldId":"integer","setIntegerValues":["0","9007199254740993","-9223372036854775808"]},{"fieldId":"date","setDateValues":["2026-11-03"]},{"fieldId":"selection","setSelectionValues":["choice"]},{"fieldId":"user","setUserValues":["user@example.com"]},{"fieldId":"clear","unsetValues":true}]}`)
	if e := d.Validate(args); e != nil {
		t.Fatal(e)
	}

	if _, e := d.Invoke(context.Background(), core.Access{}, args); e != nil {
		t.Fatal(e)
	}

	var mods []struct {
		LabelID string                       `json:"labelId"`
		Fields  []map[string]json.RawMessage `json:"fieldModifications"`
		Remove  bool                         `json:"removeLabel"`
	}
	if e := json.Unmarshal(body["labelModifications"], &mods); e != nil {
		t.Fatal(e)
	}

	if len(mods) != 1 || mods[0].LabelID != "label" || len(mods[0].Fields) != 6 || string(mods[0].Fields[1]["setIntegerValues"]) != `["0","9007199254740993","-9223372036854775808"]` || string(mods[0].Fields[5]["unsetValues"]) != "true" {
		t.Fatalf("label setter wire mismatch %s", body["labelModifications"])
	}

	out, e := s.FileLabels(context.Background(), core.Access{}, FileLabelsInput{FilePageInput: FilePageInput{FileID: "file", Max: 7, Page: "cursor"}, Fields: "labels(id)"})
	if e != nil || out.Complete || out.NextPageToken != "next" {
		t.Fatal("file labels cursor lost", out, e)
	}

	if _, e = s.RemoveLabel(context.Background(), core.Access{}, RemoveLabelInput{FileID: "file", LabelID: "labels/label"}); e != nil {
		t.Fatal(e)
	}
	mods = nil
	json.Unmarshal(body["labelModifications"], &mods)

	if !mods[0].Remove || mods[0].LabelID != "label" {
		t.Fatal("remove did not remove label")
	}

	if (ApplyLabelInput{FileID: "file", LabelID: "label", Fields: []LabelFieldInput{{FieldID: "f", SetIntegerValues: []string{"9223372036854775808"}}}}).Validate() == nil {
		t.Fatal("out-of-range integer accepted")
	}

	remove, _ := r.Operation("drive.labels.file.remove")
	if remove.Effect != "destructive" {
		t.Fatal("label removal lacks destructive policy")
	}
}

func TestTreeInventoryUsageAndAuditUserScopes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if strings.HasSuffix(r.URL.Path, "/permissions") {
			io.WriteString(w, `{"permissions":[{"id":"wanted","type":"user","emailAddress":"User@Example.com","role":"reader"},{"id":"other","type":"domain","domain":"outside.example","role":"reader"}]}`)
			return
		}

		if r.URL.Path == "/files/file" {
			io.WriteString(w, `{"id":"file","name":"File"}`)
			return
		}

		q := r.URL.Query().Get("q")
		if strings.Contains(q, "'folder' in parents") {
			io.WriteString(w, `{"files":[{"id":"child","name":"Child","size":"10","mimeType":"text/plain","modifiedTime":"2026-11-03T00:00:00Z"}]}`)
		} else {
			io.WriteString(w, `{"files":[{"id":"file","name":"File","size":"5","mimeType":"text/plain","modifiedTime":"2026-11-01T00:00:00Z"},{"id":"folder","name":"Folder","mimeType":"application/vnd.google-apps.folder"},{"id":"shortcut","name":"Shortcut","size":"999","mimeType":"application/vnd.google-apps.shortcut","shortcutDetails":{"targetId":"folder"}}]}`)
		}
	}))
	defer srv.Close()
	s := Service{Accounts: fixtureProvider{srv.Client()}, Endpoint: srv.URL + "/"}
	ctx := context.Background()
	a := core.Access{}

	tree, e := s.Tree(ctx, a, ReportInput{Parent: "root", Depth: intPointer(1), Max: intPointer(0)})
	if e != nil || !tree.Complete || len(tree.Items) != 3 {
		t.Fatal("tree depth lost", tree, e)
	}

	inventory, e := s.Inventory(ctx, a, ReportInput{Parent: "root", Depth: intPointer(0), Max: intPointer(0), Sort: "size", Order: "desc"})
	if e != nil || len(inventory.Items) != 4 || inventory.Items[0].ID != "child" || inventory.Items[0].Path != "Folder/Child" {
		t.Fatal("inventory lost recursion/sort", inventory, e)
	}

	usage, e := s.Usage(ctx, a, ReportInput{Parent: "root", Depth: intPointer(0), Max: intPointer(0), Sort: "size", Order: "desc"})
	if e != nil || !usage.Complete || len(usage.Folders) != 2 || usage.Folders[0].Size != 15 {
		t.Fatal("usage lost recursive bytes or counted shortcuts", usage, e)
	}

	audit, e := s.AuditUser(ctx, a, AuditUserInput{FileID: "file", User: "user@example.com"})
	if e != nil || !audit.Complete || len(audit.Findings) != 1 || audit.Findings[0].Permission.Id != "wanted" {
		t.Fatal("audit user case-insensitive filter lost", audit, e)
	}

	sharing, e := s.AuditSharing(ctx, a, AuditInput{FileID: "file", InternalDomains: []string{"example.com"}, ExternalOnly: true})
	if e != nil || len(sharing.Findings) != 1 || sharing.Findings[0].Permission.Id != "other" {
		t.Fatal("audit domain filter lost", sharing, e)
	}
}

func TestRemainingDrivePolicyAndValidation(t *testing.T) {
	r := registry.New()
	if e := (&Service{}).Register(r); e != nil {
		t.Fatal(e)
	}

	for _, tc := range []struct{ id, effect string }{{"drive.audit.sharing", "read"}, {"drive.audit.user", "read"}, {"drive.bulk.remove-public", "destructive"}, {"drive.bulk.update-role", "destructive"}, {"drive.changes.list", "read"}, {"drive.changes.poll", "read"}, {"drive.changes.start-token", "read"}, {"drive.changes.watch", "admin"}, {"drive.changes.stop", "admin"}, {"drive.du", "read"}, {"drive.get", "read"}, {"drive.inventory", "read"}, {"drive.labels.file.apply", "write"}, {"drive.labels.file.list", "read"}, {"drive.labels.file.remove", "destructive"}, {"drive.raw", "read"}, {"drive.shortcut.create", "write"}, {"drive.tree", "read"}, {"drive.url", "read"}} {
		d, ok := r.Operation(tc.id)
		if !ok || d.Effect != tc.effect || d.MutatesProvider != (tc.effect != "read") {
			t.Error("wrong policy", tc.id)
		}
	}

	if (RoleInput{BulkInput: BulkInput{From: "owner", To: "writer"}}).Validate() == nil {
		t.Fatal("bulk ownership modification accepted")
	}

	if (AuditInput{FileID: "file", ReportInput: ReportInput{Parent: "folder"}}).Validate() == nil {
		t.Fatal("ambiguous audit target accepted")
	}

	if (ReportInput{Max: intPointer(-1)}).Validate() == nil {
		t.Fatal("negative scan cap accepted")
	}

	if (URLInput{FileID: "file", FileIDs: []string{"other"}}).Validate() == nil {
		t.Fatal("ambiguous URL targets accepted")
	}

	if (PollInput{ChangesInput: ChangesInput{Token: "token"}, MaxIterations: 61}).Validate() == nil {
		t.Fatal("unbounded poll accepted")
	}
}

func TestReportExactLimitIsCompleteAndBulkDeduplicatesFileIDs(t *testing.T) {
	permissionReads, writes := 0, 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "DELETE" {
			writes++

			w.WriteHeader(204)

			return
		}

		if strings.HasSuffix(r.URL.Path, "/permissions") {
			permissionReads++

			io.WriteString(w, `{"permissions":[{"id":"public","type":"anyone"}]}`)

			return
		}

		io.WriteString(w, `{"files":[{"id":"same","name":"First","mimeType":"text/plain"},{"id":"same","name":"Second","mimeType":"text/plain"}]}`)
	}))
	defer srv.Close()
	s := Service{Accounts: fixtureProvider{srv.Client()}, Endpoint: srv.URL + "/"}

	out, e := s.Inventory(context.Background(), core.Access{}, ReportInput{Parent: "root", Max: intPointer(2)})
	if e != nil || !out.Complete || len(out.Items) != 2 {
		t.Fatal("exact-limit result incorrectly truncated", out, e)
	}

	result, e := s.RemovePublic(context.Background(), core.Access{}, BulkInput{Parent: "root", Max: intPointer(0)})
	if e != nil || !result.Complete || permissionReads != 1 || writes != 1 {
		t.Fatal("same provider permission mutated repeatedly", permissionReads, writes, result, e)
	}
}
