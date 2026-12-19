package gmail

import "fmt"

// wrapErr wraps a non-nil error from another package without changing its
// text, so errors.Is and errors.As keep working on the result.
func wrapErr(err error) error {
	if err == nil {
		return nil
	}

	return fmt.Errorf("%w", err)
}

// wrapResult passes a value through and wraps its error with wrapErr.
func wrapResult[T any](value T, err error) (T, error) {
	return value, wrapErr(err)
}

// formatFull is the Gmail API message format that includes the full payload.
const formatFull = "full"
