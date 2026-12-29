// Package jsonc provides minimal JSON-with-comments helpers used to inspect and
// edit OpenCode configuration without discarding user comments or formatting.
package jsonc

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Strip removes // and /* */ comments and trailing commas outside strings.
func Strip(data []byte) []byte {
	var b strings.Builder
	b.Grow(len(data))
	inStr, esc := false, false
	for i := 0; i < len(data); i++ {
		c := data[i]
		if inStr {
			b.WriteByte(c)
			switch {
			case esc:
				esc = false
			case c == '\\':
				esc = true
			case c == '"':
				inStr = false
			}
			continue
		}
		if c == '"' {
			inStr = true
			b.WriteByte(c)
			continue
		}
		if c == '/' && i+1 < len(data) && data[i+1] == '/' {
			i += 2
			for i < len(data) && data[i] != '\n' {
				i++
			}
			if i < len(data) {
				b.WriteByte(data[i])
			}
			continue
		}
		if c == '/' && i+1 < len(data) && data[i+1] == '*' {
			i += 2
			for i+1 < len(data) && (data[i] != '*' || data[i+1] != '/') {
				i++
			}
			i++
			continue
		}
		if c == ',' {
			j := i + 1
			for j < len(data) && (data[j] == ' ' || data[j] == '\t' || data[j] == '\n' || data[j] == '\r') {
				j++
			}
			if j < len(data) && (data[j] == '}' || data[j] == ']') {
				continue
			}
		}
		b.WriteByte(c)
	}
	return []byte(b.String())
}

// Value is a parsed JSONC value with byte offsets into the original document.
type Value struct {
	Start, End int
	Kind       byte // '{', '[', '"' or 'p' for primitive
	Members    []Member
}

// Member is one object key/value pair.
type Member struct {
	Key              string
	KeyStart, KeyEnd int
	Value            *Value
}

// Member returns the first object member with the given key, or nil.
func (v *Value) Member(key string) *Member {
	if v == nil || v.Kind != '{' {
		return nil
	}
	for i := range v.Members {
		if v.Members[i].Key == key {
			return &v.Members[i]
		}
	}
	return nil
}

// Parse parses a JSONC value (comments and trailing commas allowed) and keeps
// byte offsets for targeted edits. Syntax is validated again with encoding/json
// by callers after edits.
func Parse(data []byte) (*Value, error) {
	p := &parser{data: data}
	v, err := p.value()
	if err != nil {
		return nil, err
	}
	if err := p.skip(); err != nil {
		return nil, err
	}
	if p.pos != len(p.data) {
		return nil, fmt.Errorf("jsonc: unexpected trailing data at byte %d", p.pos)
	}
	return v, nil
}

type parser struct {
	data []byte
	pos  int
}

func (p *parser) skip() error {
	for p.pos < len(p.data) {
		c := p.data[p.pos]
		switch c {
		case ' ', '\t', '\n', '\r':
			p.pos++
		case '/':
			if p.pos+1 >= len(p.data) {
				return fmt.Errorf("jsonc: unexpected slash at byte %d", p.pos)
			}
			switch p.data[p.pos+1] {
			case '/':
				p.pos += 2
				for p.pos < len(p.data) && p.data[p.pos] != '\n' {
					p.pos++
				}
			case '*':
				p.pos += 2
				for p.pos+1 < len(p.data) && (p.data[p.pos] != '*' || p.data[p.pos+1] != '/') {
					p.pos++
				}
				if p.pos+1 >= len(p.data) {
					return fmt.Errorf("jsonc: unterminated block comment")
				}
				p.pos += 2
			default:
				return fmt.Errorf("jsonc: unexpected slash at byte %d", p.pos)
			}
		default:
			return nil
		}
	}
	return nil
}

