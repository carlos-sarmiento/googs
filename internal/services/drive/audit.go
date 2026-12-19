package drive

import (
	"context"
	"strings"

	"google.golang.org/api/drive/v3"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

type AuditInput struct {
	ReportInput
	FileID          string   `json:"file_id,omitempty"`
	InternalDomains []string `json:"internal_domains,omitempty"`
	PublicOnly      bool     `json:"public_only,omitempty"`
	ExternalOnly    bool     `json:"external_only,omitempty"`
}

func (in AuditInput) Validate() error {
	if in.PublicOnly && in.ExternalOnly {
		return invalid("public_only and external_only are mutually exclusive")
	}

	if in.FileID != "" && in.Parent != "" {
		return invalid("file_id and parent are mutually exclusive")
	}

	return in.ReportInput.Validate()
}

type AuditUserInput struct {
	ReportInput
	FileID string `json:"file_id,omitempty"`
	User   string `json:"user"`
}

func (in AuditUserInput) Validate() error {
	if e := required(in.User); e != nil {
		return e
	}

	return (AuditInput{ReportInput: in.ReportInput, FileID: in.FileID}).Validate()
}

type PermissionFinding struct {
	FileID     string            `json:"file_id"`
	Path       string            `json:"path"`
	Permission *drive.Permission `json:"permission"`
	Inherited  bool              `json:"inherited"`
	Reasons    []string          `json:"reasons"`
}
type AuditResult struct {
	Findings []PermissionFinding `json:"findings"`
	Scanned  int                 `json:"scanned_files"`
	Complete bool                `json:"complete"`
}

func (s *Service) scanFiles(ctx context.Context, a core.Access, in ReportInput, fileID string) ([]ReportEntry, bool, error) {
	if fileID != "" {
		f, e := s.Get(ctx, a, GetInput{FileID: fileID})
		if e != nil {
			return nil, false, e
		}

		return []ReportEntry{{ID: f.Id, Name: f.Name, Path: f.Name, MIMEType: f.MimeType}}, true, nil
	}

	if in.Max == nil {
		limit := 500
		in.Max = &limit
	}
	r, e := s.report(ctx, a, in, 2)

	return r.Items, r.Complete, e
}

func (s *Service) permissionsAll(ctx context.Context, a core.Access, id string) ([]*drive.Permission, error) {
	out := []*drive.Permission{}
	token := ""

	seen := map[string]bool{}
	for {
		if seen[token] {
			return nil, core.E("provider_error", 502, "Google repeated a permission cursor")
		}
		seen[token] = true

		p, e := s.Permissions(ctx, a, PermissionsInput{FileID: id, Max: 100, PageToken: token})
		if e != nil {
			return nil, e
		}

		out = append(out, p.Items...)
		if p.Complete {
			return out, nil
		}
		token = p.NextPageToken
	}
}

func inherited(p *drive.Permission) bool {
	for _, d := range p.PermissionDetails {
		if d != nil && d.Inherited {
			return true
		}
	}

	return false
}

func domainOf(email string) string {
	parts := strings.Split(strings.ToLower(email), "@")
	return parts[len(parts)-1]
}

func internal(domain string, domains []string) bool {
	domain = strings.ToLower(strings.TrimSpace(domain))
	for _, d := range domains {
		d = strings.ToLower(strings.TrimSpace(d))
		if domain == d || strings.HasSuffix(domain, "."+d) {
			return true
		}
	}

	return false
}

func (s *Service) audit(ctx context.Context, a core.Access, in AuditInput, user string) (AuditResult, error) {
	out := AuditResult{Findings: []PermissionFinding{}}

	files, complete, e := s.scanFiles(ctx, a, in.ReportInput, in.FileID)
	if e != nil {
		return out, e
	}
	out.Complete = complete
	out.Scanned = len(files)

	domains := in.InternalDomains
	if len(domains) == 0 && strings.Contains(a.Account.Selector, "@") {
		domains = []string{domainOf(a.Account.Selector)}
	}

	for _, f := range files {
		permissions, e := s.permissionsAll(ctx, a, f.ID)
		if e != nil {
			return out, e
		}

		for _, p := range permissions {
			if p == nil {
				continue
			}
			reasons := []string{}

			if user != "" {
				if !strings.EqualFold(p.EmailAddress, user) {
					continue
				}

				reasons = append(reasons, "user")
			} else {
				public := p.Type == "anyone"

				external := (p.Type == "domain" && !internal(p.Domain, domains)) || ((p.Type == "user" || p.Type == "group") && p.EmailAddress != "" && !internal(domainOf(p.EmailAddress), domains))
				if in.PublicOnly && !public || in.ExternalOnly && !external || !public && !external {
					continue
				}

				if public {
					reasons = append(reasons, "public")
				}

				if external {
					reasons = append(reasons, "external")
				}
			}

			out.Findings = append(out.Findings, PermissionFinding{FileID: f.ID, Path: f.Path, Permission: p, Inherited: inherited(p), Reasons: reasons})
		}
	}

	return out, nil
}

func (s *Service) AuditSharing(ctx context.Context, a core.Access, in AuditInput) (AuditResult, error) {
	return s.audit(ctx, a, in, "")
}

func (s *Service) AuditUser(ctx context.Context, a core.Access, in AuditUserInput) (AuditResult, error) {
	return s.audit(ctx, a, AuditInput{ReportInput: in.ReportInput, FileID: in.FileID}, in.User)
}

type BulkInput struct {
	registry.MutationInput
	Parent    string `json:"parent,omitempty"`
	FileID    string `json:"file_id,omitempty"`
	Depth     *int   `json:"depth,omitempty"`
	Max       *int   `json:"max,omitempty"`
	AllDrives *bool  `json:"all_drives,omitempty"`
	From      string `json:"from,omitempty"`
	To        string `json:"to,omitempty"`
	Type      string `json:"type,omitempty"`
	Target    string `json:"target,omitempty"`
}

func (in BulkInput) Validate() error {
	return (AuditInput{ReportInput: ReportInput{Parent: in.Parent, Depth: in.Depth, Max: in.Max, AllDrives: in.AllDrives}, FileID: in.FileID}).Validate()
}

type RoleInput struct{ BulkInput }

func (in RoleInput) Validate() error {
	if e := in.BulkInput.Validate(); e != nil {
		return e
	}

	valid := func(v string) bool { return v == "reader" || v == "commenter" || v == "writer" }
	if !valid(in.From) || !valid(in.To) || in.From == in.To {
		return invalid("from and to must be different reader, commenter, or writer roles")
	}

	switch in.Type {
	case "", "user", "group", "domain", "anyone":
	default:
		return invalid("invalid permission type")
	}

	return nil
}

type BulkOutcome struct {
	FileID       string `json:"file_id"`
	PermissionID string `json:"permission_id"`
	State        string `json:"state"`
	NewRole      string `json:"new_role,omitempty"`
}
type BulkResult struct {
	Items    []BulkOutcome `json:"items"`
	Complete bool          `json:"complete"`
}

func (s *Service) bulk(ctx context.Context, a core.Access, in BulkInput, remove bool) (BulkResult, error) {
	out := BulkResult{Items: []BulkOutcome{}, Complete: true}

	files, complete, e := s.scanFiles(ctx, a, ReportInput{Parent: in.Parent, Depth: in.Depth, Max: in.Max, AllDrives: in.AllDrives}, in.FileID)
	if e != nil {
		return out, core.BeforeEffect(e)
	}

	if !complete {
		return out, core.BeforeEffect(core.E("result_too_large", 413, "bulk scan was truncated; narrow parent or increase max before applying"))
	}

	seenFiles := map[string]bool{}
	for _, f := range files {
		if seenFiles[f.ID] {
			continue
		}
		seenFiles[f.ID] = true

		permissions, permissionsAllErr := s.permissionsAll(ctx, a, f.ID)
		if permissionsAllErr != nil {
			return out, core.BeforeEffect(permissionsAllErr)
		}

		for _, p := range permissions {
			if p == nil {
				continue
			}

			match := p.Type == "anyone"
			if !remove {
				match = p.Role == in.From && (in.Type == "" || p.Type == in.Type) && (in.Target == "" || strings.EqualFold(in.Target, p.EmailAddress) || strings.EqualFold(in.Target, p.Domain))
			}

			if !match {
				continue
			}

			state := "pending"
			if inherited(p) {
				state = "skipped_inherited"
			}
			out.Items = append(out.Items, BulkOutcome{FileID: f.ID, PermissionID: p.Id, State: state, NewRole: in.To})
		}
	}

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return out, core.BeforeEffect(e)
	}

	for i := range out.Items {
		v := &out.Items[i]
		if v.State != "pending" {
			continue
		}

		if remove {
			e = c.Permissions.Delete(v.FileID, v.PermissionID).SupportsAllDrives(true).Context(ctx).Do()
		} else {
			_, e = c.Permissions.Update(v.FileID, v.PermissionID, &drive.Permission{Role: in.To}).SupportsAllDrives(true).Fields("id,role").Context(ctx).Do()
		}

		if e != nil {
			v.State = "outcome_unknown"
			out.Complete = false

			return out, nil //nolint:nilerr // the uncertain outcome is reported in the result, not as an error
		}
		v.State = "completed"
	}

	return out, nil
}

