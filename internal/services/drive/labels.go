package drive

import (
	"context"
	"encoding/json"
	"fmt"
	"net/mail"
	"strconv"
	"strings"
	"time"

	"google.golang.org/api/drive/v3"
	labels "google.golang.org/api/drivelabels/v2"
	gapi "google.golang.org/api/googleapi"
	"google.golang.org/api/option"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/strictjson"
)

type LabelOptions struct {
	Language    string `json:"language,omitempty"`
	View        string `json:"view,omitempty"`
	AdminAccess bool   `json:"admin_access,omitempty"`
	Fields      string `json:"fields,omitempty"`
}

func (in LabelOptions) Validate() error {
	if in.View != "" && in.View != "LABEL_VIEW_BASIC" && in.View != "LABEL_VIEW_FULL" {
		return invalid("view must be LABEL_VIEW_BASIC or LABEL_VIEW_FULL")
	}

	return nil
}

type LabelsInput struct {
	registry.AccountInput
	LabelOptions
	Max           int64  `json:"max,omitempty"`
	Page          string `json:"page,omitempty"`
	Customer      string `json:"customer,omitempty"`
	MinimumRole   string `json:"minimum_role,omitempty"`
	PublishedOnly *bool  `json:"published_only,omitempty"`
}

func (in LabelsInput) Validate() error {
	if in.Max < 0 || in.Max > 1000 {
		return invalid("max must be 1-1000")
	}

	return in.LabelOptions.Validate()
}

type LabelInput struct {
	registry.AccountInput
	LabelOptions
	Name string `json:"name"`
}

func (in LabelInput) Validate() error {
	if e := required(in.Name); e != nil {
		return e
	}

	return in.LabelOptions.Validate()
}

type FileLabelsInput struct {
	FilePageInput
	Fields string `json:"fields,omitempty"`
}
type ApplyLabelInput struct {
	registry.MutationInput
	FileID  string            `json:"file_id"`
	LabelID string            `json:"label_id"`
	Fields  []LabelFieldInput `json:"fields,omitempty"`
}

type LabelFieldInput struct {
	FieldID            string   `json:"fieldId"`
	SetTextValues      []string `json:"setTextValues,omitempty"`
	SetSelectionValues []string `json:"setSelectionValues,omitempty"`
	SetIntegerValues   []string `json:"setIntegerValues,omitempty" jsonschema:"Exact signed 64-bit decimal strings, matching Google's Int64s JSON wire representation"`
	SetDateValues      []string `json:"setDateValues,omitempty"`
	SetUserValues      []string `json:"setUserValues,omitempty"`
	UnsetValues        bool     `json:"unsetValues,omitempty"`
}

func (in ApplyLabelInput) Validate() error {
	if e := required(in.FileID, strings.TrimPrefix(in.LabelID, "labels/")); e != nil {
		return e
	}

	for _, f := range in.Fields {
		if e := required(f.FieldID); e != nil {
			return e
		}
		n := 0

		for _, set := range []bool{f.SetTextValues != nil, f.SetSelectionValues != nil, f.SetIntegerValues != nil, f.SetDateValues != nil, f.SetUserValues != nil, f.UnsetValues} {
			if set {
				n++
			}
		}

		if n != 1 {
			return invalid("each label field requires exactly one value setter or unsetValues")
		}

		for _, v := range f.SetIntegerValues {
			if _, e := strconv.ParseInt(v, 10, 64); e != nil {
				return invalid("label integers require signed 64-bit decimal strings")
			}
		}

		for _, v := range f.SetDateValues {
			if _, e := time.Parse("2006-01-02", v); e != nil {
				return invalid("label date must be YYYY-MM-DD")
			}
		}

		for _, v := range f.SetUserValues {
			a, e := mail.ParseAddress(v)
			if e != nil || a.Address != v || a.Name != "" {
				return invalid("label users require plain email addresses")
			}
		}
	}

	return nil
}

