package proxy

import (
	"net/http"
	"strings"
)

// routeFilter carries per-request routing metadata parsed from X-Librewrap-*
// headers. It never rewrites prompt content and does not persist.
type routeFilter struct {
	only         map[string]bool
	exclude      map[string]bool
	fallbackNone bool
}

func parseRouteHeaders(r *http.Request) routeFilter {
	if r == nil {
		return routeFilter{}
	}
	return routeFilter{
		only:         parseProviderSet(r.Header.Get("X-Librewrap-Only-Providers")),
		exclude:      parseProviderSet(r.Header.Get("X-Librewrap-Exclude-Providers")),
		fallbackNone: strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Librewrap-Fallback")), "none"),
	}
}

func parseProviderSet(raw string) map[string]bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	out := make(map[string]bool)
	for _, part := range strings.Split(raw, ",") {
		name := strings.TrimSpace(part)
		if name != "" {
			out[name] = true
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (f routeFilter) empty() bool {
	return len(f.only) == 0 && len(f.exclude) == 0
}

func (f routeFilter) allows(provider string) bool {
	if len(f.only) > 0 && !f.only[provider] {
		return false
	}
	if f.exclude[provider] {
		return false
	}
	return true
}

func filterCandidatesByProvider(cands []candidate, f routeFilter) []candidate {
	if f.empty() {
		return cands
	}
	out := make([]candidate, 0, len(cands))
	for _, c := range cands {
		if f.allows(c.provider) {
			out = append(out, c)
		}
	}
	return out
}
