package docs

import (
	"context"
	"errors"
	"net/url"
	"sort"
	"strings"

	api "google.golang.org/api/docs/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/docsedit"
	"github.com/carlos-sarmiento/googs/internal/docssed"
)

type sedCompositeRun struct {
	service       *Service
	access        core.Access
	input         SedInput
	tab, revision string
	attempted     bool
}

func (r *sedCompositeRun) apply(ctx context.Context, requests []*api.Request) (*api.BatchUpdateDocumentResponse, error) {
	var out *api.BatchUpdateDocumentResponse

	for len(requests) > 0 {
		if r.revision == "" {
			return out, richFailure("sed provider revision acknowledgement")
		}

		n := len(requests)
		if n > 1000 {
			n = 1000
		}
		r.attempted = true
		var e error

		out, e = r.service.Batch(ctx, r.access, BatchInput{MutationInput: r.input.MutationInput, DocumentID: r.input.DocumentID, Requests: requests[:n], RequiredRevisionID: r.revision})
		if e != nil {
			return out, e
		}
		r.revision = richRevision(out)
		requests = requests[n:]
	}

	return out, nil
}

func (r *sedCompositeRun) refresh(ctx context.Context) (loaded, error) {
	if r.revision == "" {
		return loaded{}, richFailure("sed provider revision acknowledgement")
	}

	l, e := r.service.loadEdit(ctx, r.access, r.input.DocumentID, r.tab)
	if e != nil || l.document.RevisionId != r.revision {
		return loaded{}, richFailure("sed concurrent revision check")
	}

	return l, nil
}

func sedFootnote(action docssed.MatchAction) bool {
	for _, format := range action.Replacement.Formats {
		if format == "footnote" {
			return true
		}
	}

	return false
}

func sedCompositeActions(l loaded, exp docssed.Expression) ([]docssed.MatchAction, error) {
	segment := l.segment

	if exp.Address != nil {
		var e error

		segment, e = sedAddressedSegment(segment, exp.Address)
		if e != nil {
			return nil, e
		}
	}

	if exp.Address == nil && exp.Command == docssed.CommandSubstitute && (exp.Pattern == "^" || exp.Pattern == "$" || exp.Pattern == "^$") {
		if exp.Pattern == "^$" {
			empty := len(segment.Tables) == 0
			for _, run := range segment.TextRuns {
				if strings.TrimSpace(run.Text) != "" {
					empty = false
				}
			}

			if !empty {
				return nil, nil
			}
		}

		index := int64(1)
		if exp.Pattern == "$" {
			index = segment.BodyEndIndex - 1
			if index < 1 {
				index = 1
			}
		}
		exp.Pattern = "^"
		exp.Global = false
		exp.NthMatch = 0

		return wrapResult(docssed.PlanMatches(docssed.DocumentSegment{TextRuns: []docssed.DocumentTextRun{{Text: "\n", StartIndex: index, EndIndex: index + 1}}}, exp))
	}

	if exp.Address == nil && (exp.Command == docssed.CommandAppend || exp.Command == docssed.CommandInsert) {
		planner, e := docssed.NewParagraphPlanner(exp)
		if e != nil {
			return nil, wrapErr(e)
		}
		mutations := planner.PlanInsert(segment, exp.Replacement, exp.Command == docssed.CommandInsert)
		var actions []docssed.MatchAction

		for _, m := range mutations {
			index := m.StartIndex
			if index >= segment.BodyEndIndex {
				index = segment.BodyEndIndex - 1
			}
			synthetic := exp
			synthetic.Pattern = "^"
			synthetic.Command = docssed.CommandSubstitute
			synthetic.Global = false
			synthetic.NthMatch = 0

			part, e := docssed.PlanMatches(docssed.DocumentSegment{TextRuns: []docssed.DocumentTextRun{{Text: "\n", StartIndex: index, EndIndex: index + 1}}}, synthetic)
			if e != nil {
				return nil, wrapErr(e)
			}

			actions = append(actions, part...)
		}

		return actions, nil
	}

	return wrapResult(docssed.PlanMatches(segment, exp))
}

// sedImageStager validates image specs and claims owned uploads. The claims and
// revokes it records are settled by sedComposite's deferred cleanup.
type sedImageStager struct {
	service *Service
	access  core.Access
	urls    map[string]string
	claims  []string
	revokes []func()
}

