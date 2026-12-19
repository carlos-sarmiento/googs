package registry

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/carlos-sarmiento/googs/internal/strictjson"
)

var errUnknownSDKField = errors.New("unknown or incorrectly cased Google SDK field")

// DecodeProviderJSON strictly decodes staged/literal JSON and preserves every
// explicitly present Google SDK field for its next provider serialization.
func DecodeProviderJSON(data []byte, out any) error {
	if err := validateSDKKeys(reflect.TypeOf(out), data); err != nil {
		return err
	}

	if err := strictjson.Decode(data, out); err != nil {
		return fmt.Errorf("%w", err)
	}

	preserveSDKPresence(reflect.ValueOf(out), data)

	return nil
}

// validateSDKKeys refuses case-insensitive aliases accepted by encoding/json:
// they cannot be represented faithfully by the SDK presence controls. Maps and
// custom JSON value types retain their own wire semantics.
func validateSDKKeys(t reflect.Type, raw json.RawMessage) error {
	if t == nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil
	}

	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}

	if t.Kind() == reflect.Interface {
		return nil
	}

	if reflect.PointerTo(t).Implements(reflect.TypeFor[json.Unmarshaler]()) {
		return nil
	}

	switch t.Kind() {
	case reflect.Struct:
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return fmt.Errorf("%w", err)
		}
		sdk := strings.HasPrefix(t.PkgPath(), "google.golang.org/api/")
		types := map[string]reflect.Type{}
		var collect func(reflect.Type)
		collect = func(st reflect.Type) {
			for i := 0; i < st.NumField(); i++ {
				sf := st.Field(i)
				if sf.PkgPath != "" {
					continue
				}

				tag := strings.Split(sf.Tag.Get("json"), ",")[0]
				if tag == "-" {
					continue
				}

				ft := sf.Type
				if sf.Anonymous && tag == "" {
					for ft.Kind() == reflect.Pointer {
						ft = ft.Elem()
					}

					if ft.Kind() == reflect.Struct {
						collect(ft)
						continue
					}
				}

				if tag == "" {
					tag = sf.Name
				}
				types[tag] = sf.Type
			}
		}
		collect(t)

		for key, value := range fields {
			ft, ok := types[key]
			if !ok && sdk {
				return fmt.Errorf("%w %q in %s", errUnknownSDKField, key, t)
			}

			if !ok {
				for name, candidate := range types {
					if strings.EqualFold(name, key) {
						ft, ok = candidate, true
						break
					}
				}
			}

			if ok {
				if err := validateSDKKeys(ft, value); err != nil {
					return err
				}
			}
		}
	case reflect.Map:
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return fmt.Errorf("%w", err)
		}

		for _, value := range fields {
			if err := validateSDKKeys(t.Elem(), value); err != nil {
				return err
			}
		}
	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() == reflect.Uint8 {
			return nil
		}

		var values []json.RawMessage
		if err := json.Unmarshal(raw, &values); err != nil {
			return fmt.Errorf("%w", err)
		}

		for _, value := range values {
			if err := validateSDKKeys(t.Elem(), value); err != nil {
				return err
			}
		}
	}

	return nil
}

// preserveSDKPresence reconstructs the Google SDK's marshaling controls from
// explicit JSON presence. Otherwise encoding/json accepts false, zero and empty
// values, but the SDK silently omits them when serializing the provider request.
// Only SDK structs are annotated; ordinary application structs retain their
// existing semantics. Transport internals remain inaccessible through JSON.
func preserveSDKPresence(v reflect.Value, raw json.RawMessage) {
	for v.IsValid() && (v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface) {
		if v.IsNil() {
			return
		}
		v = v.Elem()
	}

	if !v.IsValid() {
		return
	}

	switch v.Kind() {
	case reflect.Struct:
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) != nil {
			return
		}

		sdk := strings.HasPrefix(v.Type().PkgPath(), "google.golang.org/api/")
		for i := 0; i < v.NumField(); i++ {
			sf := v.Type().Field(i)
			field := v.Field(i)

			if sf.PkgPath != "" {
				continue
			}

			tag := strings.Split(sf.Tag.Get("json"), ",")[0]
			if tag == "-" {
				continue
			}

			if sf.Anonymous && tag == "" {
				preserveSDKPresence(field, raw)
				continue
			}

			if tag == "" {
				tag = sf.Name
			}

			value, present := fields[tag]
			if !present {
				continue
			}

			if sdk {
				control := "ForceSendFields"
				if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
					control = "NullFields"
				}

				f := v.FieldByName(control)
				if f.IsValid() && f.CanSet() && f.Type() == reflect.TypeFor[[]string]() {
					found := false

					for j := 0; j < f.Len(); j++ {
						if f.Index(j).String() == sf.Name {
							found = true
							break
						}
					}

					if !found {
						f.Set(reflect.Append(f, reflect.ValueOf(sf.Name)))
					}
				}
			}

			preserveSDKPresence(field, value)
		}
	case reflect.Slice, reflect.Array:
		var values []json.RawMessage
		if json.Unmarshal(raw, &values) != nil {
			return
		}

		for i, value := range values {
			if i < v.Len() {
				preserveSDKPresence(v.Index(i), value)
			}
		}
	case reflect.Map:
		if v.Type().Key().Kind() != reflect.String || v.IsNil() {
			return
		}

		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) != nil {
			return
		}

		for key, value := range fields {
			k := reflect.ValueOf(key).Convert(v.Type().Key())

			item := v.MapIndex(k)
			if !item.IsValid() {
				continue
			}
			itemCopy := reflect.New(item.Type()).Elem()
			itemCopy.Set(item)
			preserveSDKPresence(itemCopy, value)
			v.SetMapIndex(k, itemCopy)
		}
	}
}
