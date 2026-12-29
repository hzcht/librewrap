package jsonc

import (
	"encoding/json"
	"testing"
)

func FuzzParseAndStrip(f *testing.F) {
	seeds := []string{
		`{"a": 1, // c`,
		"{\n // comment\n \"providers\": {\"x\": 1,},\n}",
		`{"a": "// not comment", "b": [1,2,],}`,
		`{"broken": `,
		`[]`,
		`{`,
	}
	for _, s := range seeds {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = Parse(data)
		stripped := Strip(data)
		var v any
		if err := json.Unmarshal(stripped, &v); err == nil {
			if _, err := Parse(data); err != nil {
				t.Fatalf("Strip produced valid JSON but Parse rejected input %q: %v", data, err)
			}
		}
	})
}
