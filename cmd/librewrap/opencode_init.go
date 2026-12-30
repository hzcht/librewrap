package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hzcht/librewrap/internal/config"
	"github.com/hzcht/librewrap/internal/jsonc"
)

// runInitOpencode merges providers.librewrap (and a librewrap default model if
// needed) into the OpenCode config, preserving JSONC comments and unrelated keys.
func runInitOpencode(w io.Writer, cfg *config.Config, explicitPath string, dryRun bool) error {
	path, err := resolveInitOpencodePath(explicitPath)
	if err != nil {
		return err
	}
	diskData, readErr := os.ReadFile(path) // #nosec G304 -- operator-selected OpenCode config path.
	existed := readErr == nil
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return fmt.Errorf("read opencode config: %w", readErr)
	}
	input := diskData
	if !existed || len(bytes.TrimSpace(input)) == 0 {
		input = []byte("{}\n")
	}
	merged, defaultModel, err := mergeOpencodeConfig(input, cfg)
	if err != nil {
		return err
	}
	if dryRun {
		if _, err := w.Write(merged); err != nil {
			return fmt.Errorf("write merged opencode config: %w", err)
		}
		return nil
	}
	if existed && bytes.Equal(input, merged) {
		_, err := fmt.Fprintf(w, "unchanged %s (default model %s)\n", path, defaultModel)
		return err
	}
	backup := ""
	if existed {
		backup = path + ".bak-" + time.Now().UTC().Format("20060102T150405.000000000Z")
		// #nosec G703 -- backup path is derived from the operator-selected OpenCode config path.
		if err := os.WriteFile(backup, diskData, 0o600); err != nil {
			return fmt.Errorf("write opencode backup: %w", err)
		}
	}
	if err := writeFileAtomic(path, merged, 0o600); err != nil {
		return err
	}
	if existed {
		_, err = fmt.Fprintf(w, "updated %s (default model %s, backup %s)\n", path, defaultModel, backup)
	} else {
		_, err = fmt.Fprintf(w, "created %s (default model %s)\n", path, defaultModel)
	}
	return err
}

func resolveInitOpencodePath(explicit string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	dir := filepath.Join(home, ".config", "opencode")
	for _, name := range []string{"opencode.jsonc", "opencode.json"} {
		p := filepath.Join(dir, name)
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p, nil
		}
	}
	return filepath.Join(dir, "opencode.jsonc"), nil
}

func mergeOpencodeConfig(data []byte, cfg *config.Config) ([]byte, string, error) {
	provider := buildOpencodeProvider(cfg)
	if len(provider.Models) == 0 {
		return nil, "", errors.New("config has no aliases to expose to OpenCode")
	}
	model := preferredOpencodeModel(provider)
	known := make(map[string]bool, len(provider.Models))
	for key, m := range provider.Models {
		id := m.ModelID
		if id == "" {
			id = key
		}
		known[id] = true
	}

	providerJSON, err := json.MarshalIndent(provider, "", "  ")
	if err != nil {
		return nil, "", fmt.Errorf("encode opencode provider: %w", err)
	}
	out, err := setOpencodeProvider(data, providerJSON)
	if err != nil {
		return nil, "", err
	}
	out, err = setOpencodeModel(out, model, known)
	if err != nil {
		return nil, "", err
	}
	var check map[string]any
	if err := json.Unmarshal(jsonc.Strip(out), &check); err != nil {
		return nil, "", fmt.Errorf("merged opencode config is invalid JSON: %w", err)
	}
	return out, model, nil
}

