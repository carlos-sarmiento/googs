package gmail

import (
	"context"
	"fmt"
	"strings"

	api "google.golang.org/api/gmail/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

type LabelInput struct {
	registry.AccountInput
	Label string `json:"label"`
}

func (in LabelInput) Validate() error { return required(in.Label) }

type LabelMutation struct {
	registry.MutationInput
	Label string `json:"label"`
}

func (in LabelMutation) Validate() error { return required(in.Label) }

type LabelCreateInput struct {
	registry.MutationInput
	Name string `json:"name"`
}

func (in LabelCreateInput) Validate() error { return required(in.Name) }

type LabelRenameInput struct {
	LabelMutation
	Name string `json:"name"`
}

func (in LabelRenameInput) Validate() error { return required(in.Label, in.Name) }

type LabelStyleInput struct {
	LabelMutation
	BackgroundColor       string `json:"background_color,omitempty"`
	TextColor             string `json:"text_color,omitempty"`
	LabelListVisibility   string `json:"label_list_visibility,omitempty"`
	MessageListVisibility string `json:"message_list_visibility,omitempty"`
}

func (in LabelStyleInput) Validate() error {
	if e := in.LabelMutation.Validate(); e != nil {
		return e
	}

	if in.BackgroundColor == "" && in.TextColor == "" && in.LabelListVisibility == "" && in.MessageListVisibility == "" {
		return invalid("at least one style field is required")
	}

	switch in.LabelListVisibility {
	case "", "labelShow", "labelShowIfUnread", "labelHide":
	default:
		return invalid("invalid label visibility")
	}

	switch in.MessageListVisibility {
	case "", "show", "hide":
	default:
		return invalid("invalid message visibility")
	}

	return nil
}

func labelID(ctx context.Context, c *api.Service, value string) (string, error) {
	p, e := c.Users.Labels.List("me").Context(ctx).Do()
	if e != nil {
		return "", fmt.Errorf("%w", e)
	}

	for _, l := range p.Labels {
		if l.Id == value {
			return l.Id, nil
		}
	}
	found := ""

	for _, l := range p.Labels {
		if strings.EqualFold(l.Name, value) {
			if found != "" {
				return "", core.E("conflict", 409, "label name is ambiguous; use its ID")
			}
			found = l.Id
		}
	}

	if found == "" {
		return "", core.E("not_found", 404, "Gmail label not found")
	}

	return found, nil
}

func (s *Service) ListLabels(ctx context.Context, a core.Access, in registry.AccountInput) (*api.ListLabelsResponse, error) {
	c, e := s.client(ctx, a.Account, api.GmailReadonlyScope)
	if e != nil {
		return nil, e
	}

	return wrapResult(c.Users.Labels.List("me").Context(ctx).Do())
}

func (s *Service) GetLabel(ctx context.Context, a core.Access, in LabelInput) (*api.Label, error) {
	c, e := s.client(ctx, a.Account, api.GmailReadonlyScope)
	if e != nil {
		return nil, e
	}

	id, e := labelID(ctx, c, in.Label)
	if e != nil {
		return nil, e
	}

	return wrapResult(c.Users.Labels.Get("me", id).Context(ctx).Do())
}

func (s *Service) CreateLabel(ctx context.Context, a core.Access, in LabelCreateInput) (*api.Label, error) {
	c, e := s.client(ctx, a.Account, api.GmailLabelsScope)
	if e != nil {
		return nil, e
	}

	return wrapResult(c.Users.Labels.Create("me", &api.Label{Name: in.Name}).Context(ctx).Do())
}

func (s *Service) DeleteLabel(ctx context.Context, a core.Access, in LabelMutation) (map[string]bool, error) {
	c, e := s.client(ctx, a.Account, api.GmailLabelsScope)
	if e != nil {
		return nil, e
	}

	id, e := labelID(ctx, c, in.Label)
	if e != nil {
		return nil, e
	}
	e = c.Users.Labels.Delete("me", id).Context(ctx).Do()

	return map[string]bool{"deleted": e == nil}, wrapErr(e)
}

func (s *Service) RenameLabel(ctx context.Context, a core.Access, in LabelRenameInput) (*api.Label, error) {
	c, e := s.client(ctx, a.Account, api.GmailLabelsScope)
	if e != nil {
		return nil, e
	}

	id, e := labelID(ctx, c, in.Label)
	if e != nil {
		return nil, e
	}

	return wrapResult(c.Users.Labels.Patch("me", id, &api.Label{Name: in.Name}).Context(ctx).Do())
}

func (s *Service) StyleLabel(ctx context.Context, a core.Access, in LabelStyleInput) (*api.Label, error) {
	c, e := s.client(ctx, a.Account, api.GmailLabelsScope)
	if e != nil {
		return nil, e
	}

	id, e := labelID(ctx, c, in.Label)
	if e != nil {
		return nil, e
	}

	patch := &api.Label{LabelListVisibility: in.LabelListVisibility, MessageListVisibility: in.MessageListVisibility}
	if in.BackgroundColor != "" || in.TextColor != "" {
		patch.Color = &api.LabelColor{BackgroundColor: in.BackgroundColor, TextColor: in.TextColor}
	}

	return wrapResult(c.Users.Labels.Patch("me", id, patch).Context(ctx).Do())
}

type ModifyInput struct {
	registry.MutationInput
	MessageIDs []string `json:"message_ids"`
	Add        []string `json:"add,omitempty"`
	Remove     []string `json:"remove,omitempty"`
}

func (in ModifyInput) Validate() error {
	if len(in.MessageIDs) == 0 || len(in.MessageIDs) > 1000 {
		return invalid("provide 1 through 1000 message IDs")
	}

	for _, id := range in.MessageIDs {
		if e := required(id); e != nil {
			return e
		}
	}

	if len(in.Add)+len(in.Remove) == 0 {
		return invalid("at least one add/remove label is required")
	}

	return nil
}

type BatchDeleteInput struct {
	registry.MutationInput
	MessageIDs []string `json:"message_ids"`
}

func (in BatchDeleteInput) Validate() error {
	if len(in.MessageIDs) == 0 || len(in.MessageIDs) > 1000 {
		return invalid("provide 1 through 1000 message IDs")
	}

	for _, id := range in.MessageIDs {
		if e := required(id); e != nil {
			return e
		}
	}

	return nil
}

type ThreadModifyInput struct {
	registry.MutationInput
	ThreadID string   `json:"thread_id"`
	Add      []string `json:"add,omitempty"`
	Remove   []string `json:"remove,omitempty"`
}

func (in ThreadModifyInput) Validate() error {
	if e := required(in.ThreadID); e != nil {
		return e
	}

	if len(in.Add)+len(in.Remove) == 0 {
		return invalid("at least one add/remove label is required")
	}

	return nil
}

func resolveLabels(ctx context.Context, c *api.Service, values []string) ([]string, error) {
	out := []string{}
	seen := map[string]bool{}

	for _, v := range values {
		id, e := labelID(ctx, c, v)
		if e != nil {
			return nil, e
		}

		if !seen[id] {
			out = append(out, id)
			seen[id] = true
		}
	}

	return out, nil
}

func (s *Service) Modify(ctx context.Context, a core.Access, in ModifyInput) (map[string]bool, error) {
	c, e := s.client(ctx, a.Account, api.GmailModifyScope)
	if e != nil {
		return nil, e
	}

	add, e := resolveLabels(ctx, c, in.Add)
	if e != nil {
		return nil, e
	}

	remove, e := resolveLabels(ctx, c, in.Remove)
	if e != nil {
		return nil, e
	}
	e = c.Users.Messages.BatchModify("me", &api.BatchModifyMessagesRequest{Ids: in.MessageIDs, AddLabelIds: add, RemoveLabelIds: remove}).Context(ctx).Do()

	return map[string]bool{"modified": e == nil}, wrapErr(e)
}

func (s *Service) ModifyThread(ctx context.Context, a core.Access, in ThreadModifyInput) (Thread, error) {
	c, e := s.client(ctx, a.Account, api.GmailModifyScope)
	if e != nil {
		return Thread{}, e
	}

	add, e := resolveLabels(ctx, c, in.Add)
	if e != nil {
		return Thread{}, e
	}

	remove, e := resolveLabels(ctx, c, in.Remove)
	if e != nil {
		return Thread{}, e
	}

	v, e := c.Users.Threads.Modify("me", in.ThreadID, &api.ModifyThreadRequest{AddLabelIds: add, RemoveLabelIds: remove}).Context(ctx).Do()
	if e != nil {
		return Thread{}, fmt.Errorf("%w", e)
	}

	out := Thread{ID: v.Id, Messages: []Message{}, Untrusted: true}
	for _, m := range v.Messages {
		out.Messages = append(out.Messages, view(m, false, true, nil))
	}

	return out, nil
}

func (s *Service) BatchDelete(ctx context.Context, a core.Access, in BatchDeleteInput) (map[string]bool, error) {
	c, e := s.client(ctx, a.Account, api.MailGoogleComScope)
	if e != nil {
		return nil, e
	}
	e = c.Users.Messages.BatchDelete("me", &api.BatchDeleteMessagesRequest{Ids: in.MessageIDs}).Context(ctx).Do()

	return map[string]bool{"deleted": e == nil}, wrapErr(e)
}

type BulkInput struct {
	Thread bool   `json:"thread,omitempty"`
	Page   string `json:"page,omitempty"`
	registry.MutationInput
	MessageIDs []string `json:"message_ids,omitempty"`
	Query      string   `json:"query,omitempty"`
	Max        int64    `json:"max,omitempty"`
}

func (in BulkInput) Validate() error {
	if len(in.MessageIDs) == 0 && strings.TrimSpace(in.Query) == "" {
		return invalid("message_ids or query is required")
	}

	if len(in.MessageIDs) > 0 && in.Query != "" {
		return invalid("provide message_ids or query, not both")
	}

	if len(in.MessageIDs) > 1000 {
		return invalid("at most 1000 message IDs")
	}

	for _, id := range in.MessageIDs {
		if e := required(id); e != nil {
			return e
		}
	}
	_, e := pageSize(in.Max)

	return e
}

func (s *Service) bulk(ctx context.Context, a core.Access, in BulkInput, add, remove []string) (map[string]any, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	c, e := s.client(ctx, a.Account, api.GmailModifyScope)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}
	ids := in.MessageIDs
	next := ""

	if len(ids) == 0 {
		limit, _ := pageSize(in.Max)
		if in.Thread {
			page, listErr := c.Users.Threads.List("me").Q(in.Query).MaxResults(limit).PageToken(in.Page).Context(ctx).Do()
			if listErr != nil {
				return nil, core.BeforeEffect(listErr)
			}

			for _, thread := range page.Threads {
				ids = append(ids, thread.Id)
			}
			next = page.NextPageToken
		} else {
			page, listErr := c.Users.Messages.List("me").Q(in.Query).MaxResults(limit).PageToken(in.Page).Context(ctx).Do()
			if listErr != nil {
				return nil, core.BeforeEffect(listErr)
			}

			for _, message := range page.Messages {
				ids = append(ids, message.Id)
			}
			next = page.NextPageToken
		}
	}

	if len(ids) > 0 {
		if in.Thread {
			for completed, id := range ids {
				if _, e = c.Users.Threads.Modify("me", id, &api.ModifyThreadRequest{AddLabelIds: add, RemoveLabelIds: remove}).Context(ctx).Do(); e != nil {
					return map[string]any{"modified": completed, "complete": false}, core.E("partial_effect", 502, "thread mutation failed or is uncertain; do not replay the full request")
				}
			}
		} else {
			if e = c.Users.Messages.BatchModify("me", &api.BatchModifyMessagesRequest{Ids: ids, AddLabelIds: add, RemoveLabelIds: remove}).Context(ctx).Do(); e != nil {
				return nil, fmt.Errorf("%w", e)
			}
		}
	}

	return map[string]any{"modified": len(ids), "complete": next == "", "next_page_token": next}, nil
}