func (in ApplyLabelInput) modifications() []*drive.LabelFieldModification {
	out := make([]*drive.LabelFieldModification, 0, len(in.Fields))
	for _, f := range in.Fields {
		m := &drive.LabelFieldModification{FieldId: f.FieldID, SetTextValues: f.SetTextValues, SetSelectionValues: f.SetSelectionValues, SetDateValues: f.SetDateValues, SetUserValues: f.SetUserValues, UnsetValues: f.UnsetValues}
		for _, value := range f.SetIntegerValues {
			v, _ := strconv.ParseInt(value, 10, 64)
			m.SetIntegerValues = append(m.SetIntegerValues, v)
		}

		if f.SetTextValues != nil {
			m.ForceSendFields = append(m.ForceSendFields, "SetTextValues")
		}

		if f.SetSelectionValues != nil {
			m.ForceSendFields = append(m.ForceSendFields, "SetSelectionValues")
		}

		if f.SetIntegerValues != nil {
			m.ForceSendFields = append(m.ForceSendFields, "SetIntegerValues")
		}

		if f.SetDateValues != nil {
			m.ForceSendFields = append(m.ForceSendFields, "SetDateValues")
		}

		if f.SetUserValues != nil {
			m.ForceSendFields = append(m.ForceSendFields, "SetUserValues")
		}

		out = append(out, m)
	}

	return out
}

type RemoveLabelInput struct {
	registry.MutationInput
	FileID  string `json:"file_id"`
	LabelID string `json:"label_id"`
}

func (in RemoveLabelInput) Validate() error {
	return required(in.FileID, strings.TrimPrefix(in.LabelID, "labels/"))
}

func labelScope(admin bool) string {
	if admin {
		return labels.DriveAdminLabelsReadonlyScope
	}

	return labels.DriveLabelsReadonlyScope
}

func (s *Service) labelClient(ctx context.Context, a core.Account, admin bool) (*labels.Service, error) {
	client, e := s.Accounts.Client(a, labelScope(admin))
	if e != nil {
		return nil, fmt.Errorf("%w", e)
	}

	opts := []option.ClientOption{option.WithHTTPClient(client)}
	if s.LabelsEndpoint != "" {
		opts = append(opts, option.WithEndpoint(s.LabelsEndpoint))
	}

	return wrapResult(labels.NewService(ctx, opts...))
}

func (s *Service) Labels(ctx context.Context, a core.Access, in LabelsInput) (registry.Page[*labels.GoogleAppsDriveLabelsV2Label], error) {
	out := registry.Page[*labels.GoogleAppsDriveLabelsV2Label]{Items: []*labels.GoogleAppsDriveLabelsV2Label{}}

	c, e := s.labelClient(ctx, a.Account, in.AdminAccess)
	if e != nil {
		return out, e
	}

	n := in.Max
	if n == 0 {
		n = 50
	}

	view := in.View
	if view == "" {
		view = "LABEL_VIEW_BASIC"
	}

	call := c.Labels.List().PageSize(n).PageToken(in.Page).UseAdminAccess(in.AdminAccess).PublishedOnly(in.PublishedOnly == nil || *in.PublishedOnly).View(view).Context(ctx)
	if in.Customer != "" {
		call = call.Customer(in.Customer)
	}

	if in.Language != "" {
		call = call.LanguageCode(in.Language)
	}

	if in.MinimumRole != "" {
		call = call.MinimumRole(in.MinimumRole)
	}

	if in.Fields != "" {
		call = call.Fields(gapi.Field(in.Fields), "nextPageToken")
	}

	p, e := call.Do()
	if e != nil {
		return out, fmt.Errorf("%w", e)
	}
	out.Items = p.Labels
	out.NextPageToken = p.NextPageToken
	out.Complete = p.NextPageToken == ""

	return out, nil
}

