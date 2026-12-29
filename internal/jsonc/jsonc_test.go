package jsonc

import (
	"strings"
	"testing"
)

func TestStripCommentsAndTrailingCommas(t *testing.T) {
	raw := `{
  // line comment
  "a": "keep // inside string", /* block */
  "b": [1, 2,],
}`
	got := string(Strip([]byte(raw)))
	if strings.Contains(got, "line comment") || strings.Contains(got, "block") {
		t.Fatalf("comments kept: %s", got)
	}
	if !strings.Contains(got, `"a": "keep // inside string"`) {
		t.Fatalf("string content changed: %s", got)
	}
	if strings.Contains(got, ",]") || strings.Contains(got, ",}") {
		t.Fatalf("trailing commas kept: %s", got)
	}
}

func TestParseOffsetsAndMembers(t *testing.T) {
	raw := []byte(`{
  // comment
  "a": {"x": 1,},
  "b": [true, null,],
}`)
	root, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if root.Kind != '{' || len(root.Members) != 2 || root.Member("missing") != nil {
		t.Fatalf("root = %+v", root)
	}
	a := root.Member("a")
	if a == nil || a.Value.Kind != '{' || a.Value.Member("x") == nil || a.Value.Member("x").Value.Kind != 'p' {
		t.Fatalf("a member = %+v", a)
	}
	if b := root.Member("b"); b == nil || b.Value.Kind != '[' {
		t.Fatalf("b member = %+v", b)
	}
	if _, err := Parse([]byte(`{"a": 1} trailing`)); err == nil {
		t.Fatal("trailing data must fail")
	}
	if _, err := Parse([]byte(`{"a": /* open`)); err == nil {
		t.Fatal("unterminated comment must fail")
	}
	if _, err := Parse([]byte(`{"a" 1}`)); err == nil {
		t.Fatal("missing colon must fail")
	}
	if _, err := Parse([]byte(`{"a": "bad\`)); err == nil {
		t.Fatal("unterminated string must fail")
	}
}
