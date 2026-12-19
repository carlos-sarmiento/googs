// Package drive implements native Drive metadata and byte-transfer operations.
package drive

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/mail"
	"net/url"
	"regexp"
	"strings"

	"google.golang.org/api/drive/v3"
	gapi "google.golang.org/api/googleapi"
	"google.golang.org/api/option"

	"github.com/carlos-sarmiento/googs/internal/accounts"
	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

type Service struct {
	Accounts         accounts.Provider
	Transfers        *transfers.Store
	Endpoint         string
	LabelsEndpoint   string
	V2Endpoint       string
	ActivityEndpoint string
	DocsEndpoint     string
	TabExportBaseURL string
}

func (s *Service) client(ctx context.Context, a core.Account, write bool) (*drive.Service, error) {
	scope := drive.DriveReadonlyScope
	if write {
		scope = drive.DriveScope
	}

	client, e := s.Accounts.Client(a, scope)
	if e != nil {
		return nil, fmt.Errorf("%w", e)
	}

	opts := []option.ClientOption{option.WithHTTPClient(client)}
	if s.Endpoint != "" {
		opts = append(opts, option.WithEndpoint(s.Endpoint))
	}

	return wrapResult(drive.NewService(ctx, opts...))
}

type GetInput struct {
	registry.AccountInput
	FileID string `json:"file_id"`
	Fields string `json:"fields,omitempty"`
}
type SearchInput struct {
	registry.AccountInput
	Query     string `json:"query"`
	AllDrives *bool  `json:"all_drives,omitempty"`
	Page      string `json:"page,omitempty"`
	Max       int64  `json:"max,omitempty"`
	RawQuery  bool   `json:"raw_query,omitempty"`
	Parent    string `json:"parent,omitempty"`
	DriveID   string `json:"drive_id,omitempty"`
	PageToken string `json:"page_token,omitempty"`
	AllPages  bool   `json:"all_pages,omitempty"`
}
type ListInput struct {
	registry.AccountInput
	Query     string `json:"query,omitempty"`
	Fields    string `json:"fields,omitempty"`
	Sort      string `json:"sort,omitempty"`
	Order     string `json:"order,omitempty"`
	Page      string `json:"page,omitempty"`
	All       bool   `json:"all,omitempty"`
	AllDrives *bool  `json:"all_drives,omitempty"`
	Parent    string `json:"parent,omitempty"`
	DriveID   string `json:"drive_id,omitempty"`
	Max       int64  `json:"max,omitempty"`
	PageToken string `json:"page_token,omitempty"`
	AllPages  bool   `json:"all_pages,omitempty"`
}
type DownloadInput struct {
	GetInput
	Format string `json:"format,omitempty"`
	Tab    string `json:"tab,omitempty"`
}
type UploadInput struct {
	registry.MutationInput
	UploadID            string `json:"upload_id"`
	Name                string `json:"name,omitempty"`
	Parent              string `json:"parent,omitempty"`
	ReplaceFileID       string `json:"replace_file_id,omitempty"`
	MIMEType            string `json:"mime_type,omitempty"`
	IfVersion           *int64 `json:"if_version,omitempty"`
	Convert             bool   `json:"convert,omitempty"`
	KeepFrontmatter     bool   `json:"keep_frontmatter,omitempty"`
	ConvertTo           string `json:"convert_to,omitempty"`
	KeepRevisionForever bool   `json:"keep_revision_forever,omitempty"`
}
type MakeDirInput struct {
	registry.MutationInput
	Name   string `json:"name"`
	Parent string `json:"parent,omitempty"`
}
type CopyInput struct {
	registry.MutationInput
	FileID string `json:"file_id"`
	Name   string `json:"name,omitempty"`
	Parent string `json:"parent,omitempty"`
}
type RenameInput struct {
	registry.MutationInput
	FileID string `json:"file_id"`
	Name   string `json:"name"`
}
type MoveInput struct {
	registry.MutationInput
	FileID string `json:"file_id"`
	Parent string `json:"parent"`
}
type DeleteInput struct {
	registry.MutationInput
	FileID    string `json:"file_id"`
	Permanent bool   `json:"permanent,omitempty"`
}
type PermissionsInput struct {
	registry.AccountInput
	Page      string `json:"page,omitempty"`
	FileID    string `json:"file_id"`
	PageToken string `json:"page_token,omitempty"`
	Max       int64  `json:"max,omitempty"`
}
type ShareInput struct {
	registry.MutationInput
	FileID                string `json:"file_id"`
	Type                  string `json:"type,omitempty"`
	To                    string `json:"to,omitempty"`
	Anyone                bool   `json:"anyone,omitempty"`
	Discoverable          *bool  `json:"discoverable,omitempty"`
	Notify                *bool  `json:"notify,omitempty"`
	Role                  string `json:"role,omitempty"`
	Email                 string `json:"email,omitempty"`
	Domain                string `json:"domain,omitempty"`
	AllowDiscovery        *bool  `json:"allow_discovery,omitempty"`
	SendNotificationEmail *bool  `json:"send_notification_email,omitempty"`
	TransferOwnership     bool   `json:"transfer_ownership,omitempty"`
}
type UnshareInput struct {
	registry.MutationInput
	FileID       string `json:"file_id"`
	PermissionID string `json:"permission_id"`
}
type ShortcutInput struct {
	registry.MutationInput
	TargetID string `json:"target_id"`
	Name     string `json:"name,omitempty"`
	Parent   string `json:"parent,omitempty"`
}
type Result struct {
	Success bool `json:"success"`
}

