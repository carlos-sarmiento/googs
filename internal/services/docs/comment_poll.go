package docs

import (
	"context"
	"sort"
	"time"

	"google.golang.org/api/drive/v3"

	"github.com/carlos-sarmiento/googs/internal/core"
)

type CommentPollState struct {
	DocumentID      string   `json:"document_id"`
	IncludeResolved bool     `json:"include_resolved"`
	Watermark       string   `json:"watermark"`
	SeenIDs         []string `json:"seen_ids"`
}
type CommentPollResult struct {
	Items    []*drive.Comment `json:"items"`
	Cursor   CommentPollState `json:"cursor"`
	Complete bool             `json:"complete"`
}

func (s *Service) CommentPoll(ctx context.Context, a core.Access, in CommentPollInput) (CommentPollResult, error) {
	var out CommentPollResult
	if err := in.Validate(); err != nil {
		return out, err
	}

	state := CommentPollState{DocumentID: in.DocumentID, IncludeResolved: in.IncludeResolved, Watermark: in.Since, SeenIDs: []string{}}
	if state.Watermark == "" {
		state.Watermark = time.Now().UTC().Format(time.RFC3339Nano)
	}

	if in.Cursor != nil {
		state = *in.Cursor
		if state.DocumentID != in.DocumentID || state.IncludeResolved != in.IncludeResolved || in.Since != "" && in.Since != state.Watermark {
			return out, invalid("poll cursor does not match document or filters")
		}
	}

	watermark, err := time.Parse(time.RFC3339Nano, state.Watermark)
	if err != nil {
		return out, invalid("cursor watermark must be RFC3339")
	}

	if len(state.SeenIDs) > 100000 {
		return out, invalid("cursor has too many seen IDs")
	}

	seen := map[string]bool{}
	for _, id := range state.SeenIDs {
		seen[id] = true
	}

	n := in.MaxIterations
	if n == 0 {
		n = 1
	}

	interval := in.IntervalMS
	if interval == 0 {
		interval = 60000
	}

	for iteration := 0; iteration < n; iteration++ {
		input := in.CommentListInput
		input.All = true
		input.IncludeResolved = true
		input.Locate = false
		input.FailEmpty = false
		input.Since = state.Watermark

		page, err := s.Comments(ctx, a, input)
		if err != nil {
			return out, err
		}

		if !page.Complete {
			return out, core.E("provider_error", 502, "poll requires complete comment pages")
		}
		latest := watermark

		nextSeen := map[string]bool{}
		for id := range seen {
			nextSeen[id] = true
		}
		out.Items = []*drive.Comment{}
		emitted := map[string]bool{}

		for _, comment := range page.Items {
			if comment == nil {
				continue
			}

			raw := comment.ModifiedTime
			if raw == "" {
				raw = comment.CreatedTime
			}

			timestamp, err := time.Parse(time.RFC3339Nano, raw)
			if err != nil || comment.Id == "" {
				return CommentPollResult{}, core.E("provider_error", 502, "comment omitted a valid timestamp or identifier")
			}

			if timestamp.Before(watermark) || timestamp.Equal(watermark) && seen[comment.Id] {
				continue
			}

			if timestamp.After(latest) {
				latest = timestamp
				nextSeen = map[string]bool{}
			}

			if timestamp.Equal(latest) {
				nextSeen[comment.Id] = true
			}

			if (in.IncludeResolved || !comment.Resolved) && !emitted[comment.Id+raw] {
				emitted[comment.Id+raw] = true
				out.Items = append(out.Items, comment)
			}
		}

		ids := make([]string, 0, len(nextSeen))
		for id := range nextSeen {
			ids = append(ids, id)
		}

		sort.Strings(ids)
		state.Watermark = latest.UTC().Format(time.RFC3339Nano)
		state.SeenIDs = ids
		out.Cursor = state

		out.Complete = true
		if len(out.Items) > 0 || iteration == n-1 {
			return out, nil
		}
		watermark = latest
		seen = nextSeen

		timer := time.NewTimer(time.Duration(interval) * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return CommentPollResult{}, wrapErr(ctx.Err())
		case <-timer.C:
		}
	}

	return out, nil
}
