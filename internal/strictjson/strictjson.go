// Package strictjson rejects duplicate object keys at every nesting level.
package strictjson

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

var (
	errTrailingContent = errors.New("trailing JSON content")
	errDuplicateKey    = errors.New("duplicate or invalid JSON key")
	errInvalidDelim    = errors.New("invalid JSON delimiter")
)

// wrap returns err wrapped with %w so its text stays identical; nil stays nil.
func wrap(err error) error {
	if err == nil {
		return nil
	}

	return fmt.Errorf("%w", err)
}

func Decode(data []byte, dst any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()

	if err := walk(d); err != nil {
		return err
	}

	if _, err := d.Token(); err != io.EOF {
		return errTrailingContent
	}
	d = json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()

	return wrap(d.Decode(dst))
}

func walk(d *json.Decoder) error {
	t, err := d.Token()
	if err != nil {
		return wrap(err)
	}

	delim, ok := t.(json.Delim)
	if !ok {
		return nil
	}

	switch delim {
	case '{':
		seen := map[string]bool{}

		for d.More() {
			key, e := d.Token()
			if e != nil {
				return wrap(e)
			}

			s, ok := key.(string)
			if !ok || seen[s] {
				return errDuplicateKey
			}
			seen[s] = true

			if e = walk(d); e != nil {
				return e
			}
		}
	case '[':
		for d.More() {
			if walkErr := walk(d); walkErr != nil {
				return walkErr
			}
		}
	default:
		return errInvalidDelim
	}
	_, err = d.Token()

	return wrap(err)
}
