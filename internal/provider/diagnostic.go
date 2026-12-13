package provider

import (
	"context"
	"errors"
)

var (
	errRequest  = errors.New("invalid secret provider request")
	errProcess  = errors.New("secret provider unavailable")
	errResponse = errors.New("invalid secret provider response")
)

type codeError string

func (c codeError) Error() string { return "secret provider: " + string(c) }

func ValidCode(c string) bool {
	switch c {
	case "not_found", "denied", "unavailable", "unsupported", "invalid":
		return true
	}
	return false
}

// Outcome is the fixed vocabulary used by the conformance suite. A process
// failure cannot satisfy an expected protocol error.
func Outcome(err error) string {
	var code codeError
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, errResponse):
		return "invalid_response"
	case errors.As(err, &code) && ValidCode(string(code)):
		return string(code)
	}
	return "provider failure"
}

// Diagnostic returns a public issue message, even if a wrapper contains
// private selectors, paths or credentials. Never render the wrapper itself.
func Diagnostic(err error) string {
	var code codeError
	if errors.As(err, &code) && ValidCode(string(code)) {
		return code.Error()
	}
	for _, known := range []error{errRequest, errProcess, errResponse, context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	return "cannot acquire requested bindings"
}
