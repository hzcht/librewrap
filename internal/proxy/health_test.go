package proxy

import (
	"net/http"
	"testing"
	"time"
)

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name  string
		value string
		want  time.Duration
	}{
		{"empty", "", 0},
		{"seconds", "3", 3 * time.Second},
		{"zero", "0", 0},
		{"negative", "-5", 0},
		{"garbage", "soon", 0},
		{"http date", now.Add(10 * time.Second).Format(http.TimeFormat), 10 * time.Second},
		{"past date", now.Add(-10 * time.Second).Format(http.TimeFormat), 0},
	}
	for _, tc := range cases {
		if got := parseRetryAfter(tc.value, now); got != tc.want {
			t.Fatalf("%s: parseRetryAfter(%q) = %v, want %v", tc.name, tc.value, got, tc.want)
		}
	}
}

func TestCandidateHealthBackoffAndHalfOpen(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	h := newCandidateHealth(time.Second, 5*time.Second)
	h.now = func() time.Time { return now }
	c := candidate{provider: "p", model: "m"}

	h.fail(c, http.StatusInternalServerError, "")
	if got := h.filter([]candidate{c}); got != nil {
		t.Fatalf("candidate must be cooling, got %v", got)
	}
	st := h.allCooling([]candidate{c})
	if st.saw429 || st.retryAfterSec != 1 {
		t.Fatalf("status after first failure = %+v", st)
	}
	now = now.Add(time.Second) // cooldown expired: half-open probe allowed
	if got := h.filter([]candidate{c}); len(got) != 1 {
		t.Fatalf("expired cooldown must allow candidate, got %v", got)
	}
	h.fail(c, http.StatusInternalServerError, "")
	st = h.allCooling([]candidate{c})
	if st.retryAfterSec != 2 {
		t.Fatalf("second consecutive failure delay = %d, want 2", st.retryAfterSec)
	}
	if got := h.backoffFrom(h.base, 10); got != 5*time.Second {
		t.Fatalf("backoff cap = %v, want 5s", got)
	}
	now = now.Add(2 * time.Second)
	h.succeed(c)
	if got := h.filter([]candidate{c}); len(got) != 1 {
		t.Fatalf("success must reset health, got %v", got)
	}
	if st := h.allCooling([]candidate{c}); st.retryAfterSec != 0 || st.saw429 {
		t.Fatalf("reset status = %+v", st)
	}
}

func TestCandidateHealthRetryAfterAndFilter(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	h := newCandidateHealth(time.Second, 5*time.Second)
	h.now = func() time.Time { return now }
	c1 := candidate{provider: "p1", model: "m1"}
	c2 := candidate{provider: "p2", model: "m2"}

	h.fail(c1, http.StatusTooManyRequests, "4")
	st := h.allCooling([]candidate{c1})
	if !st.saw429 || st.retryAfterSec != 4 {
		t.Fatalf("Retry-After cooldown = %+v", st)
	}
	if got := h.filter([]candidate{c1, c2}); len(got) != 1 || got[0] != c2 {
		t.Fatalf("filter must skip cooling c1 and keep c2: %v", got)
	}
	h.fail(c2, http.StatusInternalServerError, "")
	st = h.allCooling([]candidate{c1, c2})
	if !st.saw429 || st.retryAfterSec != 1 {
		t.Fatalf("all-cooling status = %+v", st)
	}
	if got := h.filter([]candidate{c1, c2}); got != nil {
		t.Fatalf("all cooling filter = %v, want nil", got)
	}

	h2 := newCandidateHealth(time.Second, 5*time.Second)
	h2.now = func() time.Time { return now }
	future := now.Add(10 * time.Second).Format(http.TimeFormat)
	h2.fail(c1, http.StatusTooManyRequests, future)
	if st := h2.allCooling([]candidate{c1}); st.retryAfterSec != 5 {
		t.Fatalf("HTTP-date Retry-After must be capped at max: %+v", st)
	}
}

func TestCandidateHealthSnapshot(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	h := newCandidateHealth(time.Second, 5*time.Second)
	h.now = func() time.Time { return now }
	c1 := candidate{provider: "p1", model: "m1"}
	c2 := candidate{provider: "p2", model: "m2"}
	h.fail(c2, http.StatusTooManyRequests, "4")
	h.fail(c1, http.StatusInternalServerError, "")
	snap := h.snapshot()
	if len(snap) != 2 || snap[0].Provider != "p1" || snap[1].Provider != "p2" {
		t.Fatalf("snapshot order = %+v", snap)
	}
	if !snap[0].Cooling || snap[0].RetryAfterSec != 1 || snap[0].Failures != 1 || snap[0].LastStatus != 500 {
		t.Fatalf("1s cooldown entry = %+v", snap[0])
	}
	if !snap[1].Cooling || snap[1].RetryAfterSec != 4 || snap[1].LastStatus != 429 {
		t.Fatalf("cooling entry = %+v", snap[1])
	}
	now = now.Add(time.Second)
	snap = h.snapshot()
	if snap[0].Cooling || snap[0].RetryAfterSec != 0 {
		t.Fatalf("expired entry = %+v", snap[0])
	}
	if !snap[1].Cooling || snap[1].RetryAfterSec != 3 {
		t.Fatalf("remaining cooldown = %+v", snap[1])
	}
	if got := (*candidateHealth)(nil).snapshot(); len(got) != 0 {
		t.Fatalf("nil snapshot = %+v", got)
	}
}

func TestCandidateHealthConstructorAndStatus(t *testing.T) {
	h := newCandidateHealth(0, 0)
	if h.base != defaultHealthBaseCooldown || h.max != defaultHealthMaxCooldown {
		t.Fatalf("default health = base %v max %v", h.base, h.max)
	}
	h = newCandidateHealth(10*time.Second, time.Second)
	if h.max != 10*time.Second {
		t.Fatalf("max must not be below base: %v", h.max)
	}
	if st := h.allCooling([]candidate{{provider: "p", model: "m"}}); st.retryAfterSec != 0 || st.saw429 {
		t.Fatalf("unknown candidate status = %+v", st)
	}
	if h.filter(nil) != nil {
		t.Fatal("empty filter must return nil")
	}
	for _, tc := range []struct {
		status int
		want   bool
	}{
		{http.StatusTooManyRequests, true},
		{http.StatusInternalServerError, true},
		{http.StatusServiceUnavailable, true},
		{http.StatusBadRequest, false},
		{http.StatusNotFound, false},
		{600, false},
	} {
		if got := isCooldownStatus(tc.status); got != tc.want {
			t.Fatalf("isCooldownStatus(%d) = %v, want %v", tc.status, got, tc.want)
		}
	}
}