func invalid(message string) error { return core.E("invalid_argument", 400, message) }
func required(values ...string) error {
	for _, v := range values {
		if strings.TrimSpace(v) == "" || len(v) > 2048 || strings.ContainsRune(v, 0) {
			return invalid("required identifier or text is invalid")
		}
	}

	return nil
}

func clean(f *drive.File) *drive.File {
	if f != nil {
		f.ThumbnailLink = ""
		f.WebContentLink = ""

		f.ExportLinks = nil
		if f.ContentHints != nil && f.ContentHints.Thumbnail != nil {
			f.ContentHints.Thumbnail.Image = ""
		}
	}

	return f
}

func (s *Service) Get(ctx context.Context, a core.Access, in GetInput) (*drive.File, error) {
	raw, e := s.readRawFile(ctx, a, in)
	if e != nil {
		return nil, e
	}

	data, e := json.Marshal(raw)
	if e != nil {
		return nil, fmt.Errorf("%w", e)
	}

	var file drive.File
	if e = json.Unmarshal(data, &file); e != nil {
		return nil, fmt.Errorf("%w", e)
	}

	preserveResponseFields(&file, data)

	return clean(&file), nil
}

func quote(v string) string {
	return strings.ReplaceAll(strings.ReplaceAll(v, "\\", "\\\\"), "'", "\\'")
}

func (s *Service) Search(ctx context.Context, a core.Access, in SearchInput) (registry.Page[*drive.File], error) {
	if e := in.Validate(); e != nil {
		return registry.Page[*drive.File]{}, e
	}

	if strings.TrimSpace(in.Query) == "" {
		return registry.Page[*drive.File]{}, invalid("query is required")
	}

	q := in.Query
	if !in.RawQuery && !looksLikeDriveQueryLanguage(in.Query) {
		q = "fullText contains '" + quote(in.Query) + "'"
	}

	return s.list(ctx, a, ListInput{AccountInput: in.AccountInput, Parent: in.Parent, DriveID: in.DriveID, Max: in.Max, PageToken: in.PageToken, Page: in.Page, AllDrives: in.AllDrives, AllPages: in.AllPages, Sort: "modifiedTime", Order: "desc"}, q)
}

func (s *Service) List(ctx context.Context, a core.Access, in ListInput) (registry.Page[*drive.File], error) {
	if e := in.Validate(); e != nil {
		return registry.Page[*drive.File]{}, e
	}

	if in.Parent == "" && !in.All {
		in.Parent = "root"
	}

	if in.Sort == "" {
		in.Sort = "modifiedTime"
	}

	if in.Order == "" {
		in.Order = "desc"
	}

	return s.list(ctx, a, in, in.Query)
}

