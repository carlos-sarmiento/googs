package slides

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/google/uuid"
	api "google.golang.org/api/slides/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

type RequestInput[T any] struct {
	registry.AccountInput
	RequestID          string `json:"request_id,omitempty"`
	PresentationID     string `json:"presentation_id"`
	Request            *T     `json:"request"`
	RequiredRevisionID string `json:"required_revision_id,omitempty"`
	PlanOnly           bool   `json:"plan_only,omitempty"`
}

func (in RequestInput[T]) Validate() error {
	if !in.PlanOnly {
		parsed, e := uuid.Parse(in.RequestID)
		if e != nil || parsed.String() != in.RequestID {
			return invalid("apply requires canonical request_id UUID")
		}
	}

	if e := required(in.PresentationID); e != nil {
		return e
	}

	if in.Request == nil {
		return invalid("request is required")
	}

	if v, ok := any(in.Request).(interface{ Validate() error }); ok {
		return wrapErr(v.Validate())
	}

	return nil
}

func addRequest[T any](r *registry.Registry, s *Service, id, effect string, build func(*T) *api.Request) error {
	return addRequests(r, s, id, effect, func(v *T) []*api.Request { return []*api.Request{build(v)} })
}

func addRequests[T any](r *registry.Registry, s *Service, id, effect string, build func(*T) []*api.Request) error {
	d := s.descriptor("slides."+id, "", effect, "Apply a native typed request, or return a portable request plan without writes using plan_only.")
	d.Resolve = func(raw json.RawMessage) (string, string, error) {
		var in struct {
			PlanOnly bool `json:"plan_only"`
		}
		if e := json.Unmarshal(raw, &in); e != nil {
			return "", "", wrapErr(e)
		}

		if in.PlanOnly {
			return "slides", "read", nil
		}

		return "slides", effect, nil
	}
	d.Preflight = func(ctx context.Context, a core.Access) error {
		_, e := s.client(ctx, a.Account, !strings.HasSuffix(a.Capability, ".read"))
		return e
	}

	return wrapErr(registry.Add(r, d, func(ctx context.Context, a core.Access, in RequestInput[T]) (any, error) {
		request := build(in.Request)
		if in.PlanOnly {
			return PreparedBatch{PresentationID: in.PresentationID, Requests: request, RequiredRevisionID: in.RequiredRevisionID}, nil
		}

		return s.Batch(ctx, a, BatchInput{MutationInput: registry.MutationInput{AccountInput: in.AccountInput, RequestID: in.RequestID}, PresentationID: in.PresentationID, Requests: request, RequiredRevisionID: in.RequiredRevisionID})
	}))
}

