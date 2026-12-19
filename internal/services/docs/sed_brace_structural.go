package docs

import (
	"strings"
	"time"

	"google.golang.org/api/docs/v1"
)

// buildColumnsRequest creates UpdateSectionStyleRequest to set column count.
// The range should span the section containing the match.
func buildColumnsRequest(be *braceExpr, sectionStart, sectionEnd int64) []*docs.Request {
	if be == nil || be.Cols <= 0 {
		return nil
	}

	// Build column properties array — one per column with equal width
	// Google Docs handles equal distribution automatically when widths not specified
	// Google Docs requires padding on each column property.
	// Default 36pt (0.5in) gap between columns.
	var colProps []*docs.SectionColumnProperties
	for i := 0; i < be.Cols; i++ {
		colProps = append(colProps, &docs.SectionColumnProperties{
			PaddingEnd: &docs.Dimension{Magnitude: 36, Unit: "PT"},
		})
	}

	return []*docs.Request{
		{
			UpdateSectionStyle: &docs.UpdateSectionStyleRequest{
				Range: &docs.Range{
					StartIndex: sectionStart,
					EndIndex:   sectionEnd,
				},
				SectionStyle: &docs.SectionStyle{
					ColumnProperties:     colProps,
					ColumnSeparatorStyle: "NONE",
				},
				Fields: "columnProperties,columnSeparatorStyle",
			},
		},
	}
}

// buildCheckboxRequests creates a checklist paragraph using BULLET_CHECKBOX preset.
// For {check=y}, the checked state cannot be toggled via API — Google Docs API
// creates unchecked checkboxes only. Users must manually check them.
func buildCheckboxRequests(be *braceExpr, start, end int64) []*docs.Request {
	if be == nil || be.Check == nil {
		return nil
	}

	// CreateParagraphBullets with BULLET_CHECKBOX preset creates checkbox lists.
	// Note: The API does not support setting the checked state programmatically.
	// All checkboxes are created unchecked; {check=y} is documented as a limitation.
	return []*docs.Request{
		{
			CreateParagraphBullets: &docs.CreateParagraphBulletsRequest{
				Range:        &docs.Range{StartIndex: start, EndIndex: end + 1},
				BulletPreset: "BULLET_CHECKBOX",
			},
		},
	}
}

// buildBookmarkRequest creates a NamedRange (bookmark) at the matched text.
// Bookmarks can be linked via {u=#name} syntax.
func buildBookmarkRequest(be *braceExpr, start, end int64) []*docs.Request {
	if be == nil || be.Bookmark == "" {
		return nil
	}

	return []*docs.Request{
		{
			CreateNamedRange: &docs.CreateNamedRangeRequest{
				Name: be.Bookmark,
				Range: &docs.Range{
					StartIndex: start,
					EndIndex:   end,
				},
			},
		},
	}
}

// buildPersonChipRequest creates an InsertPerson request for person smart chips.
// Syntax: chip://person/email@example.com
func buildPersonChipRequest(email string, index int64) []*docs.Request {
	if email == "" {
		return nil
	}

	return []*docs.Request{
		{
			InsertPerson: &docs.InsertPersonRequest{
				Location: &docs.Location{Index: index},
				PersonProperties: &docs.PersonProperties{
					Email: email,
				},
			},
		},
	}
}

// ChipType represents the type of smart chip to insert.
type ChipType int

const chipTypePersonName = "person"

const (
	ChipTypeUnknown ChipType = iota
	ChipTypePerson
	ChipTypeDate
	ChipTypeFile
	ChipTypePlace
	ChipTypeDropdown
	ChipTypeChart
	ChipTypeBookmark
)

// ChipSpec holds parsed smart chip specification.
type ChipSpec struct {
	Type    ChipType
	Value   string   // email for person, date string for date, etc.
	Options []string // dropdown options
}

// parseChipURI parses a chip:// URI into a ChipSpec.
// Supported formats:
//   - chip://person/email@example.com
//   - chip://date/2026-03-15
//   - chip://file/DOC_ID
//   - chip://place/Orlando, FL
//   - chip://dropdown/Draft|Review|Done
//   - chip://bookmark/section-1
func parseChipURI(uri string) *ChipSpec {
	if !strings.HasPrefix(uri, "chip://") {
		return nil
	}

	// Remove prefix
	path := uri[7:] // "chip://" is 7 chars

	parts := strings.SplitN(path, "/", 2)
	if len(parts) < 2 {
		return nil
	}

	chipType := strings.ToLower(parts[0])
	value := parts[1]

	spec := &ChipSpec{Value: value}

	switch chipType {
	case chipTypePersonName:
		spec.Type = ChipTypePerson
	case strDate:
		spec.Type = ChipTypeDate
	case strFile:
		spec.Type = ChipTypeFile
	case "place":
		spec.Type = ChipTypePlace
	case "dropdown":
		spec.Type = ChipTypeDropdown
		// Parse pipe-separated options
		spec.Options = strings.Split(value, "|")
	case "chart":
		spec.Type = ChipTypeChart
	case "bookmark":
		spec.Type = ChipTypeBookmark
	default:
		return nil
	}

	return spec
}