func (s *Service) list(ctx context.Context, a core.Access, in ListInput, q string) (registry.Page[*drive.File], error) {
	out := registry.Page[*drive.File]{Items: []*drive.File{}}

	n := in.Max
	if n == 0 {
		n = 20
	}

	if n < 1 || n > 1000 {
		return out, invalid("max must be 1 through 1000")
	}

	c, e := s.client(ctx, a.Account, false)
	if e != nil {
		return out, e
	}

	clauses := []string{}
	if !driveTrashedPredicatePattern.MatchString(q) {
		clauses = append(clauses, "trashed = false")
	}

	if q != "" {
		clauses = append(clauses, "("+q+")")
	}

	if in.Parent != "" {
		clauses = append(clauses, "'"+quote(in.Parent)+"' in parents")
	}

	token := in.PageToken
	if token == "" {
		token = in.Page
	}

	seen := map[string]bool{}
	for {
		if seen[token] {
			return out, core.E("provider_error", 502, "Google repeated a page token")
		}
		seen[token] = true
		allDrives := in.AllDrives == nil || *in.AllDrives

		call := c.Files.List().Q(strings.Join(clauses, " and ")).PageSize(n).PageToken(token).SupportsAllDrives(true).IncludeItemsFromAllDrives(allDrives).Fields("nextPageToken,incompleteSearch,files(*)").Context(ctx)
		if in.Fields != "" {
			call = call.Fields(gapi.Field(in.Fields), "nextPageToken", "incompleteSearch")
		}

		if in.Sort != "" {
			call = call.OrderBy(in.Sort + " " + in.Order)
		}

		if in.DriveID != "" {
			call = call.DriveId(in.DriveID).Corpora("drive")
		} else if allDrives {
			call = call.Corpora("allDrives")
		}

		page, e := call.Do()
		if e != nil {
			return out, fmt.Errorf("%w", e)
		}

		if page.IncompleteSearch {
			return out, core.E("provider_error", 502, "Google returned an incomplete search; narrow to a shared drive")
		}

		for _, f := range page.Files {
			out.Items = append(out.Items, clean(f))
		}
		out.NextPageToken = page.NextPageToken

		out.Complete = page.NextPageToken == ""
		if !in.AllPages || out.Complete {
			return out, nil
		}

		if len(out.Items) > 100000 {
			return out, core.E("result_too_large", 413, "use paginated Drive queries")
		}
		token = page.NextPageToken
	}
}

var exports = map[string]struct{ mime, extension string }{"pdf": {"application/pdf", ".pdf"}, "csv": {"text/csv", ".csv"}, "xlsx": {"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", ".xlsx"}, "pptx": {"application/vnd.openxmlformats-officedocument.presentationml.presentation", ".pptx"}, "txt": {"text/plain", ".txt"}, "png": {"image/png", ".png"}, "docx": {"application/vnd.openxmlformats-officedocument.wordprocessingml.document", ".docx"}, "md": {"text/markdown", ".md"}, "html": {"text/html", ".html"}}

func (s *Service) Download(ctx context.Context, a core.Access, in DownloadInput) (transfers.Metadata, error) {
	if in.Tab != "" {
		return s.downloadTab(ctx, a, in)
	}

	c, e := s.client(ctx, a.Account, false)
	if e != nil {
		return transfers.Metadata{}, e
	}

	if e = required(in.FileID); e != nil {
		return transfers.Metadata{}, e
	}

	meta, e := c.Files.Get(in.FileID).Fields("id,name,mimeType,size").SupportsAllDrives(true).Context(ctx).Do()
	if e != nil {
		return transfers.Metadata{}, fmt.Errorf("%w", e)
	}
	name, typ := meta.Name, meta.MimeType

	format := strings.ToLower(strings.TrimSpace(in.Format))
	if strings.HasPrefix(typ, "application/vnd.google-apps.") {
		if format == "" || format == "auto" {
			format = "pdf"

			switch typ {
			case "application/vnd.google-apps.spreadsheet":
				format = "csv"
			case "application/vnd.google-apps.drawing":
				format = "png"
			case "application/vnd.google-apps.site":
				format = "html"
			}
		}

		if !validExport(typ, format) {
			return transfers.Metadata{}, invalid("export format is not supported for this Workspace file type")
		}

		v, ok := exports[format]
		if !ok {
			return transfers.Metadata{}, invalid("unsupported export format")
		}
		typ = v.mime
		name += v.extension
	} else if format != "" && format != "auto" {
		return transfers.Metadata{}, invalid("export format only applies to Google documents")
	}

	if name == "" || strings.ContainsAny(name, "/\\\r\n") {
		name = "download"
	}

	if typ == "" {
		typ = "application/octet-stream"
	}

	fetch := func(job context.Context) (io.ReadCloser, error) {
		if strings.HasPrefix(meta.MimeType, "application/vnd.google-apps.") {
			resp, e := c.Files.Export(in.FileID, typ).Context(job).Download()
			if e != nil {
				return nil, fmt.Errorf("%w", e)
			}

			return resp.Body, nil
		}

		resp, e := c.Files.Get(in.FileID).SupportsAllDrives(true).Context(job).Download()
		if e != nil {
			return nil, fmt.Errorf("%w", e)
		}

		return resp.Body, nil
	}
	if !strings.HasPrefix(meta.MimeType, "application/vnd.google-apps.") && meta.Size > 0 {
		return wrapResult(s.Transfers.PrepareDownloadSized(ctx, a, "drive.download", "drive", name, typ, meta.Size, fetch))
	}

	if strings.HasPrefix(meta.MimeType, "application/vnd.google-apps.") {
		return wrapResult(s.Transfers.PrepareDownloadBounded(ctx, a, "drive.download", "drive", name, typ, transfers.ExportMaxBytes, fetch))
	}

	return wrapResult(s.Transfers.PrepareDownload(ctx, a, "drive.download", "drive", name, typ, fetch))
}