type ThreadsModifyInput struct {
	registry.MutationInput
	ThreadID  string   `json:"thread_id,omitempty"`
	ThreadIDs []string `json:"thread_ids,omitempty"`
	Add       []string `json:"add,omitempty"`
	Remove    []string `json:"remove,omitempty"`
}

func (in ThreadsModifyInput) Validate() error {
	if in.ThreadID != "" && len(in.ThreadIDs) > 0 {
		return invalid("provide thread_id or thread_ids")
	}

	ids := in.ThreadIDs
	if in.ThreadID != "" {
		ids = []string{in.ThreadID}
	}

	if len(ids) == 0 || len(ids) > 1000 {
		return invalid("provide 1 through 1000 thread IDs")
	}

	for _, id := range ids {
		if e := required(id); e != nil {
			return e
		}
	}

	if len(in.Add)+len(in.Remove) == 0 {
		return invalid("at least one add/remove label is required")
	}

	return nil
}

type ThreadsModifyResult struct {
	Threads  []Thread `json:"threads"`
	Complete bool     `json:"complete"`
}

func (s *Service) ModifyThreads(ctx context.Context, a core.Access, in ThreadsModifyInput) (ThreadsModifyResult, error) {
	out := ThreadsModifyResult{Threads: []Thread{}}
	if e := in.Validate(); e != nil {
		return out, core.BeforeEffect(e)
	}

	c, e := s.client(ctx, a.Account, api.GmailModifyScope)
	if e != nil {
		return out, core.BeforeEffect(e)
	}

	add, e := resolveLabels(ctx, c, in.Add)
	if e != nil {
		return out, core.BeforeEffect(e)
	}

	remove, e := resolveLabels(ctx, c, in.Remove)
	if e != nil {
		return out, core.BeforeEffect(e)
	}

	ids := in.ThreadIDs
	if in.ThreadID != "" {
		ids = []string{in.ThreadID}
	}

	for _, id := range ids {
		value, e := c.Users.Threads.Modify("me", id, &api.ModifyThreadRequest{AddLabelIds: add, RemoveLabelIds: remove}).Context(ctx).Do()
		if e != nil {
			return out, core.E("partial_effect", 502, fmt.Sprintf("thread label update failed or is uncertain after %d confirmed updates; do not repeat the full request", len(out.Threads)))
		}

		thread := Thread{ID: value.Id, Messages: []Message{}, Untrusted: true}
		for _, message := range value.Messages {
			thread.Messages = append(thread.Messages, view(message, false, true, nil))
		}

		out.Threads = append(out.Threads, thread)
	}
	out.Complete = true

	return out, nil
}