func (s *Service) registerOperations(r *registry.Registry) error {
	adds := []func() error{
		func() error {
			return addRequest(r, s, "new-slide", "write", func(v *api.CreateSlideRequest) *api.Request { return &api.Request{CreateSlide: v} })
		},
		func() error {
			return addRequests(r, s, "duplicate-slide", "write", duplicateRequests)
		},
		func() error {
			return addRequest(r, s, "element.create-line", "write", func(v *api.CreateLineRequest) *api.Request { return &api.Request{CreateLine: v} })
		},
		func() error {
			return addRequest(r, s, "element.create-shape", "write", func(v *api.CreateShapeRequest) *api.Request { return &api.Request{CreateShape: v} })
		},
		func() error {
			return addRequests(r, s, "element.delete", "destructive", deleteElementRequests)
		},
		func() error {
			return addRequest(r, s, "element.alt-text", "write", func(v *api.UpdatePageElementAltTextRequest) *api.Request {
				return &api.Request{UpdatePageElementAltText: v}
			})
		},
		func() error {
			return addRequest(r, s, "element.group", "write", func(v *api.GroupObjectsRequest) *api.Request { return &api.Request{GroupObjects: v} })
		},
		func() error {
			return addRequest(r, s, "element.ungroup", "write", func(v *api.UngroupObjectsRequest) *api.Request { return &api.Request{UngroupObjects: v} })
		},
		func() error {
			return addRequest(r, s, "element.transform", "write", func(v *api.UpdatePageElementTransformRequest) *api.Request {
				return &api.Request{UpdatePageElementTransform: v}
			})
		},
		func() error {
			return addRequest(r, s, "element.z-order", "write", func(v *api.UpdatePageElementsZOrderRequest) *api.Request {
				return &api.Request{UpdatePageElementsZOrder: v}
			})
		},

		func() error {
			return addRequest(r, s, "style-text", "write", func(v *api.UpdateTextStyleRequest) *api.Request { return &api.Request{UpdateTextStyle: v} })
		},
		func() error {
			return addRequest(r, s, "paragraph-style", "write", func(v *api.UpdateParagraphStyleRequest) *api.Request { return &api.Request{UpdateParagraphStyle: v} })
		},
		func() error {
			return addRequest(r, s, "link", "write", func(v *api.UpdateTextStyleRequest) *api.Request { return &api.Request{UpdateTextStyle: v} })
		},
		func() error {
			return addRequest(r, s, "table.create", "write", func(v *api.CreateTableRequest) *api.Request { return &api.Request{CreateTable: v} })
		},
		func() error {
			return addRequest(r, s, "table.merge", "write", func(v *api.MergeTableCellsRequest) *api.Request { return &api.Request{MergeTableCells: v} })
		},
		func() error {
			return addRequest(r, s, "table.unmerge", "write", func(v *api.UnmergeTableCellsRequest) *api.Request { return &api.Request{UnmergeTableCells: v} })
		},
		func() error {
			return addRequest(r, s, "table.border.style", "write", func(v *api.UpdateTableBorderPropertiesRequest) *api.Request {
				return &api.Request{UpdateTableBorderProperties: v}
			})
		},
		func() error {
			return addRequests(r, s, "table.cell.style", "write", cellStyleRequests)
		},
		func() error {
			return addRequest(r, s, "table.column.insert", "write", func(v *api.InsertTableColumnsRequest) *api.Request { return &api.Request{InsertTableColumns: v} })
		},
		func() error {
			return addRequest(r, s, "table.column.delete", "destructive", func(v *api.DeleteTableColumnRequest) *api.Request { return &api.Request{DeleteTableColumn: v} })
		},
		func() error {
			return addRequest(r, s, "table.column.size", "write", func(v *api.UpdateTableColumnPropertiesRequest) *api.Request {
				return &api.Request{UpdateTableColumnProperties: v}
			})
		},
		func() error {
			return addRequest(r, s, "table.row.insert", "write", func(v *api.InsertTableRowsRequest) *api.Request { return &api.Request{InsertTableRows: v} })
		},
		func() error {
			return addRequest(r, s, "table.row.delete", "destructive", func(v *api.DeleteTableRowRequest) *api.Request { return &api.Request{DeleteTableRow: v} })
		},
		func() error {
			return addRequest(r, s, "table.row.size", "write", func(v *api.UpdateTableRowPropertiesRequest) *api.Request {
				return &api.Request{UpdateTableRowProperties: v}
			})
		},
		func() error {
			return registry.Add(r, s.planDescriptor("slides.bullets", "write", "Enable or remove bullets for a text range."), s.Bullets)
		},
		func() error {
			return registry.Add(r, s.planDescriptor("slides.element.style", "write", "Update shape, line or image properties with an explicit fields mask."), s.Style)
		},
	}
	for _, add := range adds {
		if e := add(); e != nil {
			return e
		}
	}

	if e := s.registerImages(r); e != nil {
		return e
	}

	return s.registerCreation(r)
}

type BulletsInput struct {
	PlanMutationInput
	PresentationID string                 `json:"presentation_id"`
	ObjectID       string                 `json:"object_id"`
	Range          *api.Range             `json:"range,omitempty"`
	Preset         string                 `json:"preset,omitempty"`
	Off            bool                   `json:"off,omitempty"`
	CellLocation   *api.TableCellLocation `json:"cell_location,omitempty"`
}

func (in BulletsInput) Validate() error {
	if e := in.validatePlan(); e != nil {
		return e
	}

	if e := required(in.PresentationID, in.ObjectID); e != nil {
		return e
	}

	if in.Off && in.Preset != "" {
		return invalid("off and preset are mutually exclusive")
	}

	return nil
}

func (s *Service) Bullets(ctx context.Context, a core.Access, in BulletsInput) (any, error) {
	rng := in.Range
	if rng == nil {
		rng = &api.Range{Type: "ALL"}
	}

	var request *api.Request
	if in.Off {
		request = &api.Request{DeleteParagraphBullets: &api.DeleteParagraphBulletsRequest{ObjectId: in.ObjectID, TextRange: rng, CellLocation: in.CellLocation}}
	} else {
		preset := in.Preset
		if preset == "" {
			preset = "BULLET_DISC_CIRCLE_SQUARE"
		}
		request = &api.Request{CreateParagraphBullets: &api.CreateParagraphBulletsRequest{ObjectId: in.ObjectID, TextRange: rng, CellLocation: in.CellLocation, BulletPreset: preset}}
	}

	if in.PlanOnly {
		return PreparedBatch{PresentationID: in.PresentationID, Requests: []*api.Request{request}}, nil
	}

	return s.Batch(ctx, a, BatchInput{MutationInput: in.mutation(), PresentationID: in.PresentationID, Requests: []*api.Request{request}})
}

type StyleInput struct {
	PlanMutationInput
	PresentationID string               `json:"presentation_id"`
	ObjectID       string               `json:"object_id"`
	Fields         string               `json:"fields"`
	Shape          *api.ShapeProperties `json:"shape,omitempty"`
	Line           *api.LineProperties  `json:"line,omitempty"`
	Image          *api.ImageProperties `json:"image,omitempty"`
}

