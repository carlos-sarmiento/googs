package drive

import (
	"context"
	"fmt"
	"strings"
	"time"

	"google.golang.org/api/drive/v3"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

type FilePageInput struct {
	registry.AccountInput
	FileID string `json:"file_id"`
	Max    int64  `json:"max,omitempty"`
	Page   string `json:"page,omitempty"`
	All    bool   `json:"all_pages,omitempty"`
}

func (in FilePageInput) Validate() error {
	if e := required(in.FileID); e != nil {
		return e
	}

	if in.Max < 0 || in.Max > 1000 {
		return invalid("max must be 1-1000")
	}

	return nil
}

func filePages[T any](ctx context.Context, in FilePageInput, fetch func(string, int64) ([]T, string, error)) (registry.Page[T], error) {
	out := registry.Page[T]{Items: []T{}}
	token := in.Page

	n := in.Max
	if n == 0 {
		n = 100
	}
	seen := map[string]bool{}

	for {
		if e := ctx.Err(); e != nil {
			return out, fmt.Errorf("%w", e)
		}

		if seen[token] {
			return out, core.E("provider_error", 502, "Google repeated a page token")
		}
		seen[token] = true

		items, next, e := fetch(token, n)
		if e != nil {
			return out, e
		}

		out.Items = append(out.Items, items...)
		out.NextPageToken = next

		out.Complete = next == ""
		if !in.All || out.Complete {
			return out, nil
		}

		if len(out.Items) > 100000 {
			return out, core.E("result_too_large", 413, "use paginated reads")
		}
		token = next
	}
}

type CommentsInput struct {
	FilePageInput
	IncludeQuoted bool   `json:"include_quoted,omitempty"`
	Since         string `json:"since,omitempty"`
}

func (in CommentsInput) Validate() error {
	if e := in.FilePageInput.Validate(); e != nil {
		return e
	}

	if in.Max > 100 {
		return invalid("comments max cannot exceed 100")
	}

	if in.Since != "" {
		if _, e := time.Parse(time.RFC3339, in.Since); e != nil {
			return invalid("since must be RFC3339")
		}
	}

	return nil
}

type CommentInput struct {
	registry.AccountInput
	FileID    string `json:"file_id"`
	CommentID string `json:"comment_id"`
}

func (in CommentInput) Validate() error { return required(in.FileID, in.CommentID) }

type CommentCreateInput struct {
	registry.MutationInput
	FileID  string `json:"file_id"`
	Content string `json:"content"`
	Quoted  string `json:"quoted,omitempty"`
}

func (in CommentCreateInput) Validate() error {
	if e := required(in.FileID); e != nil {
		return e
	}

	if strings.TrimSpace(in.Content) == "" {
		return invalid("content is required")
	}

	return nil
}

type CommentUpdateInput struct {
	CommentCreateInput
	CommentID string `json:"comment_id"`
}

func (in CommentUpdateInput) Validate() error {
	if e := in.CommentCreateInput.Validate(); e != nil {
		return e
	}

	return required(in.CommentID)
}

type CommentDeleteInput struct {
	registry.MutationInput
	FileID    string `json:"file_id"`
	CommentID string `json:"comment_id"`
}

func (in CommentDeleteInput) Validate() error { return required(in.FileID, in.CommentID) }

type ReplyInput struct {
	CommentDeleteInput
	Content string `json:"content,omitempty"`
	Action  string `json:"action,omitempty"`
}

func (in ReplyInput) Validate() error {
	if e := in.CommentDeleteInput.Validate(); e != nil {
		return e
	}

	if in.Action != "" && in.Action != "resolve" && in.Action != "reopen" {
		return invalid("action must be resolve or reopen")
	}

	if in.Content == "" && in.Action == "" {
		return invalid("content or action required")
	}

	return nil
}

type ResolveInput struct {
	CommentDeleteInput
	Message string `json:"message,omitempty"`
}
type RevisionInput struct {
	registry.AccountInput
	FileID     string `json:"file_id"`
	RevisionID string `json:"revision_id"`
}

func (in RevisionInput) Validate() error { return required(in.FileID, in.RevisionID) }
func (s *Service) Comments(ctx context.Context, a core.Access, in CommentsInput) (registry.Page[*drive.Comment], error) {
	c, e := s.client(ctx, a.Account, false)
	if e != nil {
		return registry.Page[*drive.Comment]{}, e
	}

	return filePages(ctx, in.FilePageInput, func(token string, n int64) ([]*drive.Comment, string, error) {
		call := c.Comments.List(in.FileID).PageSize(n).PageToken(token).Fields("*").Context(ctx)
		if in.Since != "" {
			call = call.StartModifiedTime(in.Since)
		}

		p, e := call.Do()
		if e != nil {
			return nil, "", fmt.Errorf("%w", e)
		}

		if !in.IncludeQuoted {
			for _, comment := range p.Comments {
				comment.QuotedFileContent = nil
			}
		}

		return p.Comments, p.NextPageToken, nil
	})
}

func (s *Service) Comment(ctx context.Context, a core.Access, in CommentInput) (*drive.Comment, error) {
	c, e := s.client(ctx, a.Account, false)
	if e != nil {
		return nil, e
	}

	return wrapResult(c.Comments.Get(in.FileID, in.CommentID).Fields("*").Context(ctx).Do())
}

func (s *Service) CreateComment(ctx context.Context, a core.Access, in CommentCreateInput) (*drive.Comment, error) {
	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, e
	}

	comment := &drive.Comment{Content: in.Content}
	if in.Quoted != "" {
		comment.QuotedFileContent = &drive.CommentQuotedFileContent{MimeType: "text/plain", Value: in.Quoted}
	}

	return wrapResult(c.Comments.Create(in.FileID, comment).Fields("*").Context(ctx).Do())
}

