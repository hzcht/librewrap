package proxy

import (
	"testing"
	"time"
)

func FuzzQuotaParsing(f *testing.F) {
	seeds := []string{
		`{"error":{"message":"free_tier_limit_reached; reset in 3600 seconds"}}`,
		`{"error":{"code":"insufficient_credits","message":"Add credits"}}`,
		`{"error":{"metadata":{"headers":{"X-RateLimit-Reset":"1767000000"}}}}`,
		`{"reset_at":"2026-12-29T12:00:00Z"}`,
		`not json`,
		``,
	}
	for _, s := range seeds {
		f.Add([]byte(s), "60")
	}
	f.Fuzz(func(t *testing.T, body []byte, retryAfter string) {
		now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
		if d := extractQuotaReset(body, retryAfter, now); d < 0 {
			t.Fatalf("negative reset delay %v for body=%q retry=%q", d, body, retryAfter)
		}
		if d := quotaDurationFromText(string(body), now); d < 0 {
			t.Fatalf("negative text delay %v for %q", d, body)
		}
		if d := parseRetryAfter(retryAfter, now); d < 0 {
			t.Fatalf("negative Retry-After delay %v for %q", d, retryAfter)
		}
		if d := parseResetValue(retryAfter, now); d < 0 {
			t.Fatalf("negative reset value delay %v for %q", d, retryAfter)
		}
	})
}