// buildChipRequests creates requests for smart chip insertion based on chip:// URI.
// Supported chips:
//   - person: Uses InsertPerson API (fully supported)
//   - bookmark: Uses Link with BookmarkId (fully supported)
//
// Limited/unsupported chips (documented as API limitations):
//   - date: No InsertDate request in API
//   - file: RichLink is read-only
//   - place: No InsertPlace request in API
//   - dropdown: No InsertDropdown request in API
//   - chart: Use InsertInlineSheetsChart (requires sheetId, separate handling)
func buildChipRequests(be *braceExpr, index int64) []*docs.Request {
	if be == nil || be.URL == "" || !strings.HasPrefix(be.URL, "chip://") {
		return nil
	}

	chip := parseChipURI(be.URL)
	if chip == nil {
		return nil
	}

	switch chip.Type {
	case ChipTypePerson:
		return buildPersonChipRequest(chip.Value, index)

	case ChipTypeBookmark:
		// Bookmark chip is handled via link with BookmarkId
		// This is covered in buildBraceTextStyleRequests via {u=#name}
		// We convert chip://bookmark/name to #name for consistency
		return nil

	case ChipTypeDate:
		// Google Docs API limitation: No InsertDate request.
		// Date chips cannot be created programmatically.
		// TODO: When API support is added, implement here.
		return nil

	case ChipTypeFile:
		// Google Docs API limitation: RichLink is read-only.
		// File chips cannot be created via batchUpdate.
		// Workaround: Insert a regular hyperlink to the Drive file.
		return nil

	case ChipTypePlace:
		// Google Docs API limitation: No InsertPlace request.
		// Place chips cannot be created programmatically.
		return nil

	case ChipTypeDropdown:
		// Google Docs API limitation: No InsertDropdown request.
		// Dropdown chips cannot be created programmatically.
		return nil

	case ChipTypeChart:
		// InsertInlineSheetsChart exists but requires sheetId and chartId.
		// Parse format: chip://chart/SHEET_ID/CHART_INDEX
		// This is complex and handled separately in docs_sed_image.go
		return nil
	}

	return nil
}

// buildStructuralRequests builds all structural requests for a braceExpr.
// Returns:
//   - columnReqs: requests that modify section style (must be applied to sections)
//   - bulletReqs: checkbox/bullet requests (must be applied after text insertion)
//   - anchorReqs: bookmark/named range requests (must be applied to text ranges)
//   - chipReqs: smart chip requests (must be applied at indices)
func buildStructuralRequests(
	be *braceExpr,
	textStart, textEnd int64,
	sectionStart, sectionEnd int64,
) (columnReqs, bulletReqs, anchorReqs, chipReqs []*docs.Request) {
	if be == nil {
		return nil, nil, nil, nil
	}

	// Columns (section-level)
	if be.Cols > 0 {
		columnReqs = buildColumnsRequest(be, sectionStart, sectionEnd)
	}

	// Checkboxes (paragraph-level bullets)
	if be.Check != nil {
		bulletReqs = buildCheckboxRequests(be, textStart, textEnd)
	}

	// Bookmarks (text-level anchors)
	if be.Bookmark != "" {
		anchorReqs = buildBookmarkRequest(be, textStart, textEnd)
	}

	// Smart chips
	if be.URL != "" && strings.HasPrefix(be.URL, "chip://") {
		chipReqs = buildChipRequests(be, textStart)
	}

	return columnReqs, bulletReqs, anchorReqs, chipReqs
}

// parseDate parses a date string into components.
// Supports: YYYY-MM-DD, YYYY/MM/DD, MM-DD-YYYY, MM/DD/YYYY
func parseDate(dateStr string) (year, month, day int, ok bool) {
	// Try standard formats
	formats := []string{
		"2006-01-02",
		"2006/01/02",
		"01-02-2006",
		"01/02/2006",
		"January 2, 2006",
		"Jan 2, 2006",
	}

	for _, f := range formats {
		if t, err := time.Parse(f, dateStr); err == nil {
			return t.Year(), int(t.Month()), t.Day(), true
		}
	}

	return 0, 0, 0, false
}

// TODO: Implement full chart insertion in docs_sed_image.go using:
// InsertInlineSheetsChart (need to check if this request type exists)
// For now, chart chips are not supported via this path.