func (s *Service) UpdateComment(ctx context.Context, a core.Access, in CommentUpdateInput) (*drive.Comment, error) {
	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, e
	}

	return wrapResult(c.Comments.Update(in.FileID, in.CommentID, &drive.Comment{Content: in.Content}).Fields("*").Context(ctx).Do())
}

func (s *Service) DeleteComment(ctx context.Context, a core.Access, in CommentDeleteInput) (Result, error) {
	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return Result{}, e
	}
	e = c.Comments.Delete(in.FileID, in.CommentID).Context(ctx).Do()

	return Result{Success: e == nil}, wrapErr(e)
}

func (s *Service) Reply(ctx context.Context, a core.Access, in ReplyInput) (*drive.Reply, error) {
	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, e
	}

	return wrapResult(c.Replies.Create(in.FileID, in.CommentID, &drive.Reply{Content: in.Content, Action: in.Action}).Fields("*").Context(ctx).Do())
}

func (s *Service) ResolveComment(ctx context.Context, a core.Access, in ResolveInput) (*drive.Reply, error) {
	return s.Reply(ctx, a, ReplyInput{CommentDeleteInput: in.CommentDeleteInput, Content: in.Message, Action: "resolve"})
}

func (s *Service) ReopenComment(ctx context.Context, a core.Access, in ResolveInput) (*drive.Reply, error) {
	return s.Reply(ctx, a, ReplyInput{CommentDeleteInput: in.CommentDeleteInput, Content: in.Message, Action: "reopen"})
}

func (s *Service) Revisions(ctx context.Context, a core.Access, in FilePageInput) (registry.Page[*drive.Revision], error) {
	if in.Max == 0 {
		in.Max = 200
	}

	c, e := s.client(ctx, a.Account, false)
	if e != nil {
		return registry.Page[*drive.Revision]{}, e
	}

	return filePages(ctx, in, func(token string, n int64) ([]*drive.Revision, string, error) {
		p, e := c.Revisions.List(in.FileID).PageSize(n).PageToken(token).Fields("*").Context(ctx).Do()
		if e != nil {
			return nil, "", fmt.Errorf("%w", e)
		}

		for _, v := range p.Revisions {
			v.ExportLinks = nil
		}

		return p.Revisions, p.NextPageToken, nil
	})
}

func (s *Service) Revision(ctx context.Context, a core.Access, in RevisionInput) (*drive.Revision, error) {
	c, e := s.client(ctx, a.Account, false)
	if e != nil {
		return nil, e
	}

	v, e := c.Revisions.Get(in.FileID, in.RevisionID).Fields("*").Context(ctx).Do()
	if v != nil {
		v.ExportLinks = nil
	}

	return v, wrapErr(e)
}

func (s *Service) descriptor(id, effect, description string) registry.Descriptor {
	return registry.Descriptor{ID: id, Name: strings.NewReplacer(".", "_", "-", "_").Replace(id), Product: "drive", Effect: effect, Description: description, Sources: []string{id}, MutatesProvider: effect != "read", Preflight: func(ctx context.Context, a core.Access) error {
		_, e := s.client(ctx, a.Account, effect != "read")
		return e
	}}
}

func (s *Service) registerCommentsRevisions(r *registry.Registry) error {
	d := s.descriptor

	calls := []func() error{
		func() error {
			return registry.Add(r, d("drive.comments.list", "read", "List comments with optional quoted content and modification filter."), s.Comments)
		},
		func() error {
			return registry.Add(r, d("drive.comments.get", "read", "Read one Drive comment and its replies."), s.Comment)
		},
		func() error {
			return registry.Add(r, d("drive.comments.create", "write", "Create a comment, optionally anchored to quoted text."), s.CreateComment)
		},
		func() error {
			return registry.Add(r, d("drive.comments.update", "write", "Update a Drive comment."), s.UpdateComment)
		},
		func() error {
			return registry.Add(r, d("drive.comments.delete", "destructive", "Delete a Drive comment."), s.DeleteComment)
		},
		func() error {
			return registry.Add(r, d("drive.comments.reply", "write", "Reply to a Drive comment, optionally resolving or reopening it."), s.Reply)
		},
		func() error {
			return registry.Add(r, d("drive.comments.resolve", "write", "Resolve a Drive comment."), s.ResolveComment)
		},
		func() error {
			return registry.Add(r, d("drive.comments.reopen", "write", "Reopen a Drive comment."), s.ReopenComment)
		},
		func() error {
			return registry.Add(r, d("drive.revisions.list", "read", "List Drive file revisions with pagination."), s.Revisions)
		},
		func() error {
			return registry.Add(r, d("drive.revisions.get", "read", "Read Drive revision metadata."), s.Revision)
		},
	}
	for _, call := range calls {
		if e := call(); e != nil {
			return e
		}
	}

	return nil
}