func (s *Service) MakeDir(ctx context.Context, a core.Access, in MakeDirInput) (*drive.File, error) {
	if e := required(in.Name); e != nil {
		return nil, e
	}

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, e
	}

	f := &drive.File{Name: in.Name, MimeType: "application/vnd.google-apps.folder"}
	if in.Parent != "" {
		f.Parents = []string{in.Parent}
	}

	return wrapResult(c.Files.Create(f).SupportsAllDrives(true).Fields("*").Context(ctx).Do())
}

func (s *Service) Copy(ctx context.Context, a core.Access, in CopyInput) (*drive.File, error) {
	if e := required(in.FileID); e != nil {
		return nil, e
	}

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, e
	}

	f := &drive.File{Name: in.Name}
	if in.Parent != "" {
		f.Parents = []string{in.Parent}
	}
	out, e := c.Files.Copy(in.FileID, f).SupportsAllDrives(true).Fields("*").Context(ctx).Do()

	return clean(out), e
}

func (s *Service) Rename(ctx context.Context, a core.Access, in RenameInput) (*drive.File, error) {
	if e := required(in.FileID, in.Name); e != nil {
		return nil, e
	}

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, e
	}
	f, e := c.Files.Update(in.FileID, &drive.File{Name: in.Name}).SupportsAllDrives(true).Fields("*").Context(ctx).Do()

	return clean(f), e
}

func (s *Service) Move(ctx context.Context, a core.Access, in MoveInput) (*drive.File, error) {
	if e := required(in.FileID, in.Parent); e != nil {
		return nil, e
	}

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, e
	}

	old, e := c.Files.Get(in.FileID).SupportsAllDrives(true).Fields("parents").Context(ctx).Do()
	if e != nil {
		return nil, fmt.Errorf("%w", e)
	}
	f, e := c.Files.Update(in.FileID, &drive.File{}).AddParents(in.Parent).RemoveParents(strings.Join(old.Parents, ",")).SupportsAllDrives(true).Fields("*").Context(ctx).Do()

	return clean(f), e
}

func (s *Service) Delete(ctx context.Context, a core.Access, in DeleteInput) (Result, error) {
	if e := required(in.FileID); e != nil {
		return Result{}, e
	}

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return Result{}, e
	}

	if in.Permanent {
		e = c.Files.Delete(in.FileID).SupportsAllDrives(true).Context(ctx).Do()
	} else {
		_, e = c.Files.Update(in.FileID, &drive.File{Trashed: true}).SupportsAllDrives(true).Context(ctx).Do()
	}

	return Result{Success: e == nil}, wrapErr(e)
}

func (s *Service) Permissions(ctx context.Context, a core.Access, in PermissionsInput) (registry.Page[*drive.Permission], error) {
	out := registry.Page[*drive.Permission]{Items: []*drive.Permission{}}
	if e := required(in.FileID); e != nil {
		return out, e
	}

	c, e := s.client(ctx, a.Account, false)
	if e != nil {
		return out, e
	}

	n := in.Max
	if n == 0 {
		n = 100
	}

	if n < 1 || n > 100 {
		return out, invalid("max must be 1 through 100")
	}

	if in.Page != "" {
		if in.PageToken != "" && in.PageToken != in.Page {
			return out, invalid("page and page_token conflict")
		}
		in.PageToken = in.Page
	}

	page, e := c.Permissions.List(in.FileID).SupportsAllDrives(true).PageSize(n).PageToken(in.PageToken).Fields("*").Context(ctx).Do()
	if e != nil {
		return out, fmt.Errorf("%w", e)
	}
	out.Items = page.Permissions
	out.NextPageToken = page.NextPageToken
	out.Complete = page.NextPageToken == ""

	return out, nil
}

