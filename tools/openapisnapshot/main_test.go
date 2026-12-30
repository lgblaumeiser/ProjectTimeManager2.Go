package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestConvert(t *testing.T) {
	actual, err := convert([]byte("name: Example\nitems:\n  - active: true\n"))
	if err != nil {
		t.Fatal(err)
	}
	var result map[string]any
	if err := json.Unmarshal(actual, &result); err != nil {
		t.Fatal(err)
	}
	items, ok := result["items"].([]any)
	if result["name"] != "Example" || !ok || len(items) != 1 || items[0].(map[string]any)["active"] != true {
		t.Fatalf("unexpected result: %#v", result)
	}
	if _, err := convert([]byte("invalid: [")); err == nil {
		t.Fatal("malformed YAML was accepted")
	}
}

func TestUpdateScriptPreservesSnapshotOnFailure(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	for _, name := range []string{"go.mod", "go.sum", "tools/update-openapi", "tools/openapisnapshot/main.go"} {
		content, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(workspace, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, content, 0755); err != nil {
			t.Fatal(err)
		}
	}
	destination := filepath.Join(workspace, "internal/httpapi/swagger")
	if err := os.MkdirAll(destination, 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"spec.yaml", "spec.json", "source-revision"} {
		if err := os.WriteFile(filepath.Join(destination, name), []byte("unchanged"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	api := filepath.Join(workspace, "api")
	if err := os.Mkdir(api, 0755); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		t.Helper()
		command := exec.Command("git", args...)
		command.Dir = api
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s: %v", args, output, err)
		}
		return strings.TrimSpace(string(output))
	}
	run("init", "-q")
	run("config", "user.name", "Snapshot Test")
	run("config", "user.email", "snapshot@example.invalid")
	if err := os.WriteFile(filepath.Join(api, "ptm-api.yaml"), []byte("broken: ["), 0644); err != nil {
		t.Fatal(err)
	}
	run("add", "ptm-api.yaml")
	run("commit", "-qm", "invalid yaml")
	for _, revision := range []string{"missing-revision", run("rev-parse", "HEAD")} {
		command := exec.Command("sh", filepath.Join(workspace, "tools/update-openapi"), api, revision)
		if output, err := command.CombinedOutput(); err == nil {
			t.Fatalf("update %s unexpectedly succeeded: %s", revision, output)
		}
		for _, name := range []string{"spec.yaml", "spec.json", "source-revision"} {
			content, err := os.ReadFile(filepath.Join(destination, name))
			if err != nil || string(content) != "unchanged" {
				t.Fatalf("%s changed after failed update: %q, %v", name, content, err)
			}
		}
	}
}

func TestCheckSnapshot(t *testing.T) {
	dir := t.TempDir()
	yamlPath := filepath.Join(dir, "spec.yaml")
	jsonPath := filepath.Join(dir, "spec.json")
	if err := os.WriteFile(yamlPath, []byte("title: example\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := update(yamlPath, jsonPath, false); err != nil {
		t.Fatal(err)
	}
	if err := update(yamlPath, jsonPath, true); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jsonPath, []byte(`{"title":"modified"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := update(yamlPath, jsonPath, true); err == nil {
		t.Fatal("modified JSON was accepted")
	}
	if err := update(yamlPath, jsonPath, false); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(yamlPath, []byte("title: changed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := update(yamlPath, jsonPath, true); err == nil {
		t.Fatal("stale JSON was accepted")
	}
}
