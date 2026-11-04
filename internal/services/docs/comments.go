package docs

import (
	"context"
	"strings"
	"time"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"google.golang.org/api/drive/v3"
)

type CommentListInput struct {
	registry.AccountInput
	DocumentID      string `json:"document_id"`
	Page            string `json:"page,omitempty"`
	Max             int64  `json:"max,omitempty"`
	All             bool   `json:"all,omitempty"`
	IncludeResolved bool   `json:"include_resolved,omitempty"`
	Since           string `json:"since,omitempty"`
	FailEmpty       bool   `json:"fail_empty,omitempty"`
	Locate          bool   `json:"locate,omitempty"`
	Tab             string `json:"tab,omitempty"`
}

func (in CommentListInput) Validate() error {
	if e := required(in.DocumentID); e != nil {
		return e
	}
	if in.Max < 0 || in.Max > 100 {
		return invalid("max must be 1 through 100")
	}
	if in.Since != "" {
		if _, e := time.Parse(time.RFC3339Nano, in.Since); e != nil {
			return invalid("since must be an RFC3339 timestamp")
		}
	}
	return nil
}

type CommentGetInput struct {
	registry.AccountInput
	DocumentID string `json:"document_id"`
	CommentID  string `json:"comment_id"`
}

func (in CommentGetInput) Validate() error { return required(in.DocumentID, in.CommentID) }

type CommentCreateInput struct {
	registry.MutationInput
	DocumentID string `json:"document_id"`
	Content    string `json:"content"`
	Quoted     string `json:"quoted,omitempty"`
	Anchor     string `json:"anchor,omitempty"`
}

func (in CommentCreateInput) Validate() error { return required(in.DocumentID, in.Content) }

type CommentReplyInput struct {
	registry.MutationInput
	DocumentID string `json:"document_id"`
	CommentID  string `json:"comment_id"`
	Content    string `json:"content,omitempty"`
	Action     string `json:"action,omitempty"`
}

func (in CommentReplyInput) Validate() error {
	if e := required(in.DocumentID, in.CommentID); e != nil {
		return e
	}
	if in.Action != "" && in.Action != "resolve" && in.Action != "reopen" {
		return invalid("action must be resolve or reopen")
	}
	if in.Content == "" && in.Action == "" {
		return invalid("reply content or an action is required")
	}
	return nil
}

type CommentDeleteInput struct {
	registry.MutationInput
	DocumentID string `json:"document_id"`
	CommentID  string `json:"comment_id"`
	Message    string `json:"message,omitempty"`
}

func (in CommentDeleteInput) Validate() error { return required(in.DocumentID, in.CommentID) }

type CommentLocateInput struct {
	CommentGetInput
	Tab                 string `json:"tab,omitempty"`
	MatchCase           bool   `json:"match_case,omitempty"`
	NormalizeWhitespace bool   `json:"normalize_whitespace,omitempty"`
}
type CommentPollInput struct {
	CommentListInput
	IntervalMS    int64 `json:"interval_ms,omitempty"`
	MaxIterations int   `json:"max_iterations,omitempty"`
}

func (in CommentPollInput) Validate() error {
	if e := in.CommentListInput.Validate(); e != nil {
		return e
	}
	if in.IntervalMS < 0 || in.IntervalMS > 60000 || in.MaxIterations < 0 || in.MaxIterations > 100 {
		return invalid("polling limits exceeded")
	}
	return nil
}

type CommentPage struct {
	registry.Page[*drive.Comment]
	Locations map[string]FindResult `json:"locations,omitempty"`
}

