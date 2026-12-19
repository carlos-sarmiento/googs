package drive

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"

	"google.golang.org/api/drive/v3"

	"github.com/carlos-sarmiento/googs/internal/core"
)

func (s *Service) readRawFile(ctx context.Context, a core.Access, in GetInput) (map[string]json.RawMessage, error) {
	if e := in.Validate(); e != nil {
		return nil, e
	}

	client, e := s.Accounts.Client(a.Account, drive.DriveReadonlyScope)
	if e != nil {
		return nil, fmt.Errorf("%w", e)
	}

	base := s.Endpoint
	if base == "" {
		base = "https://www.googleapis.com/drive/v3/"
	}

	fields := in.Fields
	if fields == "" {
		fields = "*"
	}
	target := strings.TrimRight(base, "/") + "/files/" + url.PathEscape(in.FileID) + "?" + url.Values{"fields": {fields}, "supportsAllDrives": {"true"}}.Encode()

	req, e := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if e != nil {
		return nil, fmt.Errorf("%w", e)
	}

	resp, e := client.Do(req)
	if e != nil {
		return nil, fmt.Errorf("%w", e)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, core.E("provider_error", 502, "Google file metadata read failed")
	}

	data, e := io.ReadAll(io.LimitReader(resp.Body, (32<<20)+1))
	if e != nil {
		return nil, fmt.Errorf("%w", e)
	}

	if len(data) > 32<<20 {
		return nil, core.E("result_too_large", 413, "file metadata exceeds 32 MiB")
	}

	var out map[string]json.RawMessage
	if e = json.Unmarshal(data, &out); e != nil {
		return nil, fmt.Errorf("%w", e)
	}

	return out, nil
}

func (s *Service) Raw(ctx context.Context, a core.Access, in GetInput) (map[string]json.RawMessage, error) {
	out, e := s.readRawFile(ctx, a, in)
	if e != nil {
		return nil, e
	}
	// Provider byte-serving capabilities and inline thumbnail bytes never escape
	// the HTTP transfer contract, even under an explicit metadata projection.
	for _, key := range []string{"thumbnailLink", "webContentLink", "exportLinks"} {
		delete(out, key)
	}

	if in.Fields == "" {
		for _, key := range []string{"resourceKey", "properties", "appProperties"} {
			delete(out, key)
		}
	}

	if b := out["contentHints"]; len(b) > 0 && string(b) != "null" {
		var hints map[string]json.RawMessage
		if e = json.Unmarshal(b, &hints); e != nil {
			return nil, fmt.Errorf("%w", e)
		}

		if b = hints["thumbnail"]; len(b) > 0 && string(b) != "null" {
			var thumb map[string]json.RawMessage
			if e = json.Unmarshal(b, &thumb); e != nil {
				return nil, fmt.Errorf("%w", e)
			}

			delete(thumb, "image")

			hints["thumbnail"], e = json.Marshal(thumb)
			if e != nil {
				return nil, fmt.Errorf("%w", e)
			}
		}

		out["contentHints"], e = json.Marshal(hints)
		if e != nil {
			return nil, fmt.Errorf("%w", e)
		}
	}

	return out, nil
}

// Preserve provider-present zero/null metadata while tolerating newly added
// response fields the pinned Google SDK does not yet know (raw retains those).
func preserveResponseFields(target any, data []byte) {
	var walk func(reflect.Value, json.RawMessage)
	walk = func(v reflect.Value, raw json.RawMessage) {
		if v.Kind() == reflect.Pointer {
			if v.IsNil() {
				return
			}
			v = v.Elem()
		}

		switch v.Kind() {
		case reflect.Struct:
			var fields map[string]json.RawMessage
			if json.Unmarshal(raw, &fields) != nil {
				return
			}
			var force, null []string

			typ := v.Type()
			for i := 0; i < v.NumField(); i++ {
				f := typ.Field(i)

				key := strings.Split(f.Tag.Get("json"), ",")[0]
				if key == "" || key == "-" {
					continue
				}

				value, ok := fields[key]
				if !ok {
					continue
				}

				if string(value) == "null" {
					null = append(null, f.Name)
				} else {
					force = append(force, f.Name)

					walk(v.Field(i), value)
				}
			}

			if f := v.FieldByName("ForceSendFields"); f.IsValid() && f.CanSet() {
				f.Set(reflect.ValueOf(force))
			}

			if f := v.FieldByName("NullFields"); f.IsValid() && f.CanSet() {
				f.Set(reflect.ValueOf(null))
			}
		case reflect.Slice:
			var items []json.RawMessage
			if json.Unmarshal(raw, &items) != nil {
				return
			}

			for i := 0; i < v.Len() && i < len(items); i++ {
				walk(v.Index(i), items[i])
			}
		}
	}
	walk(reflect.ValueOf(target), data)
}
