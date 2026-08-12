package content

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"agentctl/internal/tx"
)

type managedFileSpec struct {
	Name       string
	Source     string
	Target     string
	ModeString string
}

// loadFilesConfig loads files/config.json from configDir.
func loadFilesConfig(configDir string) (map[string]any, error) {
	path := filepath.Join(configDir, "files", "config.json")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return map[string]any{"files": map[string]any{}}, nil
	}
	cfg, err := tx.ReadJSON(path)
	if err != nil {
		return nil, fmt.Errorf("files config: %w", err)
	}
	if _, ok := cfg["files"].(map[string]any); !ok {
		return nil, fmt.Errorf("files config: 'files' must be an object")
	}
	return cfg, nil
}

func managedFileSpecs(configDir string, cfg map[string]any) ([]managedFileSpec, error) {
	filesDir := filepath.Join(configDir, "files")
	entries := tx.GetMap(cfg, "files")
	seenTargets := make(map[string]string)
	specs := make([]managedFileSpec, 0, len(entries))

	for _, name := range sortedMapKeys(entries) {
		if strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("files config: file name cannot be empty")
		}
		raw, ok := entries[name].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("files config: file %q must be an object", name)
		}

		sourceValue := tx.GetString(raw, "source", "")
		if strings.TrimSpace(sourceValue) == "" {
			return nil, fmt.Errorf("files config: file %q has empty source", name)
		}
		source, err := resolveManagedFileSource(filesDir, sourceValue)
		if err != nil {
			return nil, fmt.Errorf("files config: file %q: %w", name, err)
		}

		targetValue := tx.GetString(raw, "target", "")
		if !filepath.IsAbs(tx.ExpandUser(targetValue)) {
			return nil, fmt.Errorf("files config: file %q target must be absolute or start with ~", name)
		}
		target, err := resolvePath(targetValue)
		if err != nil {
			return nil, fmt.Errorf("files config: file %q target: %w", name, err)
		}
		if previous, exists := seenTargets[target]; exists {
			return nil, fmt.Errorf("files config: duplicate target %s for %q and %q", targetValue, previous, name)
		}
		seenTargets[target] = name

		modeString := tx.GetString(raw, "mode", "")
		if _, err := parseManagedFileMode(modeString); err != nil {
			return nil, fmt.Errorf("files config: file %q: %w", name, err)
		}

		if filepath.Clean(source) == filepath.Clean(target) {
			return nil, fmt.Errorf("files config: file %q source and target must differ", name)
		}

		specs = append(specs, managedFileSpec{
			Name:       name,
			Source:     source,
			Target:     target,
			ModeString: modeString,
		})
	}

	return specs, nil
}

func resolveManagedFileSource(filesDir, source string) (string, error) {
	if filepath.IsAbs(source) {
		return "", fmt.Errorf("source must be relative to files directory: %s", source)
	}
	for _, part := range strings.Split(filepath.Clean(source), string(filepath.Separator)) {
		if part == ".." {
			return "", fmt.Errorf("source path traversal: %s", source)
		}
	}

	base, err := filepath.Abs(filesDir)
	if err != nil {
		return "", fmt.Errorf("resolve files directory: %w", err)
	}
	path, err := filepath.Abs(filepath.Join(base, source))
	if err != nil {
		return "", fmt.Errorf("resolve source: %w", err)
	}
	if err := tx.RejectSymlink(path); err != nil {
		return "", err
	}

	baseReal, err := filepath.EvalSymlinks(base)
	if err != nil {
		return "", fmt.Errorf("resolve files directory symlinks: %w", err)
	}
	pathReal, err := filepath.EvalSymlinks(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("source not found: %s", source)
		}
		return "", fmt.Errorf("resolve source symlinks: %w", err)
	}
	if !strings.HasPrefix(pathReal, baseReal+string(filepath.Separator)) || pathReal == baseReal {
		return "", fmt.Errorf("source escapes files directory: %s", source)
	}

	info, err := os.Stat(pathReal)
	if err != nil {
		return "", fmt.Errorf("stat source: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("source is not a regular file: %s", source)
	}
	return pathReal, nil
}

func parseManagedFileMode(value string) (os.FileMode, error) {
	if len(value) != 4 || value[0] != '0' {
		return 0, fmt.Errorf("mode must use four octal digits such as 0755")
	}
	parsed, err := strconv.ParseUint(value, 8, 32)
	if err != nil || parsed > 0o777 {
		return 0, fmt.Errorf("mode must use four octal digits such as 0755")
	}
	return os.FileMode(parsed), nil
}

func managedFilesPlan(configDir string) ([]map[string]any, error) {
	cfg, err := loadFilesConfig(configDir)
	if err != nil {
		return nil, err
	}
	specs, err := managedFileSpecs(configDir, cfg)
	if err != nil {
		return nil, err
	}

	items := make([]map[string]any, 0, len(specs))
	for _, spec := range specs {
		desiredHash, err := tx.SHA256File(spec.Source)
		if err != nil {
			return nil, fmt.Errorf("hash source for %q: %w", spec.Name, err)
		}

		exists := false
		currentHash := ""
		currentMode := ""
		info, statErr := os.Stat(spec.Target)
		switch {
		case statErr == nil:
			if !info.Mode().IsRegular() {
				return nil, fmt.Errorf("files config: target for %q is not a regular file: %s", spec.Name, spec.Target)
			}
			exists = true
			currentHash, err = tx.SHA256File(spec.Target)
			if err != nil {
				return nil, fmt.Errorf("hash target for %q: %w", spec.Name, err)
			}
			currentMode = fmt.Sprintf("%04o", info.Mode().Perm())
		case os.IsNotExist(statErr):
			// A missing target is normal drift.
		default:
			return nil, fmt.Errorf("stat target for %q: %w", spec.Name, statErr)
		}

		contentChanged := !exists || currentHash != desiredHash
		modeChanged := !exists || currentMode != spec.ModeString
		items = append(items, map[string]any{
			"agent":           spec.Name,
			"name":            spec.Name,
			"type":            "files",
			"path":            spec.Target,
			"source":          spec.Source,
			"exists":          exists,
			"changed":         contentChanged || modeChanged,
			"content_changed": contentChanged,
			"mode_changed":    modeChanged,
			"desired_hash":    desiredHash,
			"current_hash":    currentHash,
			"desired_mode":    spec.ModeString,
			"current_mode":    currentMode,
		})
	}

	return items, nil
}

func applyManagedFileChange(item map[string]any, target string) error {
	source := tx.GetString(item, "source", "")
	if source == "" {
		return fmt.Errorf("missing source for managed file")
	}
	mode, err := parseManagedFileMode(tx.GetString(item, "desired_mode", ""))
	if err != nil {
		return err
	}
	return tx.CopyFileAtomicMode(source, target, mode)
}
