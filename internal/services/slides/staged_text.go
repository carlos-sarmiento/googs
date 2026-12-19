package slides

import (
	"context"
	"errors"
	"io"
	"unicode/utf8"

	"github.com/carlos-sarmiento/googs/internal/core"
)

func (s *Service) stagedText(ctx context.Context, a core.Access, operation, id string, limit int64) (string, func(error) error, error) {
	if s.Transfers == nil {
		return "", nil, core.BeforeEffect(invalid("text staging is unavailable"))
	}

	meta, e := s.Transfers.Status(ctx, id, a)
	if e != nil {
		return "", nil, core.BeforeEffect(e)
	}

	if meta.Size > limit {
		return "", nil, core.BeforeEffect(invalid("staged text exceeds operation size limit"))
	}

	file, _, e := s.Transfers.OpenUpload(ctx, id, a, operation)
	if e != nil {
		return "", nil, core.BeforeEffect(e)
	}
	defer file.Close()

	data, e := io.ReadAll(io.LimitReader(file, limit+1))
	if e != nil || int64(len(data)) > limit || !utf8.Valid(data) {
		_ = s.Transfers.FinishUpload(ctx, id, a, false, true)
		return "", nil, core.BeforeEffect(invalid("staged text must be bounded UTF-8"))
	}
	finish := func(err error) error {
		var before *core.BeforeEffectError

		known := errors.As(err, &before)
		if err == nil || known {
			if e := s.Transfers.FinishUpload(ctx, id, a, err == nil, known); e != nil && err == nil {
				return wrapErr(e)
			}
		}

		return err
	}

	return string(data), finish, nil
}