func (s *Service) Label(ctx context.Context, a core.Access, in LabelInput) (*labels.GoogleAppsDriveLabelsV2Label, error) {
	c, e := s.labelClient(ctx, a.Account, in.AdminAccess)
	if e != nil {
		return nil, e
	}

	name := in.Name
	if !strings.HasPrefix(name, "labels/") {
		name = "labels/" + name
	}

	view := in.View
	if view == "" {
		view = "LABEL_VIEW_FULL"
	}

	call := c.Labels.Get(name).View(view).UseAdminAccess(in.AdminAccess).Context(ctx)
	if in.Language != "" {
		call = call.LanguageCode(in.Language)
	}

	if in.Fields != "" {
		call = call.Fields(gapi.Field(in.Fields))
	}

	return wrapResult(call.Do())
}

func (s *Service) FileLabels(ctx context.Context, a core.Access, in FileLabelsInput) (registry.Page[*drive.Label], error) {
	c, e := s.client(ctx, a.Account, false)
	if e != nil {
		return registry.Page[*drive.Label]{}, e
	}

	return filePages(ctx, in.FilePageInput, func(token string, n int64) ([]*drive.Label, string, error) {
		call := c.Files.ListLabels(in.FileID).MaxResults(n).PageToken(token).Context(ctx)
		if in.Fields != "" {
			call = call.Fields(gapi.Field(in.Fields), "nextPageToken")
		}

		p, e := call.Do()
		if e != nil {
			return nil, "", fmt.Errorf("%w", e)
		}

		return p.Labels, p.NextPageToken, nil
	})
}

func (s *Service) ApplyLabel(ctx context.Context, a core.Access, in ApplyLabelInput) (*drive.ModifyLabelsResponse, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, e
	}

	return wrapResult(c.Files.ModifyLabels(in.FileID, &drive.ModifyLabelsRequest{LabelModifications: []*drive.LabelModification{{LabelId: strings.TrimPrefix(in.LabelID, "labels/"), FieldModifications: in.modifications()}}}).Context(ctx).Do())
}

func (s *Service) RemoveLabel(ctx context.Context, a core.Access, in RemoveLabelInput) (*drive.ModifyLabelsResponse, error) {
	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, e
	}

	return wrapResult(c.Files.ModifyLabels(in.FileID, &drive.ModifyLabelsRequest{LabelModifications: []*drive.LabelModification{{LabelId: strings.TrimPrefix(in.LabelID, "labels/"), RemoveLabel: true}}}).Context(ctx).Do())
}

func (s *Service) registerLabels(r *registry.Registry) error {
	d := func(id, description string) registry.Descriptor {
		desc := s.descriptor(id, "read", description)
		desc.Resolve = func(b json.RawMessage) (string, string, error) {
			var raw map[string]json.RawMessage
			if e := strictjson.Decode(b, &raw); e != nil {
				return "", "", fmt.Errorf("%w", e)
			}
			var admin bool
			_ = json.Unmarshal(raw["admin_access"], &admin)

			if admin {
				return "drive", "admin", nil
			}

			return "drive", "read", nil
		}
		desc.Preflight = func(ctx context.Context, a core.Access) error {
			_, e := s.Accounts.Client(a.Account, labelScope(strings.HasSuffix(a.Capability, ".admin")))
			return wrapErr(e)
		}

		return desc
	}

	calls := []func() error{
		func() error {
			return registry.Add(r, d("drive.labels.list", "List Drive label definitions; admin_access requires an admin grant and scope."), s.Labels)
		},
		func() error { return registry.Add(r, d("drive.labels.get", "Read a Drive label definition."), s.Label) },
		func() error {
			return registry.Add(r, s.descriptor("drive.labels.file.list", "read", "List labels applied to a file."), s.FileLabels)
		},
		func() error {
			return registry.Add(r, s.descriptor("drive.labels.file.apply", "write", "Apply a label with typed text, integer, selection, date, user, or unset field modifications."), s.ApplyLabel)
		},
		func() error {
			return registry.Add(r, s.descriptor("drive.labels.file.remove", "destructive", "Remove a label from a Drive file."), s.RemoveLabel)
		},
	}
	for _, call := range calls {
		if e := call(); e != nil {
			return e
		}
	}

	return nil
}