func (s *Service) Share(ctx context.Context, a core.Access, in ShareInput) (*drive.Permission, error) {
	normalized, e := in.normalized()
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	in = normalized
	if validateErr := in.Validate(); validateErr != nil {
		return nil, core.BeforeEffect(validateErr)
	}

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, e
	}

	p := &drive.Permission{Type: in.Type, Role: in.Role, EmailAddress: in.Email, Domain: in.Domain}
	if in.AllowDiscovery != nil {
		p.AllowFileDiscovery = *in.AllowDiscovery
		p.ForceSendFields = append(p.ForceSendFields, "AllowFileDiscovery")
	}

	call := c.Permissions.Create(in.FileID, p).SupportsAllDrives(true).TransferOwnership(in.TransferOwnership).Fields("*").Context(ctx)
	if in.SendNotificationEmail != nil {
		call = call.SendNotificationEmail(*in.SendNotificationEmail)
	}

	return wrapResult(call.Do())
}

func (s *Service) Unshare(ctx context.Context, a core.Access, in UnshareInput) (Result, error) {
	if e := required(in.FileID, in.PermissionID); e != nil {
		return Result{}, e
	}

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return Result{}, e
	}
	e = c.Permissions.Delete(in.FileID, in.PermissionID).SupportsAllDrives(true).Context(ctx).Do()

	return Result{Success: e == nil}, wrapErr(e)
}

func (s *Service) Shortcut(ctx context.Context, a core.Access, in ShortcutInput) (*drive.File, error) {
	if e := required(in.TargetID); e != nil {
		return nil, e
	}

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, e
	}

	name := in.Name
	if name == "" {
		target, err := c.Files.Get(in.TargetID).SupportsAllDrives(true).Fields("name").Context(ctx).Do()
		if err != nil {
			return nil, core.BeforeEffect(err)
		}
		name = target.Name
	}

	f := &drive.File{Name: name, MimeType: "application/vnd.google-apps.shortcut", ShortcutDetails: &drive.FileShortcutDetails{TargetId: in.TargetID}}
	if in.Parent != "" {
		f.Parents = []string{in.Parent}
	}

	return wrapResult(c.Files.Create(f).SupportsAllDrives(true).Fields("*").Context(ctx).Do())
}

type URLInput struct {
	registry.AccountInput
	FileID  string   `json:"file_id,omitempty"`
	FileIDs []string `json:"file_ids,omitempty"`
}

func (in URLInput) Validate() error {
	if in.FileID != "" && len(in.FileIDs) > 0 {
		return invalid("file_id and file_ids are mutually exclusive")
	}

	if in.FileID == "" && (len(in.FileIDs) < 1 || len(in.FileIDs) > 1000) {
		return invalid("provide 1-1000 file IDs")
	}

	if in.FileID != "" {
		return required(in.FileID)
	}

	return required(in.FileIDs...)
}

type URLItem struct {
	ID  string `json:"id"`
	URL string `json:"url"`
}
type URLResult struct {
	URL  string    `json:"url,omitempty"`
	URLs []URLItem `json:"urls"`
}

func (s *Service) URL(ctx context.Context, a core.Access, in URLInput) (URLResult, error) {
	out := URLResult{URLs: []URLItem{}}
	if e := in.Validate(); e != nil {
		return out, e
	}

	ids := in.FileIDs
	if in.FileID != "" {
		ids = []string{in.FileID}
	}

	for _, id := range ids {
		f, e := s.Get(ctx, a, GetInput{FileID: id, Fields: "webViewLink"})
		if e != nil {
			return out, e
		}

		link := f.WebViewLink
		if link == "" {
			link = "https://drive.google.com/file/d/" + url.PathEscape(id) + "/view"
		}
		out.URLs = append(out.URLs, URLItem{ID: id, URL: link})
	}

	if len(out.URLs) == 1 {
		out.URL = out.URLs[0].URL
	}

	return out, nil
}