func (g *sedImageStager) prepare(ctx context.Context, spec *docssed.ImageSpec) error {
	if spec.Width < 0 || spec.Height < 0 {
		return invalid("image dimensions cannot be negative")
	}

	if strings.HasPrefix(spec.URL, "upload:") {
		id := strings.TrimPrefix(spec.URL, "upload:")
		if id == "" || g.service.Transfers == nil {
			return invalid("owned image staging unavailable")
		}

		uri, ok := g.urls[id]
		if !ok {
			var revoke func()
			var e error

			uri, revoke, e = g.service.Transfers.ProviderURL(ctx, id, g.access, "docs.sed")
			if e != nil {
				return wrapErr(e)
			}
			g.urls[id] = uri
			g.claims = append(g.claims, id)
			g.revokes = append(g.revokes, revoke)
		}
		spec.URL = uri

		return nil
	}

	u, e := url.Parse(spec.URL)
	if e != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.Fragment != "" {
		return invalid("image requires an HTTP(S) URL or owned upload: handle")
	}

	return nil
}

// sedComposite owns all follow-up effects for one expression. Preflighted image
// grants stay claimed after an ambiguous composite; no retry recreates tables or
// footnotes that may already exist.
func (s *Service) sedComposite(ctx context.Context, a core.Access, in SedInput, l loaded, exp docssed.Expression) (count int, handled bool, err error) {
	if exp.Cell != nil || (exp.Table != nil && !exp.Table.IsCreate) {
		return 0, false, nil
	}

	if exp.Address != nil && exp.Command != docssed.CommandSubstitute {
		return 0, false, nil
	}

	if exp.Command == docssed.CommandDelete || exp.Command == docssed.CommandTransliterate {
		return 0, false, nil
	}
	runner := &sedCompositeRun{service: s, access: a, input: in, tab: l.id, revision: l.document.RevisionId}
	stager := &sedImageStager{service: s, access: a, urls: map[string]string{}}

	defer func() {
		for _, revoke := range stager.revokes {
			revoke()
		}

		for _, id := range stager.claims {
			if e := s.Transfers.FinishUpload(ctx, id, a, err == nil, !runner.attempted); e != nil && err == nil {
				err = wrapErr(e)
			}
		}

		if err != nil {
			var before *core.BeforeEffectError
			if !runner.attempted {
				err = core.BeforeEffect(err)
			} else if errors.As(err, &before) {
				err = richFailure("sed composite follow-up")
			}
		}
	}()

	table := exp.TableCreate
	if table == nil {
		table = docssed.ParseTableCreate(exp.Replacement)
	}

	if table == nil {
		table = docssed.ParsePipeTable(exp.Replacement)
	}

	if table != nil {
		count, err = sedCompositeTables(ctx, runner, l, exp, table)

		return count, true, err
	}

	ref := exp.Image
	if ref == nil {
		ref = docssed.ParseImageReference(exp.Pattern)
	}

	if ref != nil {
		count, err = sedCompositeImageRefs(ctx, runner, stager, l, exp, ref)

		return count, true, err
	}

	actions, e := sedCompositeActions(l, exp)
	if e != nil {
		return 0, false, e
	}

	for _, action := range actions {
		if action.Replacement.Image != nil || sedFootnote(action) {
			handled = true
		}
	}

	if !handled {
		return 0, false, nil
	}

	sort.Slice(actions, func(i, j int) bool { return actions[i].StartIndex > actions[j].StartIndex })
	// Validate every branch and claim every image before the first provider edit.
	if e := sedCompositePrepareActions(ctx, stager, actions, l, exp); e != nil {
		return 0, true, e
	}

	for _, action := range actions {
		if e := runner.applyAction(ctx, action); e != nil {
			return count, true, e
		}

		count++
	}

	return count, true, nil
}

func sedCompositeTables(ctx context.Context, runner *sedCompositeRun, l loaded, exp docssed.Expression, table *docssed.TableCreateSpec) (int, error) {
	if table.Rows < 1 || table.Columns < 1 {
		return 0, invalid("table dimensions must be positive")
	}

	for _, row := range table.Cells {
		for _, cell := range row {
			if _, e := sedTextPlan(docssed.PlanCellInsertion(1, cell), l.id); e != nil {
				return 0, e
			}
		}
	}
	var actions []docssed.MatchAction

	if exp.Command == docssed.CommandSubstitute && exp.Address == nil && exp.Pattern != "^" && exp.Pattern != "$" && exp.Pattern != "^$" {
		planner, e := docssed.NewTableCreatePlanner(exp, *table)
		if e != nil {
			return 0, wrapErr(e)
		}

		if m := planner.Plan(l.segment); m != nil {
			actions = []docssed.MatchAction{{StartIndex: m.StartIndex, EndIndex: m.EndIndex}}
		}
	} else {
		var e error

		actions, e = sedCompositeActions(l, exp)
		if e != nil {
			return 0, e
		}
	}

	sort.Slice(actions, func(i, j int) bool { return actions[i].StartIndex > actions[j].StartIndex })

	count := 0

	for _, action := range actions {
		if e := runner.createTable(ctx, action, *table); e != nil {
			return count, e
		}

		count++
	}

	return count, nil
}

