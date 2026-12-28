package envfile

import (
	"fmt"
	"os"
	"regexp"
	"strings"
)

var keyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type entry struct {
	key string
	val string
}

// Load reads KEY=VALUE lines into the process environment. Existing non-empty
// variables win. Values are never included in errors.
func Load(path string) error {
	entries, err := parse(path)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if existing, exists := os.LookupEnv(e.key); exists && existing != "" {
			continue
		}
		if err := os.Setenv(e.key, e.val); err != nil {
			return fmt.Errorf("env file %q: setenv %s: %w", path, e.key, err)
		}
	}
	return nil
}

// ReadMap parses KEY=VALUE lines without modifying the process environment.
// It is used by config hot reload and read-only diagnostics.
func ReadMap(path string) (map[string]string, error) {
	entries, err := parse(path)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(entries))
	for _, e := range entries {
		out[e.key] = e.val
	}
	return out, nil
}

func parse(path string) ([]entry, error) {
	// #nosec G304 -- path is a local CLI argument, not untrusted network input.
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read env file %q: %w", path, err)
	}
	var out []entry
	for i, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("env file %q line %d: expected KEY=VALUE", path, i+1)
		}
		key = strings.TrimSpace(key)
		if !keyPattern.MatchString(key) {
			return nil, fmt.Errorf("env file %q line %d: invalid variable name", path, i+1)
		}
		val = strings.TrimSpace(val)
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		if len(val) == 0 {
			continue
		}
		out = append(out, entry{key: key, val: val})
	}
	return out, nil
}
