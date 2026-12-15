package utils

import (
	"errors"
	"fmt"
	"os"
)

var (
	// Error relayed when the error details are added inline. The GUI
	// API will strip this error as the details are included in the
	// response already.
	InlineError         = errors.New("InlineError")
	TimeoutError        = errors.New("Timeout")
	InvalidStatus       = errors.New("InvalidStatus")
	TypeError           = errors.New("TypeError")
	NotImplementedError = errors.New("Not implemented")
	InvalidConfigError  = errors.New("InvalidConfigError")
	NotFoundError       = Wrap(os.ErrNotExist, "NotFoundError")
	InvalidArgError     = errors.New("InvalidArgError")
	IOError             = errors.New("IOError")
	NoAccessToOrgError  = errors.New("No access to org")
	CancelledError      = errors.New("Cancelled")
	SecretsEnforced     = errors.New("Secrets are enforced - you must specify a secret name")
	PermissionDenied    = errors.New("PermissionDenied")
	EmbeddedConfigError = errors.New("EmbeddedConfigError")
	MemoryError         = errors.New("MemoryError")
	UnknownError        = errors.New("UnknownError")
	InvalidCertError    = errors.New("Invalid Client Certificate")

	// Not a real error, used to skip operations.
	SkipError = errors.New("Skip")
)

// This is a custom error type that wraps an inner error but does not
// propagate its output. It is similar to fmt.Errorf() except does not
// print the underlying error string.

// This is useful in order to hide the specific error message from the
// implementation but retain its type. For example, wrapping an
// os.ErrNotExist from the filesystem to represent a non-existent flow
// or hunt. Callers can then check for a standard error using
// errors.Is(err, os.ErrNotExist) but the actual error message is
// suppressed.
type Error struct {
	Inner  error
	Format string
	Args   []interface{}
}

func (self *Error) Error() string {
	return fmt.Sprintf(self.Format, self.Args...)
}

func (self *Error) Unwrap() error {
	return self.Inner
}

func Wrap(err error, format string, args ...interface{}) error {
	return &Error{
		Inner:  err,
		Format: format,
		Args:   args,
	}
}

// Format an error as a string.
func Errf(e error) interface{} {
	if e == nil {
		return nil
	}
	return e.Error()
}

func IsNotFound(err error) bool {
	return errors.Is(err, os.ErrNotExist)
}

// Turns a NotFoundError into nil - to be used when it is acceptable
// to encounter it.
func NotFoundIsOK(err error) error {
	if errors.Is(err, NotFoundError) {
		return nil
	}
	return err
}
