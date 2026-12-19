package drive

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/parity"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

func TestListSearchOptionsAndCompleteness(t *testing.T) {
	var query, order, fields, page string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("corpora") != "allDrives" {
			t.Error("all-drive corpus missing")
		}
		query = q.Get("q")
		order = q.Get("orderBy")
		fields = q.Get("fields")

		page = q.Get("pageToken")
		if q.Get("pageSize") != "20" {
			t.Error("incorrect compatibility page size")
		}

		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"files":[{"id":"file","webContentLink":"secret"}],"nextPageToken":"next"}`)
	}))
	defer srv.Close()
	s := Service{Accounts: fixtureProvider{srv.Client()}, Endpoint: srv.URL + "/"}

	p, e := s.List(context.Background(), core.Access{}, ListInput{Query: "starred = true", Fields: "files(id)", Sort: "name", Order: "asc", Page: "previous"})
	if e != nil {
		t.Fatal(e)
	}

	if !strings.Contains(query, "'root' in parents") || !strings.Contains(query, "starred = true") || order != "name asc" || page != "previous" || !strings.Contains(fields, "nextPageToken") || p.Complete || p.NextPageToken != "next" || p.Items[0].WebContentLink != "" {
		t.Fatalf("lost list options: %s %s %s %+v", query, order, fields, p)
	}

	_, e = s.List(context.Background(), core.Access{}, ListInput{All: true})
	if e != nil || strings.Contains(query, "in parents") {
		t.Fatalf("global query %q %v", query, e)
	}

	_, e = s.Search(context.Background(), core.Access{}, SearchInput{Query: "a'b", Parent: "folder", Page: "cursor"})
	if e != nil || !strings.Contains(query, `fullText contains 'a\'b'`) || !strings.Contains(query, "'folder' in parents") || page != "cursor" {
		t.Fatalf("search %q %v", query, e)
	}

	_, e = s.Search(context.Background(), core.Access{}, SearchInput{Query: "mimeType = 'image/png'", RawQuery: true})
	if e != nil || strings.Contains(query, "fullText") {
		t.Fatalf("raw search %q %v", query, e)
	}

	_, e = s.Search(context.Background(), core.Access{}, SearchInput{Query: "trashed = true"})
	if e != nil || strings.Contains(query, "trashed = false") || strings.Contains(query, "fullText") {
		t.Fatalf("explicit trash query broken %q %v", query, e)
	}
}

func TestDriveReadPolicyAndValidation(t *testing.T) {
	r := registry.New()
	if e := (&Service{}).Register(r); e != nil {
		t.Fatal(e)
	}

	for _, id := range []string{"drive.download", "drive.permissions", "drive.ls", "drive.search", "drive.drives", "drive.comments.list", "drive.revisions.list", "drive.revisions.get", "drive.activity.query", "drive.labels.get", "drive.labels.list", "drive.audit.sharing"} {
		d, ok := r.Operation(id)
		if !ok || d.Effect != "read" || d.MutatesProvider {
			t.Errorf("incorrect read policy %s", id)
		}
	}
	d, _ := r.Operation("drive.labels.get")

	product, effect, e := d.Resolve(json.RawMessage(`{"admin_access":true}`))
	if e != nil || product != "drive" || effect != "admin" {
		t.Fatal("admin access not elevated")
	}

	for _, in := range []ListInput{{All: true, Parent: "folder"}, {Sort: "invalid"}, {Order: "sideways"}, {Page: "one", PageToken: "two"}} {
		if in.Validate() == nil {
			t.Errorf("invalid list accepted %+v", in)
		}
	}

	no := false
	if (SearchInput{Query: "q", DriveID: "shared", AllDrives: &no}).Validate() == nil {
		t.Fatal("contradictory shared drive scope accepted")
	}

	if (CommentsInput{FilePageInput: FilePageInput{FileID: "file"}, Since: "invalid"}).Validate() == nil {
		t.Fatal("invalid timestamp accepted")
	}

	if (LabelInput{Name: "label", LabelOptions: LabelOptions{View: "invalid"}}).Validate() == nil {
		t.Fatal("invalid label view accepted")
	}
}

func TestCommentRevisionPaginationAndRedaction(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if strings.HasSuffix(r.URL.Path, "/comments") {
			if r.URL.Query().Get("startModifiedTime") != "2026-11-01T00:00:00Z" {
				t.Error("since missing")
			}

			if r.URL.Query().Get("pageToken") == "next" {
				io.WriteString(w, `{"comments":[{"id":"2"}]}`)
			} else {
				io.WriteString(w, `{"comments":[{"id":"1","quotedFileContent":{"value":"quote"}}],"nextPageToken":"next"}`)
			}

			return
		}

		if strings.HasSuffix(r.URL.Path, "/revisions") {
			if r.URL.Query().Get("pageSize") != "200" {
				t.Error("wrong revision default")
			}

			io.WriteString(w, `{"revisions":[{"id":"1","exportLinks":{"text/plain":"secret"}}]}`)

			return
		}

		io.WriteString(w, `{"id":"1","exportLinks":{"text/plain":"secret"}}`)
	}))
	defer srv.Close()
	s := Service{Accounts: fixtureProvider{srv.Client()}, Endpoint: srv.URL + "/"}
	in := CommentsInput{FilePageInput: FilePageInput{FileID: "file", All: true}, Since: "2026-11-01T00:00:00Z"}

	comments, e := s.Comments(context.Background(), core.Access{}, in)
	if e != nil || !comments.Complete || len(comments.Items) != 2 || comments.Items[0].QuotedFileContent != nil {
		t.Fatalf("comments %+v %v", comments, e)
	}
	in.IncludeQuoted = true

	comments, e = s.Comments(context.Background(), core.Access{}, in)
	if e != nil || comments.Items[0].QuotedFileContent.Value != "quote" {
		t.Fatal("quoted content missing")
	}

	revs, e := s.Revisions(context.Background(), core.Access{}, FilePageInput{FileID: "file"})
	if e != nil || !revs.Complete || revs.Items[0].ExportLinks != nil {
		t.Fatalf("revision data leaked %+v %v", revs, e)
	}

	rev, e := s.Revision(context.Background(), core.Access{}, RevisionInput{FileID: "file", RevisionID: "1"})
	if e != nil || rev.ExportLinks != nil {
		t.Fatal("revision get leaked export links")
	}
}

func TestLabelsActivityAndAuditProviderOptions(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		switch {
		case strings.HasSuffix(r.URL.Path, "activity:query"):
			var b map[string]any
			json.NewDecoder(r.Body).Decode(&b)

			if r.Method != "POST" || b["itemName"] != "items/file" || !strings.Contains(b["filter"].(string), "PERMISSION_CHANGE") || b["consolidationStrategy"] == nil {
				t.Errorf("activity options %+v", b)
			}

			if b["pageSize"] != float64(7) || !strings.Contains(b["filter"].(string), "2026-11-01") || !strings.Contains(b["filter"].(string), "2026-11-02") || !strings.Contains(b["filter"].(string), "actor") {
				t.Errorf("activity filters lost: %+v", b)
			}

			if b["pageToken"] == "next" {
				io.WriteString(w, `{"activities":[{}]}`)
			} else {
				io.WriteString(w, `{"activities":[{}],"nextPageToken":"next"}`)
			}
		case r.URL.Path == "/v2/labels/l":
			if r.URL.Query().Get("view") != "LABEL_VIEW_FULL" || r.URL.Query().Get("useAdminAccess") != "true" || r.URL.Query().Get("languageCode") != "en" {
				t.Errorf("label query %s", r.URL.RawQuery)
			}

			io.WriteString(w, `{"name":"labels/l"}`)
		case r.URL.Path == "/v2/labels":
			q := r.URL.Query()
			if q.Get("customer") != "customers/c" || q.Get("minimumRole") != "READER" || q.Get("publishedOnly") != "false" || q.Get("pageToken") != "cursor" {
				t.Error("label list options lost")
			}

			io.WriteString(w, `{"labels":[{"name":"labels/l"}],"nextPageToken":"next"}`)
		case strings.HasSuffix(r.URL.Path, "/permissions"):
			if r.URL.Query().Get("pageToken") == "next" {
				io.WriteString(w, `{"permissions":[{"id":"outside","type":"user","emailAddress":"other@outside.example"}]}`)
			} else {
				io.WriteString(w, `{"permissions":[{"id":"public","type":"anyone","permissionDetails":[{"inherited":true}]},{"id":"inside","type":"user","emailAddress":"user@example.com"}],"nextPageToken":"next"}`)
			}
		default:
			io.WriteString(w, `{"id":"file","name":"File"}`)
		}
	}))
	defer srv.Close()
	s := Service{Accounts: fixtureProvider{srv.Client()}, Endpoint: srv.URL + "/", LabelsEndpoint: srv.URL + "/", ActivityEndpoint: srv.URL + "/"}

	label, e := s.Label(context.Background(), core.Access{}, LabelInput{Name: "l", LabelOptions: LabelOptions{Language: "en", AdminAccess: true}})
	if e != nil || label.Name != "labels/l" {
		t.Fatal(e)
	}
	no := false

	labels, e := s.Labels(context.Background(), core.Access{}, LabelsInput{Page: "cursor", Customer: "customers/c", MinimumRole: "READER", PublishedOnly: &no})
	if e != nil || labels.Complete || labels.NextPageToken != "next" {
		t.Fatal(e)
	}

	activity, e := s.Activity(context.Background(), core.Access{}, ActivityInput{File: "file", Actions: []string{"share"}, Consolidate: true, Max: 7, Page: "start", All: true, From: "2026-11-01T00:00:00Z", To: "2026-11-02T00:00:00Z", Filter: "actor:me"})
	if e != nil || !activity.Complete || len(activity.Items) != 2 {
		t.Fatal(e)
	}
	a := core.Access{Account: core.Account{Selector: "me@example.com"}}

	audit, e := s.AuditSharing(context.Background(), a, AuditInput{FileID: "file"})
	if e != nil || !audit.Complete || len(audit.Findings) != 2 || !audit.Findings[0].Inherited {
		t.Fatalf("audit %+v %v", audit, e)
	}
}

func TestDriveFieldReviewsMatchSchemas(t *testing.T) {
	b, e := os.ReadFile("../../../testdata/parity-evidence/operation-inventory.json")
	if e != nil {
		t.Fatal(e)
	}

	var inv parity.Inventory
	if e = json.Unmarshal(b, &inv); e != nil {
		t.Fatal(e)
	}

	b, e = os.ReadFile("../../../testdata/parity-evidence/drive-parity-reviews.json")
	if e != nil {
		t.Fatal(e)
	}

	var reviews map[string]parity.Review
	if e = json.Unmarshal(b, &reviews); e != nil {
		t.Fatal(e)
	}

	r := registry.New()
	if e = (&Service{}).Register(r); e != nil {
		t.Fatal(e)
	}

	report, e := parity.Analyze(inv, r, reviews)
	if e != nil {
		t.Fatal(e)
	}

	for _, row := range report.Operations {
		if _, ok := reviews[row.ID]; ok && row.State != "qualified" && row.State != "operator_only" {
			t.Error(row.ID, row.Gaps)
		}
	}

	if report.Qualified+report.OperatorOnly != len(reviews) {
		t.Fatal("review qualification count mismatch")
	}
}

type scopeProvider struct{ scopes []string }

func (p *scopeProvider) Client(_ core.Account, scopes ...string) (*http.Client, error) {
	p.scopes = scopes
	return http.DefaultClient, nil
}

func TestDriveScopePreflight(t *testing.T) {
	p := &scopeProvider{}

	r := registry.New()
	if e := (&Service{Accounts: p}).Register(r); e != nil {
		t.Fatal(e)
	}

	for _, tc := range []struct{ id, capability, scope string }{
		{"drive.search", "drive.read", "https://www.googleapis.com/auth/drive.readonly"},
		{"drive.labels.get", "drive.read", "https://www.googleapis.com/auth/drive.labels.readonly"},
		{"drive.labels.get", "drive.admin", "https://www.googleapis.com/auth/drive.admin.labels.readonly"},
		{"drive.activity.query", "drive.read", "https://www.googleapis.com/auth/drive.activity.readonly"},
	} {
		d, _ := r.Operation(tc.id)
		if e := d.Preflight(context.Background(), core.Access{Capability: tc.capability}); e != nil {
			t.Fatal(e)
		}

		if len(p.scopes) != 1 || p.scopes[0] != tc.scope {
			t.Errorf("%s requested scopes %v", tc.id, p.scopes)
		}
	}
}

func TestMutationPolicyAndUploadValidation(t *testing.T) {
	r := registry.New()
	if e := (&Service{}).Register(r); e != nil {
		t.Fatal(e)
	}

	for _, tc := range []struct{ id, effect string }{{"drive.upload", "write"}, {"drive.rename", "write"}, {"drive.move", "write"}, {"drive.copy", "write"}, {"drive.mkdir", "write"}, {"drive.delete", "destructive"}, {"drive.unshare", "destructive"}, {"drive.bulk.remove-public", "destructive"}, {"drive.bulk.update-role", "destructive"}} {
		d, _ := r.Operation(tc.id)
		if d.Effect != tc.effect || !d.MutatesProvider {
			t.Errorf("unsafe policy %s %+v", tc.id, d)
		}
	}
	d, _ := r.Operation("drive.sync.push")

	_, effect, e := d.Resolve(json.RawMessage(`{"parent":"root","entries":[{"relative_path":"dir","kind":"directory"}]}`))
	if e != nil || effect != "read" {
		t.Fatal("preview requires mutation policy")
	}

	_, effect, e = d.Resolve(json.RawMessage(`{"parent":"root","entries":[{"relative_path":"dir","kind":"directory"}],"apply":true,"request_id":"a65b60dd-7b21-4b6a-8727-a1b74925bb0b"}`))
	if e != nil || effect != "write" {
		t.Fatal("apply lacks write policy")
	}

	version := int64(1)
	for _, in := range []UploadInput{{UploadID: "u", IfVersion: &version}, {UploadID: "u", ReplaceFileID: "f", Parent: "p"}, {UploadID: "u", ReplaceFileID: "f", Convert: true}, {UploadID: "u", ConvertTo: "bad"}} {
		if in.Validate() == nil {
			t.Errorf("invalid upload accepted %+v", in)
		}
	}
}

func TestBulkPermissionPlanAndPartialOutcome(t *testing.T) {
	for _, remove := range []bool{false, true} {
		t.Run(map[bool]string{false: "roles", true: "remove"}[remove], func(t *testing.T) {
			var reads, writes int

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				if r.Method == "GET" {
					reads++

					if strings.HasSuffix(r.URL.Path, "/permissions") {
						io.WriteString(w, `{"permissions":[{"id":"inherited","type":"anyone","role":"reader","permissionDetails":[{"inherited":true}]},{"id":"first","type":"anyone","role":"reader"},{"id":"second","type":"anyone","role":"reader"},{"id":"unmatched","type":"user","role":"writer"}]}`)
					} else {
						io.WriteString(w, `{"id":"file","name":"File"}`)
					}

					return
				}

				if reads != 2 {
					t.Error("mutation before complete scan")
				}

				writes++

				if strings.Contains(r.URL.Path, "inherited") {
					t.Error("attempted inherited permission mutation")
				}

				if remove {
					if r.Method != "DELETE" {
						t.Error("not delete")
					}
				} else {
					var b map[string]any
					json.NewDecoder(r.Body).Decode(&b)

					if b["role"] != "commenter" || r.Method != "PATCH" {
						t.Error("role patch incorrect")
					}
				}

				if writes == 2 {
					w.WriteHeader(503)
					io.WriteString(w, `{"error":{"code":503,"message":"unknown"}}`)
				} else {
					io.WriteString(w, `{"id":"first","role":"commenter"}`)
				}
			}))
			defer srv.Close()
			s := Service{Accounts: fixtureProvider{srv.Client()}, Endpoint: srv.URL + "/"}
			in := BulkInput{FileID: "file", From: "reader", To: "commenter", Type: "anyone"}
			var result BulkResult

			var e error
			if remove {
				result, e = s.RemovePublic(context.Background(), core.Access{}, in)
			} else {
				result, e = s.UpdateRole(context.Background(), core.Access{}, RoleInput{BulkInput: in})
			}

			if e != nil || result.Complete || writes != 2 || len(result.Items) != 3 || result.Items[0].State != "skipped_inherited" || result.Items[1].State != "completed" || result.Items[2].State != "outcome_unknown" {
				t.Fatalf("unsafe outcome %+v %v", result, e)
			}
		})
	}
}

func TestBulkRefusesTruncatedScan(t *testing.T) {
	writes := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method != "GET" {
			writes++
		}

		io.WriteString(w, `{"files":[{"id":"one","name":"One","mimeType":"text/plain"},{"id":"two","name":"Two","mimeType":"text/plain"}]}`)
	}))
	defer srv.Close()
	s := Service{Accounts: fixtureProvider{srv.Client()}, Endpoint: srv.URL + "/"}

	_, e := s.RemovePublic(context.Background(), core.Access{}, BulkInput{Parent: "root", Max: intPointer(1)})
	if e == nil || writes != 0 {
		t.Fatalf("truncated plan mutated provider writes=%d err=%v", writes, e)
	}
}

func TestMetadataMutationRequestsAndPermissionPagination(t *testing.T) {
	var method, path, query string
	var body map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path, query = r.Method, r.URL.Path, r.URL.RawQuery

		body = nil
		if r.Body != nil {
			json.NewDecoder(r.Body).Decode(&body)
		}

		w.Header().Set("Content-Type", "application/json")

		switch {
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "permissions"):
			io.WriteString(w, `{"permissions":[{"id":"permission"}],"nextPageToken":"next"}`)
		case r.Method == "GET":
			io.WriteString(w, `{"parents":["old"]}`)
		case r.Method == "DELETE":
			w.WriteHeader(204)
		default:
			io.WriteString(w, `{"id":"result"}`)
		}
	}))
	defer srv.Close()
	s := Service{Accounts: fixtureProvider{srv.Client()}, Endpoint: srv.URL + "/"}
	ctx := context.Background()

	a := core.Access{}
	if _, e := s.MakeDir(ctx, a, MakeDirInput{Name: "Folder", Parent: "parent"}); e != nil || body["mimeType"] != "application/vnd.google-apps.folder" || body["parents"].([]any)[0] != "parent" {
		t.Fatal("mkdir metadata", e)
	}

	if _, e := s.Copy(ctx, a, CopyInput{FileID: "source", Name: "Copy", Parent: "parent"}); e != nil || path != "/files/source/copy" || body["name"] != "Copy" {
		t.Fatal("copy request", e)
	}

	if _, e := s.Rename(ctx, a, RenameInput{FileID: "file", Name: "New"}); e != nil || method != "PATCH" || body["name"] != "New" {
		t.Fatal("rename request", e)
	}

	if _, e := s.Move(ctx, a, MoveInput{FileID: "file", Parent: "new"}); e != nil || !strings.Contains(query, "addParents=new") || !strings.Contains(query, "removeParents=old") {
		t.Fatal("move parents", e)
	}

	if _, e := s.Delete(ctx, a, DeleteInput{FileID: "file"}); e != nil || method != "PATCH" || body["trashed"] != true {
		t.Fatal("trash request", e)
	}

	if _, e := s.Delete(ctx, a, DeleteInput{FileID: "file", Permanent: true}); e != nil || method != "DELETE" {
		t.Fatal("permanent request", e)
	}

	if _, e := s.Unshare(ctx, a, UnshareInput{FileID: "file", PermissionID: "permission"}); e != nil || method != "DELETE" || path != "/files/file/permissions/permission" {
		t.Fatal("unshare request", e)
	}

	p, e := s.Permissions(ctx, a, PermissionsInput{FileID: "file", Page: "cursor", Max: 7})
	if e != nil || p.Complete || p.NextPageToken != "next" || !strings.Contains(query, "pageToken=cursor") || !strings.Contains(query, "pageSize=7") {
		t.Fatal("permissions pagination", e)
	}
}

func TestCommentMutationAndReadWorkflows(t *testing.T) {
	var method, path string
	var body map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path = r.Method, r.URL.Path

		body = nil
		if r.Body != nil {
			json.NewDecoder(r.Body).Decode(&body)
		}

		w.Header().Set("Content-Type", "application/json")

		if r.Method == "DELETE" {
			w.WriteHeader(204)
		} else {
			io.WriteString(w, `{"id":"comment","content":"Text"}`)
		}
	}))
	defer srv.Close()
	s := Service{Accounts: fixtureProvider{srv.Client()}, Endpoint: srv.URL + "/"}
	a := core.Access{}

	ctx := context.Background()
	if _, e := s.Comment(ctx, a, CommentInput{FileID: "file", CommentID: "comment"}); e != nil || method != "GET" || path != "/files/file/comments/comment" {
		t.Fatal("comment read", e)
	}

	if _, e := s.CreateComment(ctx, a, CommentCreateInput{FileID: "file", Content: "Text", Quoted: "quote"}); e != nil || method != "POST" || body["content"] != "Text" || body["quotedFileContent"].(map[string]any)["value"] != "quote" {
		t.Fatal("comment create", e)
	}

	if _, e := s.UpdateComment(ctx, a, CommentUpdateInput{CommentCreateInput: CommentCreateInput{FileID: "file", Content: "New"}, CommentID: "comment"}); e != nil || method != "PATCH" || body["content"] != "New" {
		t.Fatal("comment update", e)
	}

	base := CommentDeleteInput{FileID: "file", CommentID: "comment"}
	if _, e := s.Reply(ctx, a, ReplyInput{CommentDeleteInput: base, Content: "Reply", Action: "resolve"}); e != nil || path != "/files/file/comments/comment/replies" || body["action"] != "resolve" || body["content"] != "Reply" {
		t.Fatal("comment reply", e)
	}

	if _, e := s.ResolveComment(ctx, a, ResolveInput{CommentDeleteInput: base, Message: "Done"}); e != nil || body["action"] != "resolve" || body["content"] != "Done" {
		t.Fatal("resolve", e)
	}

	if _, e := s.ReopenComment(ctx, a, ResolveInput{CommentDeleteInput: base, Message: "Again"}); e != nil || body["action"] != "reopen" || body["content"] != "Again" {
		t.Fatal("reopen", e)
	}

	if _, e := s.DeleteComment(ctx, a, base); e != nil || method != "DELETE" || path != "/files/file/comments/comment" {
		t.Fatal("comment delete", e)
	}
	r := registry.New()
	s.Register(r)

	for _, tc := range []struct{ id, effect string }{{"get", "read"}, {"create", "write"}, {"update", "write"}, {"delete", "destructive"}, {"reply", "write"}, {"resolve", "write"}, {"reopen", "write"}} {
		d, _ := r.Operation("drive.comments." + tc.id)
		if d.Effect != tc.effect || d.MutatesProvider != (tc.effect != "read") {
			t.Error("comment policy mismatch", tc.id)
		}
	}

	if (ReplyInput{CommentDeleteInput: base, Action: "unexpected"}).Validate() == nil {
		t.Fatal("invalid reply action accepted")
	}
}

func intPointer(n int) *int { return &n }
