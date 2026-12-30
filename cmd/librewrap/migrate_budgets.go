package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/hzcht/librewrap/internal/config"
)

type budgetMigration struct {
	Alias  string
	Budget string
}

// runMigrateBudgets creates named budgets for aliases that still use the
// in-memory legacy budget_guard_enforced path without a budget binding.
func runMigrateBudgets(w io.Writer, cfg *config.Config, configPath string, dryRun bool) error {
	raw, err := os.ReadFile(configPath) // #nosec G304 -- operator-selected local config path.
	if err != nil {
		return fmt.Errorf("read config: %w", err)
	}
	merged, migrations, err := migrateBudgets(raw, cfg)
	if err != nil {
		return err
	}
	if len(migrations) == 0 {
		_, err := fmt.Fprintln(w, "no legacy budgets to migrate")
		return err
	}
	if dryRun {
		for _, m := range migrations {
			if _, err := fmt.Fprintf(w, "would bind alias %s -> budget %s\n", m.Alias, m.Budget); err != nil {
				return err
			}
		}
		return nil
	}
	backup := configPath + ".bak-" + time.Now().UTC().Format("20060102T150405.000000000Z")
	// #nosec G703 -- backup path is derived from the operator-selected config path.
	if err := os.WriteFile(backup, raw, 0o600); err != nil {
		return fmt.Errorf("write config backup: %w", err)
	}
	if err := writeConfigAtomic(configPath, merged); err != nil {
		return err
	}
	for _, m := range migrations {
		if _, err := fmt.Fprintf(w, "migrated alias %s -> budget %s\n", m.Alias, m.Budget); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintf(w, "migrated %d alias(es); backup %s\n", len(migrations), backup)
	return err
}

func migrateBudgets(raw []byte, cfg *config.Config) ([]byte, []budgetMigration, error) {
	legacyNames := legacyBudgetAliases(cfg)
	if len(legacyNames) == 0 {
		return raw, nil, nil
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, nil, fmt.Errorf("parse config YAML: %w", err)
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, nil, errors.New("config root must be a YAML mapping")
	}
	root := doc.Content[0]
	_, bg, bgIdx := mappingPair(root, "budget_guard")
	if bg == nil || bg.Kind != yaml.MappingNode {
		return nil, nil, errors.New("config missing budget_guard mapping")
	}
	_, aliases, _ := mappingPair(root, "aliases")
	if aliases == nil || aliases.Kind != yaml.MappingNode {
		return nil, nil, errors.New("config missing aliases mapping")
	}
	if aliases.Style&yaml.FlowStyle != 0 {
		return nil, nil, errors.New("aliases mapping uses flow style; reformat it as a block mapping before migrating")
	}

	used := make(map[string]bool, len(cfg.BudgetGuard.Budgets)+len(legacyNames))
	for name := range cfg.BudgetGuard.Budgets {
		used[name] = true
	}
	migrations := make([]budgetMigration, 0, len(legacyNames))
	for _, aliasName := range legacyNames {
		budgetName := uniqueLegacyBudgetName(aliasName, used)
		used[budgetName] = true
		migrations = append(migrations, budgetMigration{Alias: aliasName, Budget: budgetName})
	}

	lines := strings.Split(string(raw), "\n")
	inserts := map[int][]string{}
	addInsert := func(at int, text string) {
		text = strings.TrimSuffix(text, "\n")
		inserts[at] = append(inserts[at], strings.Split(text, "\n")...)
	}

	_, budgetsVal, budgetsIdx := mappingPair(bg, "budgets")
	sectionEnd := sectionEndLine(root, bgIdx, len(lines))
	if budgetsVal == nil {
		childIndent := mappingChildIndent(bg, 2)
		at := trimBlankLinesBefore(lines, sectionEnd)
		block := strings.Repeat(" ", childIndent) + "budgets:\n" +
			formatBudgetEntries(migrations, cfg, childIndent+2)
		addInsert(at, block)
	} else {
		if budgetsVal.Kind != yaml.MappingNode {
			return nil, nil, errors.New("budget_guard.budgets must be a mapping")
		}
		if budgetsVal.Style&yaml.FlowStyle != 0 {
			return nil, nil, errors.New("budget_guard.budgets uses flow style; reformat it as a block mapping before migrating")
		}
		entryIndent := mappingChildIndent(budgetsVal, mappingChildIndent(bg, 2)+2)
		at := sectionEnd
		if budgetsIdx+2 < len(bg.Content) {
			if line := bg.Content[budgetsIdx+2].Line - 1; line >= 0 && line <= len(lines) {
				at = line
			}
		}
		at = trimBlankLinesBefore(lines, at)
		addInsert(at, formatBudgetEntries(migrations, cfg, entryIndent))
	}

	for _, m := range migrations {
		_, aliasVal, _ := mappingPair(aliases, m.Alias)
		if aliasVal == nil || aliasVal.Kind != yaml.MappingNode {
			return nil, nil, fmt.Errorf("alias %q must be a block mapping", m.Alias)
		}
		if aliasVal.Style&yaml.FlowStyle != 0 {
			return nil, nil, fmt.Errorf("alias %q uses flow style; reformat it as a block mapping before migrating", m.Alias)
		}
		enforcedKey, enforcedVal, _ := mappingPair(aliasVal, "budget_guard_enforced")
		if enforcedKey == nil {
			return nil, nil, fmt.Errorf("alias %q: budget_guard_enforced node not found", m.Alias)
		}
		lineAfter := enforcedKey.Line
		if enforcedVal != nil && enforcedVal.Line > lineAfter {
			lineAfter = enforcedVal.Line
		}
		if lineAfter > len(lines) {
			lineAfter = len(lines)
		}
		indent := enforcedKey.Column - 1
		if indent < 1 {
			indent = mappingChildIndent(aliasVal, 4)
		}
		addInsert(lineAfter, strings.Repeat(" ", indent)+"budget: "+strconv.Quote(m.Budget))
	}

	positions := make([]int, 0, len(inserts))
	for pos := range inserts {
		positions = append(positions, pos)
	}
	slices.Sort(positions)
	for i := len(positions) - 1; i >= 0; i-- {
		pos := positions[i]
		if pos < 0 {
			pos = 0
		}
		if pos > len(lines) {
			pos = len(lines)
		}
		block := inserts[pos]
		out := make([]string, 0, len(lines)+len(block))
		out = append(out, lines[:pos]...)
		out = append(out, block...)
		out = append(out, lines[pos:]...)
		lines = out
	}
	merged := []byte(strings.Join(lines, "\n"))
	if _, err := config.Parse(merged); err != nil {
		return nil, nil, fmt.Errorf("migrated config does not validate: %w", err)
	}
	return merged, migrations, nil
}

func legacyBudgetAliases(cfg *config.Config) []string {
	names := make([]string, 0)
	for _, name := range cfg.AliasNames() {
		alias := cfg.Aliases[name]
		if alias != nil && alias.BudgetGuardEnforced && alias.Budget == "" {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func uniqueLegacyBudgetName(alias string, used map[string]bool) string {
	var b strings.Builder
	for _, r := range alias {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	base := "legacy_" + strings.Trim(b.String(), "_")
	if base == "legacy_" {
		base = "legacy_alias"
	}
	name := base
	for i := 2; used[name]; i++ {
		name = base + "_" + strconv.Itoa(i)
	}
	return name
}

func mappingPair(m *yaml.Node, key string) (*yaml.Node, *yaml.Node, int) {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil, nil, -1
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i], m.Content[i+1], i
		}
	}
	return nil, nil, -1
}

func mappingChildIndent(m *yaml.Node, fallback int) int {
	if m != nil && m.Kind == yaml.MappingNode && len(m.Content) >= 2 {
		if ind := m.Content[0].Column - 1; ind >= 0 {
			return ind
		}
	}
	return fallback
}

// sectionEndLine returns the 0-based line index of the next top-level key after
// the mapping entry at entryIdx, or the end of the file when it is the last one.
func sectionEndLine(root *yaml.Node, entryIdx, totalLines int) int {
	if root != nil && root.Kind == yaml.MappingNode && entryIdx >= 0 && entryIdx+2 < len(root.Content) {
		line := root.Content[entryIdx+2].Line - 1
		if line < 0 {
			return 0
		}
		if line > totalLines {
			return totalLines
		}
		return line
	}
	return totalLines
}

func trimBlankLinesBefore(lines []string, at int) int {
	if at > len(lines) {
		at = len(lines)
	}
	for at > 0 && strings.TrimSpace(lines[at-1]) == "" {
		at--
	}
	if at < 0 {
		return 0
	}
	return at
}

func formatBudgetEntries(migrations []budgetMigration, cfg *config.Config, indent int) string {
	keyIndent := strings.Repeat(" ", indent)
	propIndent := strings.Repeat(" ", indent+2)
	boundary := cfg.BudgetGuard.DayBoundary
	if boundary == "" {
		boundary = "local"
	}
	var b strings.Builder
	for _, m := range migrations {
		fmt.Fprintf(&b, "%s%s:\n", keyIndent, m.Budget)
		fmt.Fprintf(&b, "%sdaily_limit: %s\n", propIndent, strconv.FormatFloat(cfg.BudgetGuard.Limits.Daily, 'f', -1, 64))
		fmt.Fprintf(&b, "%smonthly_limit: %s\n", propIndent, strconv.FormatFloat(cfg.BudgetGuard.Limits.Monthly, 'f', -1, 64))
		fmt.Fprintf(&b, "%shard_stop: true\n", propIndent)
		fmt.Fprintf(&b, "%sday_boundary: %s\n", propIndent, strconv.Quote(boundary))
	}
	return b.String()
}

func writeConfigAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return fmt.Errorf("create config dir: %w", err)
		}
	}
	tmp := path + ".tmp"
	// #nosec G703 -- temp path is derived from the operator-selected config path.
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("write config temp: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("replace config: %w", err)
	}
	return nil
}