func (p *parser) value() (*Value, error) {
	if err := p.skip(); err != nil {
		return nil, err
	}
	if p.pos >= len(p.data) {
		return nil, fmt.Errorf("jsonc: unexpected end of input")
	}
	start := p.pos
	switch p.data[p.pos] {
	case '{':
		return p.object(start)
	case '[':
		return p.array(start)
	case '"':
		end, err := p.scanString()
		if err != nil {
			return nil, err
		}
		return &Value{Start: start, End: end, Kind: '"'}, nil
	default:
		for p.pos < len(p.data) {
			c := p.data[p.pos]
			if c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == ',' || c == '}' || c == ']' || c == '/' {
				break
			}
			p.pos++
		}
		if p.pos == start {
			return nil, fmt.Errorf("jsonc: invalid value at byte %d", start)
		}
		return &Value{Start: start, End: p.pos, Kind: 'p'}, nil
	}
}

func (p *parser) object(start int) (*Value, error) {
	p.pos++ // {
	v := &Value{Start: start, Kind: '{'}
	for {
		if err := p.skip(); err != nil {
			return nil, err
		}
		if p.pos >= len(p.data) {
			return nil, fmt.Errorf("jsonc: unterminated object at byte %d", start)
		}
		if p.data[p.pos] == '}' {
			p.pos++
			v.End = p.pos
			return v, nil
		}
		if p.data[p.pos] != '"' {
			return nil, fmt.Errorf("jsonc: expected object key at byte %d", p.pos)
		}
		keyStart := p.pos
		keyEnd, err := p.scanString()
		if err != nil {
			return nil, err
		}
		var key string
		if err := json.Unmarshal(p.data[keyStart:keyEnd], &key); err != nil {
			return nil, fmt.Errorf("jsonc: invalid object key at byte %d: %w", keyStart, err)
		}
		if err := p.skip(); err != nil {
			return nil, err
		}
		if p.pos >= len(p.data) || p.data[p.pos] != ':' {
			return nil, fmt.Errorf("jsonc: expected ':' after key %q at byte %d", key, p.pos)
		}
		p.pos++
		val, err := p.value()
		if err != nil {
			return nil, err
		}
		v.Members = append(v.Members, Member{Key: key, KeyStart: keyStart, KeyEnd: keyEnd, Value: val})
		if err := p.skip(); err != nil {
			return nil, err
		}
		if p.pos >= len(p.data) {
			return nil, fmt.Errorf("jsonc: unterminated object at byte %d", start)
		}
		switch p.data[p.pos] {
		case ',':
			p.pos++
		case '}':
			p.pos++
			v.End = p.pos
			return v, nil
		default:
			return nil, fmt.Errorf("jsonc: expected ',' or '}' at byte %d", p.pos)
		}
	}
}

func (p *parser) array(start int) (*Value, error) {
	p.pos++ // [
	v := &Value{Start: start, Kind: '['}
	for {
		if err := p.skip(); err != nil {
			return nil, err
		}
		if p.pos >= len(p.data) {
			return nil, fmt.Errorf("jsonc: unterminated array at byte %d", start)
		}
		if p.data[p.pos] == ']' {
			p.pos++
			v.End = p.pos
			return v, nil
		}
		if _, err := p.value(); err != nil {
			return nil, err
		}
		if err := p.skip(); err != nil {
			return nil, err
		}
		if p.pos >= len(p.data) {
			return nil, fmt.Errorf("jsonc: unterminated array at byte %d", start)
		}
		switch p.data[p.pos] {
		case ',':
			p.pos++
		case ']':
			p.pos++
			v.End = p.pos
			return v, nil
		default:
			return nil, fmt.Errorf("jsonc: expected ',' or ']' at byte %d", p.pos)
		}
	}
}

func (p *parser) scanString() (int, error) {
	start := p.pos
	p.pos++ // opening quote
	for p.pos < len(p.data) {
		switch p.data[p.pos] {
		case '\\':
			p.pos += 2
		case '"':
			p.pos++
			if _, err := decodeString(p.data[start:p.pos]); err != nil {
				return 0, fmt.Errorf("jsonc: invalid string at byte %d: %w", start, err)
			}
			return p.pos, nil
		default:
			p.pos++
		}
	}
	return 0, fmt.Errorf("jsonc: unterminated string at byte %d", start)
}

func decodeString(raw []byte) (string, error) {
	var out string
	err := json.Unmarshal(raw, &out)
	return out, err
}
