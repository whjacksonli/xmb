package common

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

type customSentinelErr struct {
	code int
}

func (e *customSentinelErr) Error() string {
	return fmt.Sprintf("sentinel-%d", e.code)
}

func TestPublicErrorPreservesErrorChainAndRedactsInternalDetails(t *testing.T) {
	baseErr := &customSentinelErr{code: 42}
	sqlErr := fmt.Errorf("query failed: %w: SQLITE_ERROR: no such table: internal_items", baseErr)

	t.Run("WrapPublic preserves errors.Is and errors.As while exposing only public text", func(t *testing.T) {
		wrapped := WrapPublic("数据库查询失败", sqlErr)
		if !errors.Is(wrapped, baseErr) {
			t.Fatalf("errors.Is failed on wrapped PublicError")
		}
		var target *customSentinelErr
		if !errors.As(wrapped, &target) || target.code != 42 {
			t.Fatalf("errors.As failed on wrapped PublicError")
		}
		if got := PublicMessage(wrapped); got != "数据库查询失败" {
			t.Fatalf("PublicMessage(wrapped) = %q, want %q", got, "数据库查询失败")
		}
		logSummary := SafeLogSummary(wrapped)
		if strings.Contains(logSummary, "SQLITE_ERROR") || strings.Contains(logSummary, "internal_items") {
			t.Fatalf("SafeLogSummary leaked internal SQL detail: %q", logSummary)
		}
		if !strings.Contains(logSummary, "cause_type=*common.customSentinelErr") {
			t.Fatalf("SafeLogSummary missing root cause type: %q", logSummary)
		}
	})

	t.Run("WrapInternal hides underlying detail from PublicMessage and SafeLogSummary while preserving chain", func(t *testing.T) {
		wrapped := WrapInternal(baseErr)
		if !errors.Is(wrapped, baseErr) {
			t.Fatalf("errors.Is failed on WrapInternal")
		}
		if got := PublicMessage(wrapped); got != "" {
			t.Fatalf("PublicMessage(WrapInternal) = %q, want empty string", got)
		}
		logSummary := SafeLogSummary(wrapped)
		if strings.Contains(logSummary, "sentinel-42") {
			t.Fatalf("SafeLogSummary leaked internal error string: %q", logSummary)
		}
		if !strings.Contains(logSummary, "cause_type=*common.customSentinelErr") {
			t.Fatalf("SafeLogSummary missing cause_type: %q", logSummary)
		}
	})

	t.Run("WrapPublic and WrapInternal return nil for nil error", func(t *testing.T) {
		if WrapPublic("msg", nil) != nil || WrapPublicf(nil, "msg %d", 1) != nil || WrapInternal(nil) != nil {
			t.Fatal("expected nil error wrappers to return nil")
		}
	})

	t.Run("PublicMessage and SafeLogSummary redact SQL DSN tokens and stack traces", func(t *testing.T) {
		cases := []struct {
			name      string
			err       error
			want      string
			forbidden string
		}{
			{
				name: "safe validation message preserved",
				err:  NewError("端口已被占用"),
				want: "端口已被占用\n",
			},
			{
				name:      "postgres DSN redacted",
				err:       errors.New("dial postgres://dbuser:RedactedExampleCred@10.0.0.5:5432/xui?sslmode=disable failed"),
				want:      "",
				forbidden: "RedactedExampleCred",
			},
			{
				name:      "agent token redacted",
				err:       errors.New("handshake rejected for xmbt_SensitiveMarker99"),
				want:      "",
				forbidden: "SensitiveMarker99",
			},
			{
				name:      "sqlite schema error redacted",
				err:       errors.New("no such column: nodes.internal_col"),
				want:      "",
				forbidden: "internal_col",
			},
			{
				name:      "goroutine stack trace redacted",
				err:       errors.New("unexpected fault\ngoroutine 18 [running]:\nmain.handle()\n\t/srv/xmb/main.go:99 +0x44"),
				want:      "",
				forbidden: "main.go:99",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if got := PublicMessage(tc.err); got != tc.want {
					t.Fatalf("PublicMessage mismatch: got %q, want %q", got, tc.want)
				}
				if tc.forbidden != "" && strings.Contains(SafeLogSummary(tc.err), tc.forbidden) {
					t.Fatalf("SafeLogSummary leaked forbidden marker %q", tc.forbidden)
				}
			})
		}
	})

	t.Run("Combine preserves multi-error chain for errors.Is and errors.As", func(t *testing.T) {
		other := errors.New("first failure")
		combined := Combine(other, baseErr)
		if !errors.Is(combined, other) || !errors.Is(combined, baseErr) {
			t.Fatalf("Combine lost errors.Is chain")
		}
		var target *customSentinelErr
		if !errors.As(combined, &target) || target.code != 42 {
			t.Fatalf("Combine lost errors.As chain")
		}
	})
}
