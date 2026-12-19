package gmail

import (
	"context"
	"fmt"

	api "google.golang.org/api/gmail/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

type FilterInput struct {
	registry.AccountInput
	FilterID string `json:"filter_id"`
}

func (in FilterInput) Validate() error { return required(in.FilterID) }

type FilterDeleteInput struct {
	registry.MutationInput
	FilterID string `json:"filter_id"`
}

func (in FilterDeleteInput) Validate() error { return required(in.FilterID) }

type FilterCreateInput struct {
	registry.MutationInput
	From          string   `json:"from,omitempty"`
	To            string   `json:"to,omitempty"`
	Subject       string   `json:"subject,omitempty"`
	Query         string   `json:"query,omitempty"`
	HasAttachment bool     `json:"has_attachment,omitempty"`
	AddLabel      []string `json:"add_label,omitempty"`
	RemoveLabel   []string `json:"remove_label,omitempty"`
	Archive       bool     `json:"archive,omitempty"`
	MarkRead      bool     `json:"mark_read,omitempty"`
	Star          bool     `json:"star,omitempty"`
	Important     bool     `json:"important,omitempty"`
	NeverSpam     bool     `json:"never_spam,omitempty"`
	Trash         bool     `json:"trash,omitempty"`
	Forward       string   `json:"forward,omitempty"`
}

func (in FilterCreateInput) Validate() error {
	if in.From == "" && in.To == "" && in.Subject == "" && in.Query == "" && !in.HasAttachment {
		return invalid("filter criteria are required")
	}

	if in.Forward != "" {
		return (EmailInput{Email: in.Forward}).Validate()
	}

	return nil
}

func (s *Service) ListFilters(ctx context.Context, a core.Access, in registry.AccountInput) (*api.ListFiltersResponse, error) {
	c, e := s.client(ctx, a.Account, api.GmailSettingsBasicScope)
	if e != nil {
		return nil, e
	}

	return wrapResult(c.Users.Settings.Filters.List("me").Context(ctx).Do())
}

func (s *Service) GetFilter(ctx context.Context, a core.Access, in FilterInput) (*api.Filter, error) {
	c, e := s.client(ctx, a.Account, api.GmailSettingsBasicScope)
	if e != nil {
		return nil, e
	}

	return wrapResult(c.Users.Settings.Filters.Get("me", in.FilterID).Context(ctx).Do())
}

func (s *Service) DeleteFilter(ctx context.Context, a core.Access, in FilterDeleteInput) (map[string]bool, error) {
	c, e := s.client(ctx, a.Account, api.GmailSettingsBasicScope)
	if e != nil {
		return nil, e
	}
	e = c.Users.Settings.Filters.Delete("me", in.FilterID).Context(ctx).Do()

	return map[string]bool{"deleted": e == nil}, wrapErr(e)
}

func (s *Service) CreateFilter(ctx context.Context, a core.Access, in FilterCreateInput) (*api.Filter, error) {
	c, e := s.client(ctx, a.Account, api.GmailSettingsBasicScope)
	if e != nil {
		return nil, e
	}
	add, remove := []string{}, []string{}

	if len(in.AddLabel)+len(in.RemoveLabel) > 0 {
		labels, e := s.client(ctx, a.Account, api.GmailLabelsScope)
		if e != nil {
			return nil, core.BeforeEffect(e)
		}

		add, e = resolveLabels(ctx, labels, in.AddLabel)
		if e != nil {
			return nil, core.BeforeEffect(e)
		}

		remove, e = resolveLabels(ctx, labels, in.RemoveLabel)
		if e != nil {
			return nil, core.BeforeEffect(e)
		}
	}

	if in.Archive {
		remove = append(remove, "INBOX")
	}

	if in.MarkRead {
		remove = append(remove, "UNREAD")
	}

	if in.Star {
		add = append(add, "STARRED")
	}

	if in.Important {
		add = append(add, "IMPORTANT")
	}

	if in.NeverSpam {
		remove = append(remove, "SPAM")
	}

	if in.Trash {
		add = append(add, "TRASH")
	}

	return wrapResult(c.Users.Settings.Filters.Create("me", &api.Filter{Criteria: &api.FilterCriteria{From: in.From, To: in.To, Subject: in.Subject, Query: in.Query, HasAttachment: in.HasAttachment}, Action: &api.FilterAction{AddLabelIds: add, RemoveLabelIds: remove, Forward: in.Forward}}).Context(ctx).Do())
}

type EmailInput struct {
	registry.AccountInput
	Email string `json:"email"`
}

func (in EmailInput) Validate() error {
	if e := required(in.Email); e != nil {
		return e
	}

	address, e := parseMailbox(in.Email)
	if e != nil || address != in.Email {
		return invalid("provide a bare email address without a display name")
	}

	a, e := parseAddresses(in.Email)
	if e != nil || len(a) != 1 {
		return invalid("one email address is required")
	}

	return nil
}

type EmailMutation struct {
	registry.MutationInput
	Email string `json:"email"`
}

func (in EmailMutation) Validate() error { return (EmailInput{Email: in.Email}).Validate() }

type SendAsInput struct {
	EmailMutation
	DisplayName  *string `json:"display_name,omitempty"`
	ReplyTo      *string `json:"reply_to,omitempty"`
	Signature    *string `json:"signature,omitempty"`
	TreatAsAlias *bool   `json:"treat_as_alias,omitempty"`
	MakeDefault  *bool   `json:"make_default,omitempty"`
}

func (in SendAsInput) Validate() error {
	if e := in.EmailMutation.Validate(); e != nil {
		return e
	}

	if in.ReplyTo != nil && *in.ReplyTo != "" {
		_, e := parseAddresses(*in.ReplyTo)
		return e
	}

	return nil
}

func (in SendAsInput) provider() *api.SendAs {
	out := &api.SendAs{SendAsEmail: in.Email}
	if in.DisplayName != nil {
		out.DisplayName = *in.DisplayName
		out.ForceSendFields = append(out.ForceSendFields, "DisplayName")
	}

	if in.ReplyTo != nil {
		out.ReplyToAddress = *in.ReplyTo
		out.ForceSendFields = append(out.ForceSendFields, "ReplyToAddress")
	}

	if in.Signature != nil {
		out.Signature = *in.Signature
		out.ForceSendFields = append(out.ForceSendFields, "Signature")
	}

	if in.TreatAsAlias != nil {
		out.TreatAsAlias = *in.TreatAsAlias
		out.ForceSendFields = append(out.ForceSendFields, "TreatAsAlias")
	}

	if in.MakeDefault != nil {
		out.IsDefault = *in.MakeDefault
		out.ForceSendFields = append(out.ForceSendFields, "IsDefault")
	}

	return out
}

func (s *Service) ListSendAs(ctx context.Context, a core.Access, in registry.AccountInput) (*api.ListSendAsResponse, error) {
	c, e := s.client(ctx, a.Account, api.GmailSettingsBasicScope)
	if e != nil {
		return nil, e
	}

	return wrapResult(c.Users.Settings.SendAs.List("me").Context(ctx).Do())
}

func (s *Service) GetSendAs(ctx context.Context, a core.Access, in EmailInput) (*api.SendAs, error) {
	c, e := s.client(ctx, a.Account, api.GmailSettingsBasicScope)
	if e != nil {
		return nil, e
	}

	return wrapResult(c.Users.Settings.SendAs.Get("me", in.Email).Context(ctx).Do())
}

func (s *Service) CreateSendAs(ctx context.Context, a core.Access, in SendAsInput) (*api.SendAs, error) {
	c, e := s.client(ctx, a.Account, api.GmailSettingsSharingScope)
	if e != nil {
		return nil, e
	}

	return wrapResult(c.Users.Settings.SendAs.Create("me", in.provider()).Context(ctx).Do())
}

func (s *Service) UpdateSendAs(ctx context.Context, a core.Access, in SendAsInput) (*api.SendAs, error) {
	if in.DisplayName == nil && in.ReplyTo == nil && in.Signature == nil && in.TreatAsAlias == nil && in.MakeDefault == nil {
		return nil, core.BeforeEffect(invalid("provide at least one send-as field to update"))
	}

	c, e := s.client(ctx, a.Account, api.GmailSettingsBasicScope)
	if e != nil {
		return nil, e
	}

	return wrapResult(c.Users.Settings.SendAs.Patch("me", in.Email, in.provider()).Context(ctx).Do())
}

func (s *Service) DeleteSendAs(ctx context.Context, a core.Access, in EmailMutation) (map[string]bool, error) {
	c, e := s.client(ctx, a.Account, api.GmailSettingsSharingScope)
	if e != nil {
		return nil, e
	}
	e = c.Users.Settings.SendAs.Delete("me", in.Email).Context(ctx).Do()

	return map[string]bool{"deleted": e == nil}, wrapErr(e)
}

func (s *Service) VerifySendAs(ctx context.Context, a core.Access, in EmailMutation) (map[string]bool, error) {
	c, e := s.client(ctx, a.Account, api.GmailSettingsSharingScope)
	if e != nil {
		return nil, e
	}
	e = c.Users.Settings.SendAs.Verify("me", in.Email).Context(ctx).Do()

	return map[string]bool{"verification_requested": e == nil}, wrapErr(e)
}

func (s *Service) ListForwarding(ctx context.Context, a core.Access, in registry.AccountInput) (*api.ListForwardingAddressesResponse, error) {
	c, e := s.client(ctx, a.Account, api.GmailSettingsSharingScope)
	if e != nil {
		return nil, e
	}

	return wrapResult(c.Users.Settings.ForwardingAddresses.List("me").Context(ctx).Do())
}

func (s *Service) GetForwarding(ctx context.Context, a core.Access, in EmailInput) (*api.ForwardingAddress, error) {
	c, e := s.client(ctx, a.Account, api.GmailSettingsSharingScope)
	if e != nil {
		return nil, e
	}

	return wrapResult(c.Users.Settings.ForwardingAddresses.Get("me", in.Email).Context(ctx).Do())
}

func (s *Service) CreateForwarding(ctx context.Context, a core.Access, in EmailMutation) (*api.ForwardingAddress, error) {
	c, e := s.client(ctx, a.Account, api.GmailSettingsSharingScope)
	if e != nil {
		return nil, e
	}

	return wrapResult(c.Users.Settings.ForwardingAddresses.Create("me", &api.ForwardingAddress{ForwardingEmail: in.Email}).Context(ctx).Do())
}

func (s *Service) DeleteForwarding(ctx context.Context, a core.Access, in EmailMutation) (map[string]bool, error) {
	c, e := s.client(ctx, a.Account, api.GmailSettingsSharingScope)
	if e != nil {
		return nil, e
	}
	e = c.Users.Settings.ForwardingAddresses.Delete("me", in.Email).Context(ctx).Do()

	return map[string]bool{"deleted": e == nil}, wrapErr(e)
}

func (s *Service) ListDelegates(ctx context.Context, a core.Access, in registry.AccountInput) (*api.ListDelegatesResponse, error) {
	c, e := s.client(ctx, a.Account, api.GmailSettingsSharingScope)
	if e != nil {
		return nil, e
	}

	return wrapResult(c.Users.Settings.Delegates.List("me").Context(ctx).Do())
}

func (s *Service) GetDelegate(ctx context.Context, a core.Access, in EmailInput) (*api.Delegate, error) {
	c, e := s.client(ctx, a.Account, api.GmailSettingsSharingScope)
	if e != nil {
		return nil, e
	}

	return wrapResult(c.Users.Settings.Delegates.Get("me", in.Email).Context(ctx).Do())
}

func (s *Service) CreateDelegate(ctx context.Context, a core.Access, in EmailMutation) (*api.Delegate, error) {
	c, e := s.client(ctx, a.Account, api.GmailSettingsSharingScope)
	if e != nil {
		return nil, e
	}

	return wrapResult(c.Users.Settings.Delegates.Create("me", &api.Delegate{DelegateEmail: in.Email}).Context(ctx).Do())
}

func (s *Service) DeleteDelegate(ctx context.Context, a core.Access, in EmailMutation) (map[string]bool, error) {
	c, e := s.client(ctx, a.Account, api.GmailSettingsSharingScope)
	if e != nil {
		return nil, e
	}
	e = c.Users.Settings.Delegates.Delete("me", in.Email).Context(ctx).Do()

	return map[string]bool{"deleted": e == nil}, wrapErr(e)
}

type VacationInput struct {
	registry.MutationInput
	Enable       bool    `json:"enable,omitempty"`
	Disable      bool    `json:"disable,omitempty"`
	Subject      *string `json:"subject,omitempty"`
	Body         *string `json:"body,omitempty"`
	ContactsOnly *bool   `json:"contacts_only,omitempty"`
	DomainOnly   *bool   `json:"domain_only,omitempty"`
	Start        *int64  `json:"start,omitempty"`
	End          *int64  `json:"end,omitempty"`
}

func (in VacationInput) Validate() error {
	if !in.Enable && !in.Disable && in.Subject == nil && in.Body == nil && in.ContactsOnly == nil && in.DomainOnly == nil && in.Start == nil && in.End == nil {
		return invalid("provide at least one vacation field to update")
	}

	if in.Enable && in.Disable {
		return invalid("enable and disable are mutually exclusive")
	}

	if in.Start != nil && *in.Start < 0 || in.End != nil && *in.End < 0 {
		return invalid("vacation timestamps must be nonnegative milliseconds")
	}

	if in.Start != nil && in.End != nil && *in.End != 0 && *in.End < *in.Start {
		return invalid("vacation end precedes start")
	}

	return nil
}

func (s *Service) GetVacation(ctx context.Context, a core.Access, in registry.AccountInput) (*api.VacationSettings, error) {
	c, e := s.client(ctx, a.Account, api.GmailSettingsBasicScope)
	if e != nil {
		return nil, e
	}

	return wrapResult(c.Users.Settings.GetVacation("me").Context(ctx).Do())
}

func (s *Service) UpdateVacation(ctx context.Context, a core.Access, in VacationInput) (*api.VacationSettings, error) {
	c, e := s.client(ctx, a.Account, api.GmailSettingsBasicScope)
	if e != nil {
		return nil, e
	}

	v, e := c.Users.Settings.GetVacation("me").Context(ctx).Do()
	if e != nil {
		return nil, fmt.Errorf("%w", e)
	}

	if in.Enable || in.Disable {
		v.EnableAutoReply = in.Enable
	}

	if in.Subject != nil {
		v.ResponseSubject = *in.Subject
	}

	if in.Body != nil {
		v.ResponseBodyHtml = *in.Body
		v.ResponseBodyPlainText = ""
	}

	if in.ContactsOnly != nil {
		v.RestrictToContacts = *in.ContactsOnly
	}

	if in.DomainOnly != nil {
		v.RestrictToDomain = *in.DomainOnly
	}

	if in.Start != nil {
		v.StartTime = *in.Start
	}

	if in.End != nil {
		v.EndTime = *in.End
	}

	if v.EndTime != 0 && v.EndTime < v.StartTime {
		return nil, core.BeforeEffect(invalid("vacation end precedes start"))
	}
	v.ForceSendFields = []string{"EnableAutoReply", "ResponseSubject", "ResponseBodyPlainText", "ResponseBodyHtml", "RestrictToContacts", "RestrictToDomain", "StartTime", "EndTime"}

	return wrapResult(c.Users.Settings.UpdateVacation("me", v).Context(ctx).Do())
}

type AutoForwardInput struct {
	registry.MutationInput
	Enable      bool   `json:"enable,omitempty"`
	Disable     bool   `json:"disable,omitempty"`
	Email       string `json:"email,omitempty"`
	Disposition string `json:"disposition,omitempty"`
}

func (in AutoForwardInput) Validate() error {
	if in.Enable == in.Disable {
		return invalid("exactly one of enable or disable is required")
	}

	if in.Enable {
		if e := (EmailInput{Email: in.Email}).Validate(); e != nil {
			return e
		}
	}

	switch in.Disposition {
	case "", "leaveInInbox", "archive", "trash", "markRead":
		return nil
	}

	return invalid("invalid forwarding disposition")
}

func (s *Service) GetAutoForward(ctx context.Context, a core.Access, in registry.AccountInput) (*api.AutoForwarding, error) {
	c, e := s.client(ctx, a.Account, api.GmailSettingsBasicScope)
	if e != nil {
		return nil, e
	}

	return wrapResult(c.Users.Settings.GetAutoForwarding("me").Context(ctx).Do())
}

func (s *Service) UpdateAutoForward(ctx context.Context, a core.Access, in AutoForwardInput) (*api.AutoForwarding, error) {
	c, e := s.client(ctx, a.Account, api.GmailSettingsSharingScope)
	if e != nil {
		return nil, e
	}

	disposition := in.Disposition
	if disposition == "" {
		disposition = "leaveInInbox"
	}

	return wrapResult(c.Users.Settings.UpdateAutoForwarding("me", &api.AutoForwarding{Enabled: in.Enable, EmailAddress: in.Email, Disposition: disposition, ForceSendFields: []string{"Enabled"}}).Context(ctx).Do())
}