func (s *Service) Drives(ctx context.Context, a core.Access, in ListInput) (registry.Page[*drive.Drive], error) {
	out := registry.Page[*drive.Drive]{Items: []*drive.Drive{}}
	if in.Page != "" && in.PageToken != "" && in.Page != in.PageToken {
		return out, invalid("page and page_token conflict")
	}

	c, e := s.client(ctx, a.Account, false)
	if e != nil {
		return out, e
	}

	n := in.Max
	if n == 0 {
		n = 100
	}

	if n < 1 || n > 100 {
		return out, invalid("max must be 1 through 100")
	}

	token := in.PageToken
	if token == "" {
		token = in.Page
	}

	seen := map[string]bool{}
	for {
		if seen[token] {
			return out, core.E("provider_error", 502, "Google repeated a page token")
		}
		seen[token] = true

		p, err := c.Drives.List().PageSize(n).PageToken(token).Q(in.Query).Context(ctx).Do()
		if err != nil {
			return out, fmt.Errorf("%w", err)
		}

		out.Items = append(out.Items, p.Drives...)
		out.NextPageToken = p.NextPageToken

		out.Complete = p.NextPageToken == ""
		if !in.AllPages || out.Complete {
			return out, nil
		}

		if len(out.Items) > 100000 {
			return out, core.E("result_too_large", 413, "use paginated shared drive queries")
		}
		token = p.NextPageToken
	}
}

func (s *Service) Register(r *registry.Registry) error {
	d := func(id, effect, description string) registry.Descriptor {
		return registry.Descriptor{ID: id, Name: strings.NewReplacer(".", "_", "-", "_").Replace(id), Product: "drive", Effect: effect, Description: description, Sources: []string{id}, Preflight: func(ctx context.Context, a core.Access) error {
			_, e := s.client(ctx, a.Account, effect != "read")
			return e
		}, AcceptsUpload: id == "drive.upload", MutatesProvider: effect != "read"}
	}

	registrations := []func() error{
		func() error { return registry.Add(r, d("drive.get", "read", "Read Drive file metadata."), s.Get) }, func() error {
			return registry.Add(r, d("drive.raw", "read", "Read full Drive metadata with file-byte fields removed."), s.Raw)
		}, func() error {
			return registry.Add(r, d("drive.search", "read", "Search Drive by text or query language with explicit pagination."), s.Search)
		}, func() error {
			return registry.Add(r, d("drive.ls", "read", "List files in a Drive folder or shared drive."), s.List)
		}, func() error {
			return registry.Add(r, d("drive.download", "read", "Prepare an HTTP file download or Workspace export; bytes stay outside MCP."), s.Download)
		}, func() error {
			return registry.Add(r, d("drive.upload", "write", "Create or replace a Drive file from an owned upload handle."), s.Upload)
		}, func() error { return registry.Add(r, d("drive.mkdir", "write", "Create a Drive folder."), s.MakeDir) }, func() error { return registry.Add(r, d("drive.copy", "write", "Copy a Drive file."), s.Copy) }, func() error { return registry.Add(r, d("drive.rename", "write", "Rename a Drive file."), s.Rename) }, func() error {
			return registry.Add(r, d("drive.move", "write", "Move a Drive file to a folder."), s.Move)
		}, func() error {
			return registry.Add(r, d("drive.delete", "destructive", "Trash or permanently delete a Drive file."), s.Delete)
		}, func() error {
			return registry.Add(r, d("drive.permissions", "read", "List a file's permissions."), s.Permissions)
		}, func() error {
			desc := d("drive.share", "write", "Grant a Drive permission; public access requires destructive policy and ownership transfer requires admin policy.")
			desc.Resolve = func(raw json.RawMessage) (string, string, error) {
				var in ShareInput
				if e := json.Unmarshal(raw, &in); e != nil {
					return "", "", fmt.Errorf("%w", e)
				}

				v, e := in.normalized()
				if e != nil {
					return "", "", e
				}

				if v.TransferOwnership || v.Role == "owner" {
					return "drive", "admin", nil
				}

				if v.Type == "anyone" {
					return "drive", "destructive", nil
				}

				return "drive", "write", nil
			}

			return registry.Add(r, desc, s.Share)
		}, func() error {
			return registry.Add(r, d("drive.unshare", "destructive", "Remove a Drive permission."), s.Unshare)
		}, func() error {
			return registry.Add(r, d("drive.shortcut.create", "write", "Create a Drive shortcut."), s.Shortcut)
		}, func() error {
			return registry.Add(r, d("drive.url", "read", "Return the browser URL for a Drive file ID."), s.URL)
		}, func() error { return registry.Add(r, d("drive.drives", "read", "List shared drives."), s.Drives) },
	}
	for _, register := range registrations {
		if e := register(); e != nil {
			return e
		}
	}

	if e := s.registerCommentsRevisions(r); e != nil {
		return e
	}

	if e := s.registerChanges(r); e != nil {
		return e
	}

	if e := s.registerLabels(r); e != nil {
		return e
	}

	if e := s.registerReports(r); e != nil {
		return e
	}

	if e := s.registerActivity(r); e != nil {
		return e
	}

	if e := s.registerAudit(r); e != nil {
		return e
	}

	return s.registerSync(r)
}