func preferredOpencodeModel(provider ocProvider) string {
	ids := make([]string, 0, len(provider.Models))
	for key, m := range provider.Models {
		id := m.ModelID
		if id == "" {
			id = key
		}
		if id == "librewrap/auto" {
			return id
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids[0]
}

type textEdit struct {
	start, end int
	text       string
}

func applyEdit(data []byte, e textEdit) []byte {
	out := make([]byte, 0, len(data)-e.end+e.start+len(e.text))
	out = append(out, data[:e.start]...)
	out = append(out, e.text...)
	out = append(out, data[e.end:]...)
	return out
}

func applyEdits(data []byte, edits []textEdit) []byte {
	sort.SliceStable(edits, func(i, j int) bool {
		if edits[i].start != edits[j].start {
			return edits[i].start > edits[j].start
		}
		return edits[i].end > edits[j].end
	})
	for _, e := range edits {
		data = applyEdit(data, e)
	}
	return data
}

func parseRootObject(data []byte) (*jsonc.Value, error) {
	root, err := jsonc.Parse(data)
	if err != nil {
		return nil, err
	}
	if root.Kind != '{' {
		return nil, errors.New("opencode config root must be a JSON object")
	}
	return root, nil
}

func setOpencodeProvider(data, providerJSON []byte) ([]byte, error) {
	root, err := parseRootObject(data)
	if err != nil {
		return nil, err
	}
	providers := root.Member("providers")
	if providers == nil {
		inner := "{\n  \"librewrap\": " + indentContinuation(string(providerJSON), "  ") + "\n}"
		edits := insertMemberEdits(data, root, "providers", inner, lineIndent(data, root.Start))
		return applyEdits(data, edits), nil
	}
	if providers.Value.Kind != '{' {
		return nil, errors.New("opencode providers must be a JSON object")
	}
	existing := providers.Value.Member("librewrap")
	if existing != nil {
		indent := lineIndent(data, existing.KeyStart)
		return applyEdit(data, textEdit{
			start: existing.Value.Start, end: existing.Value.End,
			text: indentContinuation(string(providerJSON), indent),
		}), nil
	}
	edits := insertMemberEdits(data, providers.Value, "librewrap", string(providerJSON), lineIndent(data, providers.KeyStart))
	return applyEdits(data, edits), nil
}

func setOpencodeModel(data []byte, model string, known map[string]bool) ([]byte, error) {
	root, err := parseRootObject(data)
	if err != nil {
		return nil, err
	}
	quoted := strconv.Quote(model)
	member := root.Member("model")
	if member == nil {
		edits := insertMemberEdits(data, root, "model", quoted, lineIndent(data, root.Start))
		return applyEdits(data, edits), nil
	}
	if member.Value.Kind == '"' {
		var current string
		if err := json.Unmarshal(data[member.Value.Start:member.Value.End], &current); err == nil && known[current] {
			return data, nil
		}
	}
	return applyEdit(data, textEdit{start: member.Value.Start, end: member.Value.End, text: quoted}), nil
}

// insertMemberEdits builds edits that append key/value to obj while preserving
// existing comments and formatting. Rendered value must be multi-line JSON.
func insertMemberEdits(data []byte, obj *jsonc.Value, key, rendered, parentIndent string) []textEdit {
	childIndent := parentIndent + "  "
	if len(obj.Members) > 0 {
		childIndent = lineIndent(data, obj.Members[0].KeyStart)
	}
	closePos := obj.End - 1
	lineStart := bytes.LastIndexByte(data[:closePos], '\n') + 1
	onlyWS := true
	for _, b := range data[lineStart:closePos] {
		if b != ' ' && b != '\t' {
			onlyWS = false
			break
		}
	}
	member := strconv.Quote(key) + ": " + indentContinuation(rendered, childIndent)
	var edits []textEdit
	if len(obj.Members) > 0 && !hasTrailingComma(data, obj.Members[len(obj.Members)-1]) {
		last := obj.Members[len(obj.Members)-1]
		edits = append(edits, textEdit{start: last.Value.End, end: last.Value.End, text: ","})
	}
	if onlyWS {
		text := childIndent + member + "\n"
		edits = append(edits, textEdit{start: lineStart, end: lineStart, text: text})
		return edits
	}
	text := "\n" + childIndent + member + "\n" + parentIndent
	edits = append(edits, textEdit{start: closePos, end: closePos, text: text})
	return edits
}

func hasTrailingComma(data []byte, last jsonc.Member) bool {
	i := last.Value.End
	for i < len(data) {
		switch data[i] {
		case ' ', '\t', '\n', '\r':
			i++
		case '/':
			if i+1 < len(data) && data[i+1] == '/' {
				i += 2
				for i < len(data) && data[i] != '\n' {
					i++
				}
			} else if i+1 < len(data) && data[i+1] == '*' {
				i += 2
				for i+1 < len(data) && (data[i] != '*' || data[i+1] != '/') {
					i++
				}
				i += 2
			} else {
				return false
			}
		case ',':
			return true
		default:
			return false
		}
	}
	return false
}

func lineIndent(data []byte, pos int) string {
	if pos > len(data) {
		pos = len(data)
	}
	start := bytes.LastIndexByte(data[:pos], '\n') + 1
	end := start
	for end < len(data) && (data[end] == ' ' || data[end] == '\t') {
		end++
	}
	return string(data[start:end])
}

func indentContinuation(s, indent string) string {
	if indent == "" {
		return s
	}
	return strings.ReplaceAll(s, "\n", "\n"+indent)
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("create opencode config dir: %w", err)
	}
	tmp := path + ".tmp"
	// #nosec G703 -- temp path is derived from the operator-selected OpenCode config path.
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return fmt.Errorf("write opencode temp config: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("replace opencode config: %w", err)
	}
	return nil
}
