package proxy

import (
	"regexp"
	"strings"
)

var redactPatterns = []struct {
	re   *regexp.Regexp
	repl string
}{
	{
		re:   regexp.MustCompile(`(?i)(authorization["']?\s*[:=]\s*["']?\s*bearer\s+)[A-Za-z0-9._~+/=-]+`),
		repl: `${1}[REDACTED]`,
	},
	{
		re:   regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9._~+/=-]{8,}`),
		repl: `${1}[REDACTED]`,
	},
	{
		re:   regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{8,}`),
		repl: `[REDACTED]`,
	},
	{
		re:   regexp.MustCompile(`(?i)("(?:api[_-]?key|apikey|x-api-key|authorization|access_token|refresh_token|secret)"\s*:\s*")[^"]*(")`),
		repl: `${1}[REDACTED]${2}`,
	},
	{
		re:   regexp.MustCompile(`(?i)((?:api[_-]?key|apikey|x-api-key|authorization|access_token|refresh_token|secret)\s*[:=]\s*)([^\s"',;}\]]+)`),
		repl: `${1}[REDACTED]`,
	},
}

// redactErrorBody scrubs credential-looking values from upstream error bodies
// before they are relayed to the client. Success bodies are never passed here.
func redactErrorBody(body []byte, secrets ...string) []byte {
	if len(body) == 0 {
		return body
	}
	original := string(body)
	text := original
	for _, secret := range secrets {
		if len(secret) < 4 {
			continue
		}
		text = strings.ReplaceAll(text, secret, "[REDACTED]")
	}
	for _, p := range redactPatterns {
		text = p.re.ReplaceAllString(text, p.repl)
	}
	if text == original {
		return body
	}
	return []byte(text)
}
