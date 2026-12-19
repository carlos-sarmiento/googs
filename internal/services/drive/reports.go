package drive

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/drivereport"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

type ReportInput struct {
	registry.AccountInput
	Parent    string `json:"parent,omitempty"`
	Depth     *int   `json:"depth,omitempty"`
	Max       *int   `json:"max,omitempty"`
	Sort      string `json:"sort,omitempty"`
	Order     string `json:"order,omitempty"`
	AllDrives *bool  `json:"all_drives,omitempty"`
}

func (in ReportInput) Validate() error {
	if in.Depth != nil && (*in.Depth < 0 || *in.Depth > 1000) || in.Max != nil && (*in.Max < 0 || *in.Max > 100000) {
		return invalid("depth must be 0-1000 and max 0-100000")
	}

	switch in.Sort {
	case "", "path", "size", "modified", "files":
	default:
		return invalid("invalid report sort")
	}

	if in.Order != "" && in.Order != "asc" && in.Order != "desc" {
		return invalid("order must be asc or desc")
	}

	return nil
}

type ReportEntry struct {
	ID           string                       `json:"id"`
	Name         string                       `json:"name"`
	Path         string                       `json:"path"`
	ParentID     string                       `json:"parent_id"`
	MIMEType     string                       `json:"mime_type"`
	Size         int64                        `json:"size_bytes"`
	ModifiedTime string                       `json:"modified_time,omitempty"`
	WebViewLink  string                       `json:"web_view_link,omitempty"`
	Owners       []string                     `json:"owners,omitempty"`
	MD5          string                       `json:"md5,omitempty"`
	Depth        int                          `json:"depth"`
	Shortcut     *drivereport.ShortcutDetails `json:"shortcut,omitempty"`
}
type ReportResult struct {
	Items      []ReportEntry `json:"items"`
	Complete   bool          `json:"complete"`
	DepthLimit int           `json:"depth_limit"`
}
type UsageResult struct {
	Folders  []drivereport.Summary `json:"folders"`
	Complete bool                  `json:"complete"`
}
type reportSource struct {
	s         *Service
	a         core.Access
	allDrives *bool
}

func (src reportSource) Children(ctx context.Context, parent string) ([]drivereport.File, error) {
	result, e := src.s.List(ctx, src.a, ListInput{Parent: parent, AllPages: true, AllDrives: src.allDrives})
	if e != nil {
		return nil, e
	}

	files := make([]drivereport.File, 0, len(result.Items))
	for _, f := range result.Items {
		if f == nil {
			continue
		}

		v := drivereport.File{ID: f.Id, Name: f.Name, MimeType: f.MimeType, Size: f.Size, ModifiedTime: f.ModifiedTime, WebViewLink: f.WebViewLink, MD5: f.Md5Checksum}
		for _, o := range f.Owners {
			if o != nil {
				v.Owners = append(v.Owners, o.EmailAddress)
			}
		}

		if f.ShortcutDetails != nil {
			v.ShortcutDetails = &drivereport.ShortcutDetails{TargetID: f.ShortcutDetails.TargetId, TargetMimeType: f.ShortcutDetails.TargetMimeType, TargetResourceKey: f.ShortcutDetails.TargetResourceKey}
		}

		files = append(files, v)
	}

	return files, nil
}

func (s *Service) report(ctx context.Context, a core.Access, in ReportInput, defaultDepth int) (ReportResult, error) {
	depth := defaultDepth
	if in.Depth != nil {
		depth = *in.Depth
	}

	maxItems := 100000
	if in.Max != nil && *in.Max > 0 {
		maxItems = *in.Max
	}

	placements, truncated, e := drivereport.Traverse(ctx, reportSource{s: s, a: a, allDrives: in.AllDrives}, drivereport.Options{RootID: in.Parent, MaxDepth: depth, MaxItems: maxItems + 1, IncludeFiles: true, IncludeFolders: true})
	if len(placements) > maxItems {
		placements = placements[:maxItems]
		truncated = true
	}

	out := ReportResult{Items: []ReportEntry{}, Complete: !truncated, DepthLimit: depth}
	if e != nil {
		return out, fmt.Errorf("%w", e)
	}

	for _, p := range placements {
		out.Items = append(out.Items, ReportEntry{ID: p.ID, Name: p.Name, Path: p.Path, ParentID: p.ParentID, MIMEType: p.MimeType, Size: p.Size, ModifiedTime: p.ModifiedTime, WebViewLink: p.WebViewLink, Owners: p.Owners, MD5: p.MD5, Depth: p.Depth, Shortcut: p.ShortcutDetails})
	}

	sort.SliceStable(out.Items, func(i, j int) bool {
		x, y := out.Items[i], out.Items[j]
		comparison := strings.Compare(x.Path, y.Path)

		switch in.Sort {
		case "size":
			if x.Size < y.Size {
				comparison = -1
			} else if x.Size > y.Size {
				comparison = 1
			}
		case "modified":
			if x.ModifiedTime != y.ModifiedTime {
				comparison = strings.Compare(x.ModifiedTime, y.ModifiedTime)
			}
		}

		if in.Order == "desc" {
			return comparison > 0
		}

		return comparison < 0
	})

	return out, nil
}

func (s *Service) Tree(ctx context.Context, a core.Access, in ReportInput) (ReportResult, error) {
	return s.report(ctx, a, in, 2)
}

func (s *Service) Inventory(ctx context.Context, a core.Access, in ReportInput) (ReportResult, error) {
	if in.Max == nil {
		limit := 500
		in.Max = &limit
	}

	return s.report(ctx, a, in, 0)
}

func (s *Service) Usage(ctx context.Context, a core.Access, in ReportInput) (UsageResult, error) {
	root := in.Parent
	if root == "" {
		root = "root"
	}

	depth := 1
	if in.Depth != nil {
		depth = *in.Depth
	}

	placements, truncated, e := drivereport.Traverse(ctx, reportSource{s: s, a: a, allDrives: in.AllDrives}, drivereport.Options{RootID: root, MaxItems: 100001, IncludeFiles: true, IncludeFolders: true})
	if e != nil {
		return UsageResult{}, fmt.Errorf("%w", e)
	}

	if truncated || len(placements) > 100000 {
		return UsageResult{}, core.E("result_too_large", 413, "folder exceeds scan limit; select a narrower parent for complete size totals")
	}

	summaries, e := drivereport.Summarize(placements, root, depth)
	if e != nil {
		return UsageResult{}, fmt.Errorf("%w", e)
	}

	sortBy, order := in.Sort, in.Order
	if sortBy == "" {
		sortBy = "size"
	}

	if order == "" {
		order = "desc"
	}

	drivereport.SortSummaries(summaries, sortBy, order)
	complete := true

	n := 50
	if in.Max != nil {
		n = *in.Max
	}

	if n > 0 && len(summaries) > n {
		summaries = summaries[:n]
		complete = false
	}

	return UsageResult{Folders: summaries, Complete: complete}, nil
}

func (s *Service) registerReports(r *registry.Registry) error {
	if e := registry.Add(r, s.descriptor("drive.tree", "read", "Traverse a Drive folder tree with explicit depth and truncation status."), s.Tree); e != nil {
		return fmt.Errorf("%w", e)
	}

	if e := registry.Add(r, s.descriptor("drive.inventory", "read", "Inventory Drive folders and files, retaining repeated placements and shortcut metadata."), s.Inventory); e != nil {
		return fmt.Errorf("%w", e)
	}

	return wrapErr(registry.Add(r, s.descriptor("drive.du", "read", "Compute complete recursive folder sizes, counting shortcuts as zero-byte leaves."), s.Usage))
}
