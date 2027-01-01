package librewrap

import (
	"os"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestTasksPlanIsValidAndActionable(t *testing.T) {
	raw, err := os.ReadFile("docs/TASKS.yaml")
	if err != nil {
		t.Fatalf("read docs/TASKS.yaml: %v", err)
	}
	var plan struct {
		Schema  int    `yaml:"schema"`
		Updated string `yaml:"updated"`
		Tasks   []struct {
			ID      string `yaml:"id"`
			Version string `yaml:"version"`
			Status  string `yaml:"status"`
			Summary string `yaml:"summary"`
			Verify  string `yaml:"verify"`
		} `yaml:"tasks"`
	}
	if err := yaml.Unmarshal(raw, &plan); err != nil {
		t.Fatalf("parse docs/TASKS.yaml: %v", err)
	}
	if plan.Schema != 1 || plan.Updated == "" || len(plan.Tasks) == 0 {
		t.Fatalf("plan metadata = %+v", plan)
	}
	seen := map[string]bool{}
	for _, task := range plan.Tasks {
		if task.ID == "" || seen[task.ID] {
			t.Fatalf("task id %q missing or duplicate", task.ID)
		}
		seen[task.ID] = true
		switch task.Status {
		case "done", "in_progress", "planned":
		default:
			t.Fatalf("task %q has invalid status %q", task.ID, task.Status)
		}
		if task.Version == "" || task.Summary == "" || task.Verify == "" {
			t.Fatalf("task %q missing version/summary/verify", task.ID)
		}
	}
}