func (in GetInput) Validate() error      { return required(in.FileID) }
func (in RenameInput) Validate() error   { return required(in.FileID, in.Name) }
func (in MakeDirInput) Validate() error  { return required(in.Name) }
func (in CopyInput) Validate() error     { return required(in.FileID) }
func (in MoveInput) Validate() error     { return required(in.FileID, in.Parent) }
func (in DeleteInput) Validate() error   { return required(in.FileID) }
func (in UnshareInput) Validate() error  { return required(in.FileID, in.PermissionID) }
func (in ShortcutInput) Validate() error { return required(in.TargetID) }
func (in UploadInput) Validate() error {
	if in.IfVersion != nil && (in.ReplaceFileID == "" || *in.IfVersion <= 0) {
		return invalid("if_version must be positive and requires replace_file_id")
	}

	if in.ConvertTo != "" && in.ConvertTo != "doc" && in.ConvertTo != "sheet" && in.ConvertTo != "slides" {
		return invalid("convert_to must be doc, sheet, or slides")
	}

	if e := required(in.UploadID); e != nil {
		return e
	}

	if in.ReplaceFileID != "" && (in.Parent != "" || in.ConvertTo != "" || in.Convert) {
		return invalid("replacement cannot change parent or convert format")
	}

	return nil
}

func (in ShareInput) Validate() error {
	normalized, e := in.normalized()
	if e != nil {
		return e
	}
	in = normalized

	if e := required(in.FileID); e != nil {
		return e
	}

	switch in.Type {
	case "user", "group":
		if e := required(in.Email); e != nil {
			return e
		}
	case "domain":
		if e := required(in.Domain); e != nil {
			return e
		}
	case "anyone":
	default:
		return invalid("invalid permission type")
	}

	switch in.Role {
	case "reader", "commenter", "writer", "fileOrganizer", "organizer", "owner":
	default:
		return invalid("invalid permission role")
	}

	if in.Role == "owner" && !in.TransferOwnership {
		return invalid("owner role requires transfer_ownership")
	}

	return nil
}

func (in SearchInput) Validate() error {
	if in.RawQuery && in.Parent != "" {
		return invalid("parent and raw_query cannot be combined; include the parent predicate in query")
	}

	if strings.TrimSpace(in.Query) == "" {
		return invalid("query is required")
	}

	if in.Max < 0 || in.Max > 1000 {
		return invalid("max must be 1 through 1000")
	}

	if in.Page != "" && in.PageToken != "" && in.Page != in.PageToken {
		return invalid("page and page_token conflict")
	}

	if in.DriveID != "" && in.AllDrives != nil && !*in.AllDrives {
		return invalid("drive_id requires all_drives")
	}

	return nil
}

func (in ListInput) Validate() error {
	if in.All && in.Parent != "" {
		return invalid("all and parent are mutually exclusive")
	}

	if in.Max < 0 || in.Max > 1000 {
		return invalid("max must be 1 through 1000")
	}

	if in.Page != "" && in.PageToken != "" && in.Page != in.PageToken {
		return invalid("page and page_token conflict")
	}

	if in.Order != "" && in.Order != "asc" && in.Order != "desc" {
		return invalid("order must be asc or desc")
	}

	switch in.Sort {
	case "", "createdTime", "folder", "modifiedByMeTime", "modifiedTime", "name", "name_natural", "quotaBytesUsed", "recency", "sharedWithMeTime", "starred", "viewedByMeTime":
	default:
		return invalid("unsupported Drive sort key")
	}

	if in.DriveID != "" && in.AllDrives != nil && !*in.AllDrives {
		return invalid("drive_id requires all_drives")
	}

	return nil
}