func sedCompositeImageRefs(ctx context.Context, runner *sedCompositeRun, stager *sedImageStager, l loaded, exp docssed.Expression, ref *docssed.ImageReference) (int, error) {
	projection := docssed.ProjectDocument(&api.Document{Body: l.tab.Body, InlineObjects: l.tab.InlineObjects, PositionedObjects: l.tab.PositionedObjects})

	var images []docssed.DocumentImage
	if projection.Legacy != nil {
		images = projection.Legacy.Images
	}

	selected := sedSelectedImages(images, ref)
	if !exp.Global && len(selected) > 1 {
		selected = selected[:1]
	}

	if len(selected) == 0 {
		return 0, nil
	}

	sort.Slice(selected, func(i, j int) bool { return selected[i].Index > selected[j].Index })

	replacement := docssed.ParseImageSyntax(exp.Replacement)
	if replacement == nil && strings.HasPrefix(exp.Replacement, "!(") && strings.HasSuffix(exp.Replacement, ")") {
		replacement = &docssed.ImageSpec{URL: exp.Replacement[2 : len(exp.Replacement)-1]}
	}

	if replacement != nil {
		if e := stager.prepare(ctx, replacement); e != nil {
			return 0, e
		}
	}
	var requests []*api.Request

	for _, image := range selected {
		if replacement != nil {
			requests = append(requests, &api.Request{ReplaceImage: &api.ReplaceImageRequest{ImageObjectId: image.ObjectID, Uri: replacement.URL, TabId: l.id}})
			continue
		}

		if image.IsPositioned {
			requests = append(requests, &api.Request{DeletePositionedObject: &api.DeletePositionedObjectRequest{ObjectId: image.ObjectID, TabId: l.id}})
		} else {
			requests = append(requests, docsedit.BuildDeleteRequest(docsedit.Range{Start: image.Index, End: image.Index + 1}, l.id))
		}

		if exp.Replacement != "" {
			if image.Index < 1 {
				return 0, invalid("positioned image has no insertion anchor")
			}
			requests = append(requests, docsedit.BuildInsertRequest(exp.Replacement, image.Index, l.id))
		}
	}

	if _, e := runner.apply(ctx, requests); e != nil {
		return 0, e
	}

	return len(selected), nil
}

// sedCompositeImageSpec copies an action's image and applies the expression's
// brace dimensions. Semantic enrichment extracts trailing image dimensions as
// brace spans; retain those dimensions when classifying the image.
func sedCompositeImageSpec(image docssed.ImageSpec, exp docssed.Expression) docssed.ImageSpec {
	if exp.Brace != nil {
		if exp.Brace.Width != 0 {
			image.Width = exp.Brace.Width
		}

		if exp.Brace.Height != 0 {
			image.Height = exp.Brace.Height
		}
	}

	for _, span := range exp.BraceSpans {
		if span != nil && span.Expr != nil {
			if span.Expr.Width != 0 {
				image.Width = span.Expr.Width
			}

			if span.Expr.Height != 0 {
				image.Height = span.Expr.Height
			}
		}
	}

	return image
}

func sedCompositePrepareActions(ctx context.Context, stager *sedImageStager, actions []docssed.MatchAction, l loaded, exp docssed.Expression) error {
	for i := range actions {
		action := &actions[i]
		if action.Replacement.Image != nil {
			image := sedCompositeImageSpec(*action.Replacement.Image, exp)

			action.Replacement.Image = &image
			if e := stager.prepare(ctx, &image); e != nil {
				return e
			}
		} else if !sedFootnote(*action) {
			if _, e := sedActionRequests(*action, l.id); e != nil {
				return e
			}
		}
	}

	return nil
}

func (r *sedCompositeRun) applyAction(ctx context.Context, action docssed.MatchAction) error {
	switch {
	case action.Replacement.Image != nil:
		return r.applyImage(ctx, action)
	case sedFootnote(action):
		return r.applyFootnote(ctx, action)
	default:
		requests, e := sedActionRequests(action, r.tab)
		if e != nil {
			return e
		}

		if _, e = r.apply(ctx, requests); e != nil {
			return e
		}

		return nil
	}
}