func (s *Service) RemovePublic(ctx context.Context, a core.Access, in BulkInput) (BulkResult, error) {
	if e := in.Validate(); e != nil {
		return BulkResult{}, core.BeforeEffect(e)
	}

	return s.bulk(ctx, a, in, true)
}

func (s *Service) UpdateRole(ctx context.Context, a core.Access, in RoleInput) (BulkResult, error) {
	if e := in.Validate(); e != nil {
		return BulkResult{}, core.BeforeEffect(e)
	}

	return s.bulk(ctx, a, in.BulkInput, false)
}

func (s *Service) registerAudit(r *registry.Registry) error {
	calls := []func() error{
		func() error {
			return registry.Add(r, s.descriptor("drive.audit.sharing", "read", "Audit public/external permissions with explicit scan completeness."), s.AuditSharing)
		},
		func() error {
			return registry.Add(r, s.descriptor("drive.audit.user", "read", "Find permissions for an exact user email."), s.AuditUser)
		},
		func() error {
			return registry.Add(r, s.descriptor("drive.bulk.remove-public", "destructive", "Remove direct public permissions; skip inherited grants and reject truncated scans."), s.RemovePublic)
		},
		func() error {
			return registry.Add(r, s.descriptor("drive.bulk.update-role", "destructive", "Update matching direct roles with per-item completion/unknown outcomes."), s.UpdateRole)
		},
	}
	for _, call := range calls {
		if e := call(); e != nil {
			return e
		}
	}

	return nil
}
