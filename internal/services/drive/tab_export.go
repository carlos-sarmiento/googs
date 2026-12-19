package drive

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"google.golang.org/api/docs/v1"
	"google.golang.org/api/drive/v3"
	"google.golang.org/api/option"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

var documentID = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// downloadTab resolves a tab by exact ID or unique title before preparing an HTTP transfer.
func (s *Service) downloadTab(ctx context.Context, a core.Access, in DownloadInput) (transfers.Metadata, error) {
	if !documentID.MatchString(in.FileID) {
		return transfers.Metadata{}, invalid("invalid document ID")
	}

	format := in.Format
	if format == "" || format == "auto" {
		format = "pdf"
	}

	switch format {
	case "pdf", "docx", "txt", "html", "md":
	default:
		return transfers.Metadata{}, invalid("unsupported tab export format")
	}

	client, err := s.Accounts.Client(a.Account, drive.DriveReadonlyScope)
	if err != nil {
		return transfers.Metadata{}, fmt.Errorf("%w", err)
	}

	opts := []option.ClientOption{option.WithHTTPClient(client)}
	if s.DocsEndpoint != "" {
		opts = append(opts, option.WithEndpoint(s.DocsEndpoint))
	}

	api, err := docs.NewService(ctx, opts...)
	if err != nil {
		return transfers.Metadata{}, fmt.Errorf("%w", err)
	}

	doc, err := api.Documents.Get(in.FileID).IncludeTabsContent(true).Context(ctx).Do()
	if err != nil {
		return transfers.Metadata{}, fmt.Errorf("%w", err)
	}
	var titles []*docs.TabProperties
	var exact *docs.TabProperties
	var visit func([]*docs.Tab)
	visit = func(tabs []*docs.Tab) {
		for _, tab := range tabs {
			if tab == nil {
				continue
			}

			p := tab.TabProperties
			if p != nil {
				if p.TabId == in.Tab {
					exact = p
				}

				if p.Title == in.Tab {
					titles = append(titles, p)
				}
			}

			visit(tab.ChildTabs)
		}
	}
	visit(doc.Tabs)

	if exact == nil {
		if len(titles) != 1 {
			return transfers.Metadata{}, invalid("tab title is missing or ambiguous; use an exact tab ID")
		}
		exact = titles[0]
	}

	base := "https://docs.google.com"
	if s.TabExportBaseURL != "" {
		base = strings.TrimRight(s.TabExportBaseURL, "/")
	}

	exportFormat := format
	if format == "md" {
		exportFormat = "markdown"
	}
	target := base + "/document/d/" + in.FileID + "/export?" + url.Values{"format": {exportFormat}, "tab": {exact.TabId}}.Encode()

	name := doc.Title + " - " + exact.Title + exports[format].extension
	if strings.ContainsAny(name, "/\\\r\n") {
		name = "document" + exports[format].extension
	}
	// Preserve the account provider's authenticated destination policy across redirects.
	exportClient := *client

	return wrapResult(s.Transfers.PrepareDownload(ctx, a, "drive.download", "drive", name, exports[format].mime, func(job context.Context) (io.ReadCloser, error) {
		req, err := http.NewRequestWithContext(job, http.MethodGet, target, nil)
		if err != nil {
			return nil, fmt.Errorf("%w", err)
		}

		resp, err := exportClient.Do(req)
		if err != nil {
			return nil, fmt.Errorf("%w", err)
		}

		if resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			return nil, core.E("provider_error", 502, "Google tab export failed")
		}

		return resp.Body, nil
	}))
}