func (s *Service) Comments(ctx context.Context, a core.Access, in CommentListInput) (CommentPage, error) {
	out := CommentPage{Page: registry.Page[*drive.Comment]{Items: []*drive.Comment{}}}
	c, e := s.drive(ctx, a.Account, false)
	if e != nil {
		return out, e
	}
	max := in.Max
	if max == 0 {
		max = 100
	}
	token := in.Page
	seen := map[string]bool{}
	for {
		if seen[token] {
			return out, core.E("provider_error", 502, "Google repeated a comment page token")
		}
		seen[token] = true
		q := c.Comments.List(in.DocumentID).Fields("comments,nextPageToken").PageSize(max).PageToken(token).Context(ctx)
		if in.Since != "" {
			q = q.StartModifiedTime(in.Since)
		}
		page, e := q.Do()
		if e != nil {
			return out, e
		}
		for _, comment := range page.Comments {
			if comment != nil && (in.IncludeResolved || !comment.Resolved) {
				out.Items = append(out.Items, comment)
			}
		}
		out.NextPageToken = page.NextPageToken
		out.Complete = page.NextPageToken == ""
		if out.Complete || !in.All {
			if in.FailEmpty && len(out.Items) == 0 {
				return out, core.E("not_found", 404, "no matching comments")
			}
			if in.Locate {
				out.Locations = map[string]FindResult{}
				for _, comment := range out.Items {
					if comment.QuotedFileContent == nil || comment.QuotedFileContent.Value == "" {
						continue
					}
					found, e := s.Find(ctx, a, FindInput{GetInput: GetInput{DocumentID: in.DocumentID, Tab: in.Tab, AllTabs: in.Tab == ""}, Text: comment.QuotedFileContent.Value, NormalizeWhitespace: true, All: true})
					if e != nil {
						return out, e
					}
					out.Locations[comment.Id] = found
				}
			}
			return out, nil
		}
		if len(out.Items) > 100000 {
			return out, core.E("result_too_large", 413, "use paginated comment reads")
		}
		token = page.NextPageToken
	}
}
func (s *Service) Comment(ctx context.Context, a core.Access, in CommentGetInput) (*drive.Comment, error) {
	c, e := s.drive(ctx, a.Account, false)
	if e != nil {
		return nil, e
	}
	return c.Comments.Get(in.DocumentID, in.CommentID).Fields("*").Context(ctx).Do()
}
func (s *Service) CommentAdd(ctx context.Context, a core.Access, in CommentCreateInput) (*drive.Comment, error) {
	c, e := s.drive(ctx, a.Account, true)
	if e != nil {
		return nil, e
	}
	comment := &drive.Comment{Content: in.Content, Anchor: in.Anchor}
	if in.Quoted != "" {
		comment.QuotedFileContent = &drive.CommentQuotedFileContent{Value: in.Quoted, MimeType: "text/plain"}
	}
	return c.Comments.Create(in.DocumentID, comment).Fields("*").Context(ctx).Do()
}
func (s *Service) CommentReply(ctx context.Context, a core.Access, in CommentReplyInput) (*drive.Reply, error) {
	c, e := s.drive(ctx, a.Account, true)
	if e != nil {
		return nil, e
	}
	return c.Replies.Create(in.DocumentID, in.CommentID, &drive.Reply{Content: in.Content, Action: in.Action}).Fields("*").Context(ctx).Do()
}
func (s *Service) CommentDelete(ctx context.Context, a core.Access, in CommentDeleteInput) (map[string]bool, error) {
	c, e := s.drive(ctx, a.Account, true)
	if e != nil {
		return nil, e
	}
	e = c.Comments.Delete(in.DocumentID, in.CommentID).Context(ctx).Do()
	return map[string]bool{"deleted": e == nil}, e
}
func (s *Service) CommentLocate(ctx context.Context, a core.Access, in CommentLocateInput) (FindResult, error) {
	comment, e := s.Comment(ctx, a, in.CommentGetInput)
	if e != nil {
		return FindResult{}, e
	}
	if comment.QuotedFileContent == nil || comment.QuotedFileContent.Value == "" {
		return FindResult{}, core.E("not_found", 404, "comment has no quoted text anchor")
	}
	return s.Find(ctx, a, FindInput{GetInput: GetInput{AccountInput: in.AccountInput, DocumentID: in.DocumentID, Tab: in.Tab, AllTabs: in.Tab == ""}, Text: comment.QuotedFileContent.Value, MatchCase: in.MatchCase, NormalizeWhitespace: in.NormalizeWhitespace, All: true})
}
func (s *Service) CommentPoll(ctx context.Context, a core.Access, in CommentPollInput) (CommentPage, error) {
	n := in.MaxIterations
	if n == 0 {
		n = 1
	}
	interval := in.IntervalMS
	if interval == 0 {
		interval = 1000
	}
	for i := 0; i < n; i++ {
		out, e := s.Comments(ctx, a, in.CommentListInput)
		if e != nil || len(out.Items) > 0 || i == n-1 {
			return out, e
		}
		timer := time.NewTimer(time.Duration(interval) * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return out, ctx.Err()
		case <-timer.C:
		}
	}
	return CommentPage{}, nil
}
func (s *Service) registerComments(r *registry.Registry) error {
	d := func(id, effect, description string) registry.Descriptor {
		v := s.descriptor("docs.comments."+id, "", effect, description)
		scope := drive.DriveReadonlyScope
		if effect != "read" {
			scope = drive.DriveScope
		}
		v.Preflight = func(ctx context.Context, a core.Access) error { _, e := s.Accounts.Client(a.Account, scope); return e }
		return v
	}
	adds := []func() error{
		func() error {
			return registry.Add(r, d("list", "read", "List document comments with pagination, modified-since and resolved filtering."), s.Comments)
		},
		func() error {
			return registry.Add(r, d("get", "read", "Read a document comment and its replies."), s.Comment)
		},
		func() error {
			return registry.Add(r, d("add", "write", "Add a document comment, with optional quote or native anchor."), s.CommentAdd)
		},
		func() error {
			return registry.Add(r, d("reply", "write", "Reply to a document comment or resolve/reopen its thread."), s.CommentReply)
		},
		func() error {
			return registry.Add(r, d("delete", "destructive", "Delete a document comment."), s.CommentDelete)
		},
		func() error {
			return registry.Add(r, d("locate", "read", "Locate a comment's quoted text in document tabs using UTF-16 ranges."), s.CommentLocate)
		},
		func() error {
			return registry.Add(r, d("poll", "read", "Boundedly wait for comments modified since a caller-provided timestamp; no server daemon or shell callback."), s.CommentPoll)
		},
	}
	for _, add := range adds {
		if e := add(); e != nil {
			return e
		}
	}
	for _, action := range []string{"resolve", "reopen"} {
		action := action
		if e := registry.Add(r, d(action, "write", strings.Title(action)+" a comment thread with an optional message."), func(ctx context.Context, a core.Access, in CommentDeleteInput) (*drive.Reply, error) {
			return s.CommentReply(ctx, a, CommentReplyInput{MutationInput: in.MutationInput, DocumentID: in.DocumentID, CommentID: in.CommentID, Content: in.Message, Action: action})
		}); e != nil {
			return e
		}
	}
	return s.registerEditing(r)
}
