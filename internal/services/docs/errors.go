package docs

import "fmt"

// wrapErr wraps a non-nil error with %w so its Error() text and errors.Is/As
// behaviour stay identical to the original. A nil error stays nil.
func wrapErr(err error) error {
	if err == nil {
		return nil
	}

	return fmt.Errorf("%w", err)
}

// wrapResult passes a value through and wraps its error with wrapErr.
func wrapResult[T any](v T, err error) (T, error) {
	return v, wrapErr(err)
}