func (in StyleInput) Validate() error {
	if e := in.validatePlan(); e != nil {
		return e
	}

	if e := required(in.PresentationID, in.ObjectID, in.Fields); e != nil {
		return e
	}

	n := 0
	if in.Shape != nil {
		n++
	}

	if in.Line != nil {
		n++
	}

	if in.Image != nil {
		n++
	}

	if n != 1 {
		return invalid("exactly one of shape, line, or image properties is required")
	}

	return nil
}

func (s *Service) Style(ctx context.Context, a core.Access, in StyleInput) (any, error) {
	if e := in.Validate(); e != nil {
		return nil, e
	}

	request := &api.Request{}
	if in.Shape != nil {
		request.UpdateShapeProperties = &api.UpdateShapePropertiesRequest{ObjectId: in.ObjectID, ShapeProperties: in.Shape, Fields: in.Fields}
	}

	if in.Line != nil {
		request.UpdateLineProperties = &api.UpdateLinePropertiesRequest{ObjectId: in.ObjectID, LineProperties: in.Line, Fields: in.Fields}
	}

	if in.Image != nil {
		request.UpdateImageProperties = &api.UpdateImagePropertiesRequest{ObjectId: in.ObjectID, ImageProperties: in.Image, Fields: in.Fields}
	}

	if in.PlanOnly {
		return PreparedBatch{PresentationID: in.PresentationID, Requests: []*api.Request{request}}, nil
	}

	return s.Batch(ctx, a, BatchInput{MutationInput: in.mutation(), PresentationID: in.PresentationID, Requests: []*api.Request{request}})
}

// PreparedBatch is a portable caller-persisted batch plan. Submit its requests
// through slides.batch-update to apply multiple edits atomically.
type PreparedBatch struct {
	Applied            bool           `json:"applied"`
	PresentationID     string         `json:"presentation_id"`
	Requests           []*api.Request `json:"requests"`
	RequiredRevisionID string         `json:"required_revision_id,omitempty"`
}

type DuplicateSlideRequest struct {
	ObjectID  string            `json:"objectId"`
	ObjectIDs map[string]string `json:"objectIds,omitempty"`
	ToIndex   *int64            `json:"toIndex,omitempty"`
}

func (in DuplicateSlideRequest) Validate() error {
	if e := required(in.ObjectID); e != nil {
		return e
	}

	if in.ToIndex != nil && *in.ToIndex < 0 {
		return invalid("toIndex must be nonnegative")
	}

	return nil
}

func duplicateRequests(in *DuplicateSlideRequest) []*api.Request {
	ids := map[string]string{}
	for k, v := range in.ObjectIDs {
		ids[k] = v
	}

	target := ids[in.ObjectID]
	if target == "" {
		target = "googs_" + strings.ReplaceAll(uuid.NewString(), "-", "")
		ids[in.ObjectID] = target
	}

	reqs := []*api.Request{{DuplicateObject: &api.DuplicateObjectRequest{ObjectId: in.ObjectID, ObjectIds: ids}}}
	if in.ToIndex != nil {
		reqs = append(reqs, &api.Request{UpdateSlidesPosition: &api.UpdateSlidesPositionRequest{SlideObjectIds: []string{target}, InsertionIndex: *in.ToIndex, ForceSendFields: []string{"InsertionIndex"}}})
	}

	return reqs
}

type DeleteElementsRequest struct {
	ObjectIDs []string `json:"objectIds"`
}

func (in DeleteElementsRequest) Validate() error {
	if len(in.ObjectIDs) < 1 || len(in.ObjectIDs) > 1000 {
		return invalid("provide 1-1000 element objectIds")
	}

	return required(in.ObjectIDs...)
}

func deleteElementRequests(in *DeleteElementsRequest) []*api.Request {
	out := make([]*api.Request, 0, len(in.ObjectIDs))
	for _, id := range in.ObjectIDs {
		out = append(out, &api.Request{DeleteObject: &api.DeleteObjectRequest{ObjectId: id}})
	}

	return out
}

type CellStyleRequest struct {
	Properties *api.UpdateTableCellPropertiesRequest `json:"properties,omitempty"`
	Text       *api.UpdateTextStyleRequest           `json:"text,omitempty"`
}

func (in CellStyleRequest) Validate() error {
	if in.Properties == nil && in.Text == nil {
		return invalid("cell properties or text style required")
	}

	return nil
}

func cellStyleRequests(in *CellStyleRequest) []*api.Request {
	out := []*api.Request{}
	if in.Properties != nil {
		out = append(out, &api.Request{UpdateTableCellProperties: in.Properties})
	}

	if in.Text != nil {
		out = append(out, &api.Request{UpdateTextStyle: in.Text})
	}

	return out
}
