package connector

import "errors"

// permanentError marks a delivery failure that retrying cannot fix.
type permanentError struct{ err error }

func (e *permanentError) Error() string { return e.err.Error() }
func (e *permanentError) Unwrap() error { return e.err }

// Permanent marks err as a permanent rejection that the same delivery would
// receive again, such as a message the service considers invalid or a chat
// that no longer exists. The host records the reason and stops retrying; any
// other Deliver error is retried.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return &permanentError{err: err}
}

// IsPermanent reports whether err was marked with Permanent. A joined error is
// permanent only when every error in it is.
func IsPermanent(err error) bool {
	if err == nil {
		return false
	}
	var perm *permanentError
	if errors.As(err, &perm) {
		if joined, ok := err.(interface{ Unwrap() []error }); ok {
			for _, e := range joined.Unwrap() {
				if !IsPermanent(e) {
					return false
				}
			}
		}
		return true
	}
	return false
}