var (
	driveSearchFieldComparisonPattern = regexp.MustCompile(`(?i)\b(?:mimeType|name|fullText|trashed|starred|modifiedTime|createdTime|viewedByMeTime|visibility)\b\s*(?:!=|<=|>=|=|<|>)`)
	driveSearchContainsPattern        = regexp.MustCompile(`(?i)\b(?:name|fullText)\b\s+contains\s+'`)
	driveSearchMembershipPattern      = regexp.MustCompile(`(?i)'[^']+'\s+in\s+(?:parents|owners|writers|readers)`)
	driveSearchHasPattern             = regexp.MustCompile(`(?i)\b(?:properties|appProperties)\b\s+has\s+\{`)
	driveTrashedPredicatePattern      = regexp.MustCompile(`(?i)\btrashed\b\s*(?:=|!=)\s*(?:true|false)\b`)
)

func looksLikeDriveQueryLanguage(q string) bool {
	if strings.EqualFold(q, "sharedWithMe") {
		return true
	}

	return driveSearchFieldComparisonPattern.MatchString(q) ||
		driveSearchContainsPattern.MatchString(q) ||
		driveSearchMembershipPattern.MatchString(q) ||
		driveSearchHasPattern.MatchString(q)
}

func validExport(typ, format string) bool {
	allowed := " pdf "

	switch typ {
	case "application/vnd.google-apps.document":
		allowed = " pdf docx txt md html "
	case "application/vnd.google-apps.spreadsheet":
		allowed = " pdf csv xlsx "
	case "application/vnd.google-apps.presentation":
		allowed = " pdf pptx "
	case "application/vnd.google-apps.drawing":
		allowed = " png pdf "
	case "application/vnd.google-apps.site":
		allowed = " html "
	case "application/vnd.google-apps.folder", "application/vnd.google-apps.shortcut":
		return false
	}

	return strings.Contains(allowed, " "+format+" ")
}

func (in ShareInput) normalized() (ShareInput, error) {
	if in.To != "" {
		if in.Type != "" && in.Type != in.To {
			return in, invalid("to and type conflict")
		}
		in.Type = in.To
	}

	if in.Anyone {
		if in.Type != "" && in.Type != "anyone" {
			return in, invalid("anyone conflicts with target")
		}
		in.Type = "anyone"
	}

	if in.Type == "" {
		if in.Email != "" && in.Domain == "" {
			in.Type = "user"
		} else if in.Domain != "" && in.Email == "" {
			in.Type = "domain"
		}
	}

	if in.Role == "" {
		in.Role = "reader"
	}

	if in.Discoverable != nil {
		if in.AllowDiscovery != nil && *in.AllowDiscovery != *in.Discoverable {
			return in, invalid("discoverable and allow_discovery conflict")
		}
		in.AllowDiscovery = in.Discoverable
	}

	if in.Notify != nil {
		if in.SendNotificationEmail != nil && *in.Notify != *in.SendNotificationEmail {
			return in, invalid("notify and send_notification_email conflict")
		}
		in.SendNotificationEmail = in.Notify
	}

	if in.SendNotificationEmail == nil {
		no := false
		in.SendNotificationEmail = &no
	}

	switch in.Type {
	case "anyone":
		if in.Email != "" || in.Domain != "" {
			return in, invalid("public target cannot contain email or domain")
		}
	case "user", "group":
		if in.Domain != "" {
			return in, invalid("email target cannot contain domain")
		}

		addr, e := mail.ParseAddress(in.Email)
		if e != nil || addr.Address != in.Email || addr.Name != "" {
			return in, invalid("email must be a plain email address")
		}

		if in.AllowDiscovery != nil && *in.AllowDiscovery {
			return in, invalid("discovery only applies to domain/public permissions")
		}
		in.AllowDiscovery = nil
	case "domain":
		if in.Email != "" || !validShareDomain(in.Domain) {
			return in, invalid("invalid domain target")
		}
	}

	if (in.Type == "anyone" || in.Type == "domain") && in.AllowDiscovery == nil {
		no := false
		in.AllowDiscovery = &no
	}

	if in.TransferOwnership && (in.Type != "user" || in.Role != "owner" || !*in.SendNotificationEmail) {
		return in, invalid("ownership transfer requires user/owner and notifications")
	}

	return in, nil
}

func validShareDomain(domain string) bool {
	if domain == "" || len(domain) > 253 || strings.ContainsAny(domain, "/:@") || strings.HasSuffix(domain, ".") || !strings.Contains(domain, ".") {
		return false
	}

	labels := strings.Split(domain, ".")
	for _, label := range labels {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}

		for _, r := range label {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' {
				continue
			}

			return false
		}
	}

	return true
}
