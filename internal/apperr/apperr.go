// Package apperr defines user-facing errors that carry an HTTP status.
package apperr

import (
	"errors"
	"fmt"
	"net/http"
)

// Error is an error that is safe to show to the user.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return e.Message }

func newf(status int, format string, args ...any) *Error {
	return &Error{Status: status, Message: fmt.Sprintf(format, args...)}
}

// BadRequest reports invalid input.
func BadRequest(format string, args ...any) error {
	return newf(http.StatusBadRequest, format, args...)
}

// Unauthorized reports a missing or invalid login.
func Unauthorized(format string, args ...any) error {
	return newf(http.StatusUnauthorized, format, args...)
}

// Forbidden reports insufficient permissions.
func Forbidden(format string, args ...any) error {
	return newf(http.StatusForbidden, format, args...)
}

// NotFound reports a missing resource.
func NotFound(format string, args ...any) error {
	return newf(http.StatusNotFound, format, args...)
}

// Conflict reports a state conflict (duplicates, wrong phase, ...).
func Conflict(format string, args ...any) error {
	return newf(http.StatusConflict, format, args...)
}

// As extracts an *Error from err.
func As(err error) (*Error, bool) {
	var e *Error
	ok := errors.As(err, &e)
	return e, ok
}
