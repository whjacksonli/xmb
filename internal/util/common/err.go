// Package common provides common utility functions for error handling, formatting, and multi-error management.
package common

import (
	"errors"
	"fmt"
	"reflect"
	"runtime/debug"
	"strings"

	"github.com/whjacksonli/xmb/v2/internal/logger"
)

type PublicError struct {
	Public string
	Err    error
}

func (e *PublicError) Error() string {
	if e == nil {
		return ""
	}
	switch {
	case e.Public != "" && e.Err != nil:
		return e.Public + ": " + e.Err.Error()
	case e.Err != nil:
		return e.Err.Error()
	default:
		return e.Public
	}
}

func (e *PublicError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func WrapPublic(publicMsg string, err error) error {
	if err == nil {
		return nil
	}
	return &PublicError{
		Public: strings.TrimSpace(publicMsg),
		Err:    err,
	}
}

func WrapPublicf(err error, format string, a ...any) error {
	if err == nil {
		return nil
	}
	return WrapPublic(fmt.Sprintf(format, a...), err)
}

func WrapInternal(err error) error {
	if err == nil {
		return nil
	}
	return &PublicError{
		Public: "",
		Err:    err,
	}
}

func IsSensitiveErrorText(raw string) bool {
	if raw == "" {
		return false
	}
	lower := strings.ToLower(raw)
	for _, marker := range []string{
		"postgres://",
		"postgresql://",
		"mysql://",
		"password=",
		"sslmode=",
		"xmbt_",
		"bearer ",
		"authorization:",
		"token=",
		"secret=",
		"api_key=",
		"apikey=",
		"sqlite_",
		"sql logic error",
		"no such table:",
		"no such column:",
		"unique constraint failed:",
		"foreign key constraint failed",
		"syntax error at or near",
		"sqlstate",
		"pgconn",
		"pq:",
		"runtime/debug.",
		"runtime/panic.go",
		"panic:",
		"/etc/xmb",
		"/etc/x-ui",
		"/var/backups/xmb",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	if strings.Contains(lower, "goroutine ") && strings.Contains(lower, "[running]") {
		return true
	}
	if strings.Contains(raw, "\n\t") && strings.Contains(raw, ".go:") {
		return true
	}
	return false
}

func PublicMessage(err error) string {
	if err == nil {
		return ""
	}
	var pe *PublicError
	if errors.As(err, &pe) {
		if IsSensitiveErrorText(pe.Public) {
			return ""
		}
		return pe.Public
	}
	raw := err.Error()
	if IsSensitiveErrorText(raw) {
		return ""
	}
	return raw
}

func rootCauseType(err error) string {
	if err == nil {
		return "nil"
	}
	cur := err
	for range 16 {
		next := errors.Unwrap(cur)
		if next == nil {
			break
		}
		cur = next
	}
	t := reflect.TypeOf(cur)
	if t == nil {
		return "error"
	}
	return t.String()
}

func SafeLogSummary(err error) string {
	if err == nil {
		return "none"
	}
	causeType := rootCauseType(err)
	var pe *PublicError
	if errors.As(err, &pe) {
		if pe.Public != "" && !IsSensitiveErrorText(pe.Public) {
			return fmt.Sprintf("%s [cause_type=%s]", pe.Public, causeType)
		}
		return fmt.Sprintf("internal_error [cause_type=%s]", causeType)
	}
	raw := strings.TrimSpace(err.Error())
	if raw == "" || IsSensitiveErrorText(raw) {
		return fmt.Sprintf("redacted_error [cause_type=%s]", causeType)
	}
	return fmt.Sprintf("%s [type=%s]", raw, causeType)
}

func NewErrorf(format string, a ...any) error {
	msg := fmt.Sprintf(format, a...)
	return errors.New(msg)
}

func NewError(a ...any) error {
	msg := fmt.Sprintln(a...)
	return errors.New(msg)
}

func Recover(msg string) any {
	panicErr := recover()
	if panicErr != nil {
		if msg != "" {
			logger.Error(msg, "panic:", panicErr)
		}
	}
	return panicErr
}

func GoRecover(name string, fn func()) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				logger.Error("panic in goroutine", name, ":", r, "\n"+string(debug.Stack()))
			}
		}()
		fn()
	}()
}
