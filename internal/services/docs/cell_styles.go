package docs

import api "google.golang.org/api/docs/v1"

func clampCellStyles(requests []*api.Request, maxEnd int64) []*api.Request {
	out := requests[:0]
	for _, req := range requests {
		r := cellStyleRange(req)
		if r == nil {
			out = append(out, req)
			continue
		}

		if r.EndIndex > maxEnd {
			r.EndIndex = maxEnd
		}

		if r.StartIndex >= r.EndIndex {
			continue
		}

		out = append(out, req)
	}

	return out
}

func cellStyleRange(req *api.Request) *api.Range {
	switch {
	case req.UpdateTextStyle != nil:
		return req.UpdateTextStyle.Range
	case req.UpdateParagraphStyle != nil:
		return req.UpdateParagraphStyle.Range
	case req.CreateParagraphBullets != nil:
		return req.CreateParagraphBullets.Range
	case req.DeleteParagraphBullets != nil:
		return req.DeleteParagraphBullets.Range
	default:
		return nil
	}
}
