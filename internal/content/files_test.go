package content

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setupFilesEnv(t *testing.T) (configDir, sourcePath, targetPath, stateDir string) {
	t.Helper()
	tmp := t.TempDir()
	htmp := homeTmpDir(t)
	configDir = filepath.Join(tmp, "config")
	filesDir := filepath.Join(configDir, "files")
	if err := os.MkdirAll(filesDir, 0o755); err != nil {
		t.Fatal(err)
	}

	sourcePath = filepath.Join(filesDir, "launcher")
	writeText(t, sourcePath, "#!/bin/sh\necho managed\n")
	targetPath = filepath.Join(htmp, "bin", "launcher")
	writeJSON(t, filepath.Join(filesDir, "config.json"), map[string]any{
		"schema_version": "1",
		"files": map[string]any{
			"launcher": map[string]any{
				"source": "launcher",
				"target": targetPath,
				"mode":   "0755",
			},
		},
	})
	stateDir = filepath.Join(tmp, "state")
	return configDir, sourcePath, targetPath, stateDir
}

func TestManagedFilesPlan_ComparesContentAndMode(t *testing.T) {
	configDir, sourcePath, targetPath, _ := setupFilesEnv(t)

	items, err := managedFilesPlan(configDir)
	if err != nil {
		t.Fatalf("managedFilesPlan failed: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("expected 1 item, got %d", len(items))
	}
	if items[0]["changed"] != true || items[0]["content_changed"] != true || items[0]["mode_changed"] != true {
		t.Errorf("missing target should have content and mode drift: %#v", items[0])
	}
	if items[0]["desired_mode"] != "0755" {
		t.Errorf("desired_mode = %v, want 0755", items[0]["desired_mode"])
	}

	data, err := os.ReadFile(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(targetPath, data, 0o644); err != nil {
		t.Fatal(err)
	}

	items, err = managedFilesPlan(configDir)
	if err != nil {
		t.Fatalf("managedFilesPlan failed: %v", err)
	}
	if items[0]["content_changed"] != false || items[0]["mode_changed"] != true || items[0]["changed"] != true {
		t.Errorf("same content with mode drift should be changed: %#v", items[0])
	}

	if err := os.Chmod(targetPath, 0o755); err != nil {
		t.Fatal(err)
	}
	items, err = managedFilesPlan(configDir)
	if err != nil {
		t.Fatalf("managedFilesPlan failed: %v", err)
	}
	if items[0]["changed"] != false {
		t.Errorf("matching content and mode should be in sync: %#v", items[0])
	}
}

func TestContentApplyFiles_PreservesModeAndUsesTransactionMetadata(t *testing.T) {
	configDir, _, targetPath, stateDir := setupFilesEnv(t)
	if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(targetPath, []byte("old content"), 0o640); err != nil {
		t.Fatal(err)
	}

	manifest, err := ContentApply(configDir, stateDir, ApplyOpts{TypeFilter: "files"})
	if err != nil {
		t.Fatalf("ContentApply failed: %v", err)
	}
	changedFiles, _ := manifest["changed_files"].([]any)
	if len(changedFiles) != 1 {
		t.Fatalf("expected 1 changed file, got %d", len(changedFiles))
	}
	change := changedFiles[0].(map[string]any)
	if change["type"] != "files" || change["name"] != "launcher" {
		t.Errorf("unexpected manifest identity: %#v", change)
	}
	if change["pre_mode"] != "0640" || change["post_mode"] != "0755" {
		t.Errorf("manifest modes = %v -> %v, want 0640 -> 0755", change["pre_mode"], change["post_mode"])
	}
	snapshot, ok := change["snapshot"].(string)
	if !ok || snapshot == "" {
		t.Fatalf("expected snapshot path, got %#v", change["snapshot"])
	}

	data, err := os.ReadFile(targetPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "echo managed") {
		t.Errorf("target content was not replaced: %q", data)
	}
	info, err := os.Stat(targetPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Errorf("target mode = %04o, want 0755", info.Mode().Perm())
	}

	errs := rollbackChanges([]changeMeta{{
		Agent:     "launcher",
		Type:      "files",
		Path:      targetPath,
		PreExists: true,
		Snapshot:  snapshot,
	}})
	if len(errs) != 0 {
		t.Fatalf("rollback failed: %v", errs)
	}
	rolledBack, err := os.ReadFile(targetPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(rolledBack) != "old content" {
		t.Errorf("rollback content = %q, want old content", rolledBack)
	}
	info, err = os.Stat(targetPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 {
		t.Errorf("rollback mode = %04o, want 0640", info.Mode().Perm())
	}
}

func TestManagedFilesPlan_RejectsUnsafeAndAmbiguousMappings(t *testing.T) {
	t.Run("relative target", func(t *testing.T) {
		configDir, _, _, _ := setupFilesEnv(t)
		writeJSON(t, filepath.Join(configDir, "files", "config.json"), map[string]any{
			"files": map[string]any{
				"launcher": map[string]any{
					"source": "launcher",
					"target": "relative/bin/launcher",
					"mode":   "0755",
				},
			},
		})
		if _, err := managedFilesPlan(configDir); err == nil || !strings.Contains(err.Error(), "target must be absolute") {
			t.Fatalf("expected relative target rejection, got %v", err)
		}
	})

	t.Run("source traversal", func(t *testing.T) {
		configDir, _, targetPath, _ := setupFilesEnv(t)
		writeJSON(t, filepath.Join(configDir, "files", "config.json"), map[string]any{
			"files": map[string]any{
				"launcher": map[string]any{
					"source": "../launcher",
					"target": targetPath,
					"mode":   "0755",
				},
			},
		})
		if _, err := managedFilesPlan(configDir); err == nil || !strings.Contains(err.Error(), "path traversal") {
			t.Fatalf("expected traversal error, got %v", err)
		}
	})

	t.Run("duplicate target", func(t *testing.T) {
		configDir, _, targetPath, _ := setupFilesEnv(t)
		writeText(t, filepath.Join(configDir, "files", "other"), "other")
		writeJSON(t, filepath.Join(configDir, "files", "config.json"), map[string]any{
			"files": map[string]any{
				"launcher": map[string]any{
					"source": "launcher",
					"target": targetPath,
					"mode":   "0755",
				},
				"other": map[string]any{
					"source": "other",
					"target": targetPath,
					"mode":   "0755",
				},
			},
		})
		if _, err := managedFilesPlan(configDir); err == nil || !strings.Contains(err.Error(), "duplicate target") {
			t.Fatalf("expected duplicate target error, got %v", err)
		}
	})
}
