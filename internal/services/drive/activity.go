package drive

import (
	"context"
	"fmt"
	"strings"
	"time"

	api "google.golang.org/api/driveactivity/v2"
	"google.golang.org/api/option"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

type ActivityInput struct {
	registry.AccountInput
	File        string   `json:"file,omitempty"`
	Folder      string   `json:"folder,omitempty"`
	Actions     []string `json:"actions,omitempty"`
	From        string   `json:"from,omitempty"`
	To          string   `json:"to,omitempty"`
	Filter      string   `json:"filter,omitempty"`
	Max         int64    `json:"max,omitempty"`
	Page        string   `json:"page,omitempty"`
	All         bool     `json:"all_pages,omitempty"`
	Consolidate bool     `json:"consolidate,omitempty"`
}

func (in ActivityInput) Validate() error {
	if in.File != "" && in.Folder != "" {
		return invalid("file and folder are mutually exclusive")
	}

	if in.Max < 0 || in.Max > 100 {
		return invalid("max must be 1-100")
	}

	for _, v := range []string{in.From, in.To} {
		if v != "" {
			if _, e := time.Parse(time.RFC3339, v); e != nil {
				return invalid("activity time bounds must be RFC3339")
			}
		}
	}
	_, e := in.filter()

	return e
}

func (in ActivityInput) filter() (string, error) {
	parts := []string{}
	if in.From != "" {
		parts = append(parts, fmt.Sprintf("time >= %q", in.From))
	}

	if in.To != "" {
		parts = append(parts, fmt.Sprintf("time <= %q", in.To))
	}
	names := map[string]string{"create": "CREATE", "edit": "EDIT", "delete": "DELETE", "move": "MOVE", "rename": "RENAME", "restore": "RESTORE", "comment": "COMMENT", "share": "PERMISSION_CHANGE", "permission_change": "PERMISSION_CHANGE", "label": "APPLIED_LABEL_CHANGE", "applied_label_change": "APPLIED_LABEL_CHANGE", "dlp": "DLP_CHANGE", "dlp_change": "DLP_CHANGE", "reference": "REFERENCE", "settings": "SETTINGS_CHANGE", "settings_change": "SETTINGS_CHANGE"}
	actions := []string{}

	for _, a := range in.Actions {
		v, ok := names[strings.ToLower(a)]
		if !ok {
			return "", invalid("unknown activity action")
		}

		actions = append(actions, v)
	}

	if len(actions) > 0 {
		parts = append(parts, "detail.action_detail_case:("+strings.Join(actions, " ")+")")
	}

	if in.Filter != "" {
		parts = append(parts, "("+in.Filter+")")
	}

	return strings.Join(parts, " AND "), nil
}

func (s *Service) Activity(ctx context.Context, a core.Access, in ActivityInput) (registry.Page[*api.DriveActivity], error) {
	out := registry.Page[*api.DriveActivity]{Items: []*api.DriveActivity{}}

	client, e := s.Accounts.Client(a.Account, api.DriveActivityReadonlyScope)
	if e != nil {
		return out, fmt.Errorf("%w", e)
	}

	opts := []option.ClientOption{option.WithHTTPClient(client)}
	if s.ActivityEndpoint != "" {
		opts = append(opts, option.WithEndpoint(s.ActivityEndpoint))
	}

	c, e := api.NewService(ctx, opts...)
	if e != nil {
		return out, fmt.Errorf("%w", e)
	}

	filter, e := in.filter()
	if e != nil {
		return out, e
	}

	n := in.Max
	if n == 0 {
		n = 10
	}

	request := &api.QueryDriveActivityRequest{PageSize: n, Filter: filter}
	if in.File != "" {
		request.ItemName = "items/" + strings.TrimPrefix(in.File, "items/")
	} else {
		folder := in.Folder
		if folder == "" {
			folder = "root"
		}
		request.AncestorName = "items/" + strings.TrimPrefix(folder, "items/")
	}

	if in.Consolidate {
		request.ConsolidationStrategy = &api.ConsolidationStrategy{Legacy: &api.Legacy{}}
	}
	token := in.Page

	seen := map[string]bool{}
	for {
		if seen[token] {
			return out, core.E("provider_error", 502, "Google repeated an activity cursor")
		}
		seen[token] = true
		request.PageToken = token

		p, e := c.Activity.Query(request).Context(ctx).Do()
		if e != nil {
			return out, fmt.Errorf("%w", e)
		}

		out.Items = append(out.Items, p.Activities...)
		out.NextPageToken = p.NextPageToken

		out.Complete = p.NextPageToken == ""
		if !in.All || out.Complete {
			return out, nil
		}

		if len(out.Items) > 100000 {
			return out, core.E("result_too_large", 413, "use paginated activity reads")
		}
		token = p.NextPageToken
	}
}

func (s *Service) registerActivity(r *registry.Registry) error {
	d := s.descriptor("drive.activity.query", "read", "Read Drive activity with typed time, action, and target filters.")
	d.Preflight = func(ctx context.Context, a core.Access) error {
		_, e := s.Accounts.Client(a.Account, api.DriveActivityReadonlyScope)
		return wrapErr(e)
	}

	return wrapErr(registry.Add(r, d, s.Activity))
}