func (r *sedCompositeRun) applyImage(ctx context.Context, action docssed.MatchAction) error {
	if action.EndIndex > action.StartIndex {
		if _, e := r.apply(ctx, []*api.Request{docsedit.BuildDeleteRequest(docsedit.Range{Start: action.StartIndex, End: action.EndIndex}, r.tab)}); e != nil {
			return e
		}
	}
	image := action.Replacement.Image

	q := &api.InsertInlineImageRequest{Uri: image.URL, Location: &api.Location{Index: action.StartIndex, TabId: r.tab}}
	if image.Width > 0 || image.Height > 0 {
		q.ObjectSize = &api.Size{}
		if image.Width > 0 {
			q.ObjectSize.Width = &api.Dimension{Magnitude: float64(image.Width), Unit: "PT"}
		}

		if image.Height > 0 {
			q.ObjectSize.Height = &api.Dimension{Magnitude: float64(image.Height), Unit: "PT"}
		}
	}

	if _, e := r.apply(ctx, []*api.Request{{InsertInlineImage: q}}); e != nil {
		return e
	}

	return nil
}

func (r *sedCompositeRun) applyFootnote(ctx context.Context, action docssed.MatchAction) error {
	var requests []*api.Request
	if action.EndIndex > action.StartIndex {
		requests = append(requests, docsedit.BuildDeleteRequest(docsedit.Range{Start: action.StartIndex, End: action.EndIndex}, r.tab))
	}
	requests = append(requests, &api.Request{CreateFootnote: &api.CreateFootnoteRequest{Location: &api.Location{Index: action.StartIndex, TabId: r.tab}}})

	out, e := r.apply(ctx, requests)
	if e != nil {
		return e
	}
	id := ""

	if out != nil {
		for _, reply := range out.Replies {
			if reply != nil && reply.CreateFootnote != nil {
				id = reply.CreateFootnote.FootnoteId
			}
		}
	}

	if id == "" {
		return richFailure("sed created footnote identity")
	}

	if action.Replacement.Text != "" {
		if _, e := r.apply(ctx, []*api.Request{{InsertText: &api.InsertTextRequest{Text: action.Replacement.Text, EndOfSegmentLocation: &api.EndOfSegmentLocation{SegmentId: id, TabId: r.tab}}}}); e != nil {
			return e
		}
	}

	return nil
}

func (r *sedCompositeRun) createTable(ctx context.Context, action docssed.MatchAction, spec docssed.TableCreateSpec) error {
	var requests []*api.Request
	if action.EndIndex > action.StartIndex {
		requests = append(requests, docsedit.BuildDeleteRequest(docsedit.Range{Start: action.StartIndex, End: action.EndIndex}, r.tab))
	}

	requests = append(requests, &api.Request{InsertTable: &api.InsertTableRequest{Rows: int64(spec.Rows), Columns: int64(spec.Columns), Location: &api.Location{Index: action.StartIndex, TabId: r.tab}}})
	if _, e := r.apply(ctx, requests); e != nil {
		return e
	}

	if len(spec.Cells) == 0 && !spec.Header {
		return nil
	}

	l, e := r.refresh(ctx)
	if e != nil {
		return e
	}
	var table *api.Table

	for _, candidate := range allNativeTables(l.tab) {
		if candidate.start == action.StartIndex+1 {
			table = candidate.table
			break
		}
	}

	if table == nil || len(table.TableRows) != spec.Rows {
		return richFailure("sed exact created table identification")
	}

	requests = nil
	if spec.Header {
		requests = append(requests, &api.Request{PinTableHeaderRows: &api.PinTableHeaderRowsRequest{TableStartLocation: &api.Location{Index: action.StartIndex + 1, TabId: r.tab}, PinnedHeaderRowsCount: 1}})
	}

	for row := len(spec.Cells) - 1; row >= 0; row-- {
		if row >= len(table.TableRows) || table.TableRows[row] == nil || len(table.TableRows[row].TableCells) != spec.Columns {
			return richFailure("sed created table dimensions")
		}

		for col := len(spec.Cells[row]) - 1; col >= 0; col-- {
			cell := table.TableRows[row].TableCells[col]
			if cell == nil || len(cell.Content) == 0 || cell.Content[0] == nil {
				return richFailure("sed created cell location")
			}

			part, cellErr := sedTextPlan(docssed.PlanCellInsertion(cell.Content[0].StartIndex, spec.Cells[row][col]), r.tab)
			if cellErr != nil {
				return richFailure("sed table cell rendering")
			}

			requests = append(requests, part...)
		}
	}
	_, e = r.apply(ctx, requests)

	return e
}

func sedSelectedImages(images []docssed.DocumentImage, ref *docssed.ImageReference) []docssed.DocumentImage {
	if ref.AllImages {
		return images
	}

	if ref.ByPosition {
		n := ref.Position
		if n < 0 {
			n = len(images) + n + 1
		}

		if n >= 1 && n <= len(images) {
			return images[n-1 : n]
		}

		return nil
	}
	var selected []docssed.DocumentImage

	if ref.ByAlt && ref.AltRegex != nil {
		for _, image := range images {
			if ref.AltRegex.MatchString(image.Alt) {
				selected = append(selected, image)
			}
		}
	}

	return selected
}
