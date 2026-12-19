package drive

import (
	"context"
	"crypto/md5" //nolint:gosec // Google Drive's binary content checksum is MD5.
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"google.golang.org/api/drive/v3"
	gapi "google.golang.org/api/googleapi"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/strictjson"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

type ManifestEntry struct {
	RelativePath string `json:"relative_path"`
	Kind         string `json:"kind"`
	UploadID     string `json:"upload_id,omitempty"`
}
type SyncInput struct {
	registry.AccountInput
	RequestID string          `json:"request_id,omitempty"`
	Parent    string          `json:"parent"`
	Entries   []ManifestEntry `json:"entries"`
	Apply     bool            `json:"apply,omitempty"`
	AllDrives *bool           `json:"all_drives,omitempty"`
}

func (in SyncInput) Validate() error {
	if e := required(in.Parent); e != nil {
		return e
	}

	if len(in.Entries) == 0 || len(in.Entries) > 10000 {
		return invalid("manifest requires 1-10000 entries")
	}

	if in.Apply {
		parsed, e := uuid.Parse(in.RequestID)
		if e != nil || parsed.String() != in.RequestID {
			return invalid("apply requires canonical request_id UUID")
		}
	}
	seen := map[string]string{}
	handles := map[string]bool{}

	for _, v := range in.Entries {
		p := v.RelativePath
		if strings.IndexFunc(p, unicode.IsControl) >= 0 || p == "" || len(p) > 4096 || !utf8.ValidString(p) || strings.ContainsAny(p, "\\\x00\r\n") || strings.HasPrefix(p, "/") || path.Clean(p) != p || p == "." || p == ".." || strings.HasPrefix(p, "../") || strings.Contains(p, ":") {
			return invalid("manifest paths must be clean relative paths without traversal")
		}

		if _, ok := seen[p]; ok {
			return invalid("duplicate manifest path")
		}

		if v.Kind != "file" && v.Kind != "directory" {
			return invalid("manifest kind must be file or directory; symlinks are not accepted")
		}

		if v.Kind == "file" {
			if v.UploadID == "" || handles[v.UploadID] {
				return invalid("files require unique upload handles")
			}
			handles[v.UploadID] = true
		} else if v.UploadID != "" {
			return invalid("directory entries cannot contain upload handles")
		}
		seen[p] = v.Kind
	}

	for _, v := range in.Entries {
		parent := path.Dir(v.RelativePath)
		if parent != "." && seen[parent] != "directory" {
			return invalid("nested manifest paths require explicit parent directory entries")
		}
	}

	return nil
}

type SyncAction struct {
	Path       string `json:"path"`
	Action     string `json:"action"`
	FileID     string `json:"file_id,omitempty"`
	ParentPath string `json:"parent_path"`
	State      string `json:"state"`
	UploadID   string `json:"upload_id,omitempty"`
	Size       int64  `json:"size_bytes,omitempty"`
}
type SyncResult struct {
	Actions  []SyncAction `json:"actions"`
	Applied  bool         `json:"applied"`
	Complete bool         `json:"complete"`
}
type syncMedia struct {
	file   io.ReadSeekCloser
	meta   transfers.Metadata
	md5    string
	retain bool
}

func (s *Service) Sync(ctx context.Context, a core.Access, in SyncInput) (SyncResult, error) {
	out := SyncResult{Actions: []SyncAction{}, Complete: true, Applied: in.Apply}
	if e := in.Validate(); e != nil {
		return out, core.BeforeEffect(e)
	}

	c, e := s.client(ctx, a.Account, in.Apply)
	if e != nil {
		return out, core.BeforeEffect(e)
	}

	root, e := c.Files.Get(in.Parent).SupportsAllDrives(true).Fields("id,mimeType").Context(ctx).Do()
	if e != nil {
		return out, core.BeforeEffect(e)
	}

	if root.MimeType != "application/vnd.google-apps.folder" {
		return out, core.BeforeEffect(invalid("sync destination must be an existing Drive folder"))
	}

	media := map[string]*syncMedia{}
	defer func() {
		for id, m := range media {
			_ = m.file.Close()

			if !m.retain {
				_ = s.Transfers.FinishUpload(ctx, id, a, false, true)
			}
		}
	}()

	for _, entry := range in.Entries {
		if entry.Kind != "file" {
			continue
		}

		f, m, openUploadErr := s.Transfers.OpenUpload(ctx, entry.UploadID, a, "drive.sync.push")
		if openUploadErr != nil {
			return out, core.BeforeEffect(openUploadErr)
		}
		item := &syncMedia{file: f, meta: m}
		media[entry.UploadID] = item

		hash := md5.New() //nolint:gosec // compared with Drive's md5Checksum, not used for security
		if _, openUploadErr = io.Copy(hash, f); openUploadErr != nil {
			return out, core.BeforeEffect(openUploadErr)
		}
		item.md5 = hex.EncodeToString(hash.Sum(nil))

		if _, openUploadErr = f.Seek(0, io.SeekStart); openUploadErr != nil {
			return out, core.BeforeEffect(openUploadErr)
		}
	}
	entries := append([]ManifestEntry{}, in.Entries...)
	sort.Slice(entries, func(i, j int) bool {
		left, right := strings.Count(entries[i].RelativePath, "/"), strings.Count(entries[j].RelativePath, "/")
		if left != right {
			return left < right
		}

		if entries[i].Kind != entries[j].Kind {
			return entries[i].Kind == "directory"
		}

		return entries[i].RelativePath < entries[j].RelativePath
	})
	ids := map[string]string{".": root.Id}
	children := map[string]map[string][]*drive.File{}

	for _, entry := range entries {
		parentPath := path.Dir(entry.RelativePath)
		parentID := ids[parentPath]

		names, loaded := children[parentPath]
		if !loaded {
			names = map[string][]*drive.File{}

			if parentID != "" {
				p, listErr := s.List(ctx, a, ListInput{Parent: parentID, AllPages: true, AllDrives: in.AllDrives})
				if listErr != nil {
					return out, core.BeforeEffect(listErr)
				}

				for _, f := range p.Items {
					names[f.Name] = append(names[f.Name], f)
				}
			}
			children[parentPath] = names
		}

		matches := names[path.Base(entry.RelativePath)]
		if len(matches) > 1 {
			return out, core.BeforeEffect(core.E("conflict", 409, "destination has duplicate names; resolve ambiguity before syncing"))
		}

		action := SyncAction{Path: entry.RelativePath, ParentPath: parentPath, UploadID: entry.UploadID, State: "planned"}
		switch {
		case len(matches) == 1:
			f := matches[0]

			action.FileID = f.Id
			if entry.Kind == "directory" {
				if f.MimeType != "application/vnd.google-apps.folder" {
					return out, core.BeforeEffect(invalid("manifest directory collides with remote file"))
				}
				ids[entry.RelativePath] = f.Id
				action.Action = "skip_directory"
			} else {
				if strings.HasPrefix(f.MimeType, "application/vnd.google-apps.") {
					return out, core.BeforeEffect(invalid("binary sync cannot replace Workspace files"))
				}
				action.Action = "update_file"
				m := media[entry.UploadID]

				action.Size = m.meta.Size
				if f.Md5Checksum != "" && f.Md5Checksum == m.md5 {
					action.Action = "skip_file"
				}
			}
		case entry.Kind == "directory":
			action.Action = "create_directory"
		default:
			action.Action = "create_file"
			action.Size = media[entry.UploadID].meta.Size
		}

		out.Actions = append(out.Actions, action)
	}

	if !in.Apply {
		return out, nil
	}

	for i := range out.Actions {
		action := &out.Actions[i]

		parentID := ids[action.ParentPath]
		switch action.Action {
		case "skip_directory", "skip_file":
			action.State = "skipped"
			continue
		case "create_directory":
			f, err := c.Files.Create(&drive.File{Name: path.Base(action.Path), MimeType: "application/vnd.google-apps.folder", Parents: []string{parentID}}).SupportsAllDrives(true).Fields("id").Context(ctx).Do()

			e = err
			if e == nil {
				action.FileID = f.Id
				ids[action.Path] = f.Id
			}
		case "create_file", "update_file":
			m := media[action.UploadID]

			m.retain = true
			if action.Action == "create_file" {
				f, err := c.Files.Create(&drive.File{Name: path.Base(action.Path), Parents: []string{parentID}}).SupportsAllDrives(true).Media(m.file, gapi.ContentType(m.meta.MIMEType), gapi.ChunkSize(0)).Fields("id").Context(ctx).Do()

				e = err
				if e == nil {
					action.FileID = f.Id
				}
			} else {
				_, e = c.Files.Update(action.FileID, &drive.File{}).SupportsAllDrives(true).Media(m.file, gapi.ContentType(m.meta.MIMEType), gapi.ChunkSize(0)).Fields("id").Context(ctx).Do()
			}

			if e == nil {
				e = s.Transfers.FinishUpload(ctx, action.UploadID, a, true, false)
			}
		}

		if e != nil {
			action.State = "outcome_unknown"
			out.Complete = false

			return out, nil
		}
		action.State = "completed"
	}

	return out, nil
}

func (s *Service) registerSync(r *registry.Registry) error {
	d := s.descriptor("drive.sync.push", "read", "Preview or apply an owned-upload manifest to a Drive folder. Never deletes remote files; partial outcomes are explicit.")
	d.AcceptsUpload = true
	d.MutatesProvider = true
	d.Resolve = func(b json.RawMessage) (string, string, error) {
		var in SyncInput
		if e := strictjson.Decode(b, &in); e != nil {
			return "", "", fmt.Errorf("%w", e)
		}

		if in.Apply {
			return "drive", "write", nil
		}

		return "drive", "read", nil
	}
	d.Preflight = func(ctx context.Context, a core.Access) error {
		_, e := s.client(ctx, a.Account, !strings.HasSuffix(a.Capability, ".read"))
		return e
	}

	return wrapErr(registry.Add(r, d, s.Sync))
}
