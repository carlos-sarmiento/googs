package drive

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	drivev2 "google.golang.org/api/drive/v2"
	"google.golang.org/api/drive/v3"
	gapi "google.golang.org/api/googleapi"
	"google.golang.org/api/option"

	"github.com/carlos-sarmiento/googs/internal/core"
)

func (s *Service) v2(ctx context.Context, a core.Account) (*drivev2.Service, error) {
	client, e := s.Accounts.Client(a, drive.DriveScope)
	if e != nil {
		return nil, fmt.Errorf("%w", e)
	}

	opts := []option.ClientOption{option.WithHTTPClient(client)}
	if s.V2Endpoint != "" {
		opts = append(opts, option.WithEndpoint(s.V2Endpoint))
	}

	return wrapResult(drivev2.NewService(ctx, opts...))
}

func conversion(name string, in UploadInput) (string, error) {
	target := in.ConvertTo
	if target == "" && in.Convert {
		switch strings.ToLower(filepath.Ext(name)) {
		case ".doc", ".docx", ".txt", ".html", ".md":
			target = "doc"
		case ".xls", ".xlsx", ".csv":
			target = "sheet"
		case ".ppt", ".pptx":
			target = "slides"
		default:
			return "", invalid("file extension cannot be auto-converted")
		}
	}

	if target == "" {
		return "", nil
	}

	mime, ok := map[string]string{"doc": "application/vnd.google-apps.document", "sheet": "application/vnd.google-apps.spreadsheet", "slides": "application/vnd.google-apps.presentation"}[target]
	if !ok {
		return "", invalid("invalid conversion target")
	}

	return mime, nil
}

func (s *Service) Upload(ctx context.Context, a core.Access, in UploadInput) (*drive.File, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	meta, e := s.Transfers.Status(ctx, in.UploadID, a)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	converted, e := conversion(meta.Filename, in)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}
	var c2 *drivev2.Service
	var etag string

	if in.ReplaceFileID != "" {
		if in.IfVersion != nil {
			c2, e = s.v2(ctx, a.Account)
			if e != nil {
				return nil, core.BeforeEffect(e)
			}

			current, getErr := c2.Files.Get(in.ReplaceFileID).SupportsAllDrives(true).Fields("id,mimeType,version,etag").Context(ctx).Do()
			if getErr != nil {
				return nil, core.BeforeEffect(getErr)
			}

			if strings.HasPrefix(current.MimeType, "application/vnd.google-apps.") {
				return nil, core.BeforeEffect(invalid("cannot replace Workspace file content"))
			}

			if current.Version != *in.IfVersion || current.Version <= 0 || strings.TrimSpace(current.Etag) == "" {
				return nil, core.BeforeEffect(core.E("conflict", 409, "Drive version changed or atomic precondition is unavailable"))
			}
			etag = current.Etag
		} else {
			current, getErr := c.Files.Get(in.ReplaceFileID).SupportsAllDrives(true).Fields("id,mimeType").Context(ctx).Do()
			if getErr != nil {
				return nil, core.BeforeEffect(getErr)
			}

			if strings.HasPrefix(current.MimeType, "application/vnd.google-apps.") {
				return nil, core.BeforeEffect(invalid("cannot replace Workspace file content"))
			}
		}
	}

	f, m, e := s.Transfers.OpenUpload(ctx, in.UploadID, a, "drive.upload")
	if e != nil {
		return nil, core.BeforeEffect(e)
	}
	defer f.Close()
	noEffect := func(e error) (*drive.File, error) {
		_ = s.Transfers.FinishUpload(ctx, in.UploadID, a, false, true)
		return nil, core.BeforeEffect(e)
	}

	name := in.Name
	if name == "" && in.ReplaceFileID == "" {
		name = m.Filename
		if converted != "" {
			switch strings.ToLower(filepath.Ext(name)) {
			case ".doc", ".docx", ".xls", ".xlsx", ".ppt", ".pptx", ".md":
				name = strings.TrimSuffix(name, filepath.Ext(name))
			}
		}
	}

	typ := in.MIMEType
	if typ == "" {
		typ = m.MIMEType
	}
	var media io.Reader = f

	if converted != "" && typ == "text/markdown" && !in.KeepFrontmatter {
		// Conversion input is bounded independently of general binary upload limits.
		if m.Size > 32<<20 {
			return noEffect(invalid("Markdown conversion is limited to 32 MiB"))
		}

		content, readAllErr := io.ReadAll(f)
		if readAllErr != nil {
			return noEffect(readAllErr)
		}
		media = bytes.NewReader(stripYAMLFrontmatter(content))
	}
	var result *drive.File

	if c2 != nil {
		call := c2.Files.Update(in.ReplaceFileID, &drivev2.File{Title: name}).SupportsAllDrives(true).Media(media, gapi.ContentType(typ), gapi.ChunkSize(0)).Pinned(in.KeepRevisionForever).Fields("id,title,mimeType,fileSize,alternateLink").Context(ctx)
		call.Header().Set("If-Match", etag)
		v, err := call.Do()

		e = err
		if e == nil {
			result = &drive.File{Id: v.Id, Name: v.Title, MimeType: v.MimeType, Size: v.FileSize, WebViewLink: v.AlternateLink}
		}

		var api *gapi.Error
		if errors.As(e, &api) && api.Code == 412 {
			return noEffect(core.E("conflict", 409, "Drive file changed after it was read; replacement was not applied"))
		}
	} else {
		metadata := &drive.File{Name: name, MimeType: converted}
		if in.Parent != "" {
			metadata.Parents = []string{in.Parent}
		}

		if in.ReplaceFileID != "" {
			result, e = c.Files.Update(in.ReplaceFileID, metadata).Media(media, gapi.ContentType(typ), gapi.ChunkSize(0)).KeepRevisionForever(in.KeepRevisionForever).SupportsAllDrives(true).Fields("*").Context(ctx).Do()
		} else {
			result, e = c.Files.Create(metadata).Media(media, gapi.ContentType(typ), gapi.ChunkSize(0)).KeepRevisionForever(in.KeepRevisionForever).SupportsAllDrives(true).Fields("*").Context(ctx).Do()
		}
	}

	if e != nil {
		return nil, fmt.Errorf("%w", e)
	}

	if e = s.Transfers.FinishUpload(ctx, in.UploadID, a, true, false); e != nil {
		return nil, fmt.Errorf("%w", e)
	}

	return clean(result), nil
}
