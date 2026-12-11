// Package refused is the account helper's Refused: a request it won't do, with a message
// for the person. Every layer returns it (the helper's operations, functions that run as a
// person, the libraries under them), and the helper's socket answers it as
// {"ok": false, "error": <message>}. It is a leaf package so that any package can return
// one without importing the helper.
package refused

import (
	"errors"
	"fmt"
)

// Error is a refusal; Msg goes back to the person as it is.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

// New is a refusal with this message.
func New(msg string) error { return &Error{msg} }

// Errorf is a refusal with a formatted message.
func Errorf(format string, a ...any) error { return &Error{fmt.Sprintf(format, a...)} }

// As returns the refusal err is (or wraps).
func As(err error) (*Error, bool) {
	var e *Error
	ok := errors.As(err, &e)
	return e, ok
}

// Is reports whether err is (or wraps) a refusal.
func Is(err error) bool {
	_, ok := As(err)
	return ok
}
