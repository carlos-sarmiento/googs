package sheets

import (
	"context"
	"encoding/csv"
	"io"
	"strings"

	"github.com/carlos-sarmiento/googs/internal/core"
)

// readInput accepts only owned staged handles. JSON input is bounded separately
// from binary transfers and never interpreted as a server filesystem path.
func (s *Service) readInput(ctx context.Context, a core.Access, id, operation string) (string, error) {
	if s.Transfers == nil {
		return "", invalid("input staging is unavailable")
	}

	f, _, e := s.Transfers.OpenUpload(ctx, id, a, operation)
	if e != nil {
		return "", wrapErr(e)
	}
	defer f.Close()

	b, e := io.ReadAll(io.LimitReader(f, 8<<20+1))
	if e == nil && len(b) > 8<<20 {
		e = invalid("staged JSON exceeds 8 MiB")
	}

	if e != nil {
		_ = s.Transfers.FinishUpload(ctx, id, a, false, true)
		return "", e
	}

	return string(b), nil
}

func parseTextValues(text, format string) ([][]any, error) {
	r := csv.NewReader(strings.NewReader(text))
	if format == "tsv" {
		r.Comma = '\t'
	}
	r.FieldsPerRecord = -1

	records, e := r.ReadAll()
	if e != nil {
		return nil, invalid("invalid staged delimited text")
	}

	rows := make([][]any, len(records))
	for i, row := range records {
		rows[i] = make([]any, len(row))
		for j, value := range row {
			rows[i][j] = value
		}
	}

	return rows, nil
}
