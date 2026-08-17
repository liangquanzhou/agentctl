package content

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	agentreg "agentctl/internal/agents"
	"agentctl/internal/tx"
)

// ── Rules composition ────────────────────────────────────────────────

// composeRules reads and concatenates rule source files from rulesDir.
func composeRules(rulesDir string, compose []string, sep string) (string, error) {
	resolvedDir, err := filepath.Abs(rulesDir)
	if err != nil {
		return "", fmt.Errorf("cannot resolve rules dir: %w", err)
	}
	// Resolve symlinks on the rules dir itself for proper boundary check
	resolvedDirReal, err := filepath.EvalSymlinks(resolvedDir)
	if err != nil {
		resolvedDirReal = resolvedDir
	}

	parts := make([]string, 0, len(compose))
	for _, filename := range compose {
		// M5: Check each path component for ".." instead of substring check.
		// This allows filenames like "v1..md" while rejecting actual traversal.
		if strings.HasPrefix(filename, "/") {
			return "", fmt.Errorf("invalid compose filename (absolute path): %s", filename)
		}
		cleanParts := strings.Split(filepath.Clean(filename), string(filepath.Separator))
		for _, part := range cleanParts {
			if part == ".." {
				return "", fmt.Errorf("invalid compose filename (path traversal): %s", filename)
			}
		}
		path, err := filepath.Abs(filepath.Join(resolvedDir, filename))
		if err != nil {
			return "", fmt.Errorf("cannot resolve compose path: %w", err)
		}
		// Resolve symlinks on the compose path to prevent symlink-based traversal
		// (e.g., rules/slink -> /etc, compose entry "slink/hosts")
		pathReal, err := filepath.EvalSymlinks(path)
		if err != nil {
			if os.IsNotExist(err) {
				return "", fmt.Errorf("rule source not found: %s", path)
			}
			return "", fmt.Errorf("cannot resolve compose symlinks: %w", err)
		}
		if !strings.HasPrefix(pathReal, resolvedDirReal+string(filepath.Separator)) && pathReal != resolvedDirReal {
			return "", fmt.Errorf("compose path escapes rules dir (symlink traversal): %s", filename)
		}
		data, err := os.ReadFile(pathReal)
		if err != nil {
			if os.IsNotExist(err) {
				return "", fmt.Errorf("rule source not found: %s", path)
			}
			return "", err
		}
		parts = append(parts, strings.TrimRight(string(data), "\n\r "))
	}
	return strings.Join(parts, sep) + "\n", nil
}

// ── Config loading ───────────────────────────────────────────────────

// loadRulesConfig loads rules/config.json from configDir.
func loadRulesConfig(configDir string) (map[string]any, error) {
	path := filepath.Join(configDir, "rules", "config.json")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return map[string]any{"agents": map[string]any{}}, nil
	}
	cfg, err := tx.ReadJSON(path)
	if err != nil {
		return nil, fmt.Errorf("rules config: %w", err)
	}
	if err := validateRulesConfig(cfg); err != nil {
		return nil, fmt.Errorf("rules config validation: %w", err)
	}
	return cfg, nil
}

// ── Config validation ────────────────────────────────────────────────

// validateRulesConfig validates the structure of rules config.
//
// Entries are overrides on top of an agent's registry declaration and tier
// default, so "target" and "compose" are both optional: an entry may exist
// purely to override the separator, or to add a project scope. What an entry
// must not be is a non-object, or an object whose fields are the wrong shape.
func validateRulesConfig(cfg map[string]any) error {
	agents := tx.GetMap(cfg, "agents")
	if agents == nil {
		return nil
	}
	for name, val := range agents {
		agentCfg, ok := val.(map[string]any)
		if !ok {
			return fmt.Errorf("agent %q: expected object", name)
		}
		if raw, present := agentCfg["compose"]; present {
			if _, ok := raw.([]any); !ok {
				return fmt.Errorf("agent %q: 'compose' must be an array", name)
			}
		}
		if raw, present := agentCfg["target"]; present {
			if _, ok := raw.(string); !ok {
				return fmt.Errorf("agent %q: 'target' must be a string", name)
			}
		}
	}
	return nil
}

// ── Spec resolution ──────────────────────────────────────────────────

// rulesSpec is one agent's resolved rules plan: where the composed instruction
// file lands and what goes into it.
type rulesSpec struct {
	Target  string
	Compose []string
	Sep     string
}

// resolveRulesSpec merges an agent's registry declaration and tier default with
// its optional config override.
//
// Plan and Apply both resolve through here so the content they compute cannot
// drift apart — they used to read the config separately, which was safe only
// while the config was the sole source.
//
// takes is false when the agent receives no rules at all: no target is declared
// in either place. That is a legitimate state rather than an error, because GUI
// agents keep their global instructions in in-app settings and expose no file to
// write.
func resolveRulesSpec(defn agentreg.AgentDefinition, override map[string]any, opts ApplyOpts, rulesDir string) (spec rulesSpec, takes bool, err error) {
	if opts.Scope == "project" {
		// Project rules stay opt-in per agent: there is no sensible default for
		// a per-repository instruction file.
		pcfg := tx.GetMap(override, "project")
		if pcfg == nil {
			return rulesSpec{}, false, nil
		}
		if opts.ProjectDir == "" {
			return rulesSpec{}, false, fmt.Errorf("--project-dir is required for project scope")
		}
		target, err := resolveProjectPath(opts.ProjectDir, tx.GetString(pcfg, "target", ""))
		if err != nil {
			return rulesSpec{}, false, err
		}
		return rulesSpec{
			Target:  target,
			Compose: tx.GetStringSlice(pcfg, "compose"),
			Sep:     tx.GetString(pcfg, "separator", "\n\n"),
		}, true, nil
	}

	target := defn.RulesTarget
	if raw := tx.GetString(override, "target", ""); raw != "" {
		resolved, err := resolvePath(raw)
		if err != nil {
			return rulesSpec{}, false, err
		}
		target = resolved
	}
	if target == "" {
		return rulesSpec{}, false, nil
	}

	compose := tx.GetStringSlice(override, "compose")
	if len(compose) == 0 {
		derived, ok := defn.ResolveRulesCompose()
		if !ok {
			// The tier is unset or names nothing the catalogue declares. Skip this
			// agent rather than failing the whole plan: one unconfigured agent
			// should not block distribution to every other one. Validation reports
			// the undeclared tier as an error, which is where that belongs.
			return rulesSpec{}, false, nil
		}
		// A tier declares what the tier grants; the rules directory is what
		// actually exists. Only the intersection can be composed, so a tier file
		// absent from this config dir is skipped rather than failing the whole
		// plan. A compose entry written in the config is different — that is an
		// explicit request, and composeRules still errors when it cannot be
		// resolved. Validation reports tier files that are missing.
		compose = existingRuleFiles(rulesDir, derived)
		if len(compose) == 0 {
			return rulesSpec{}, false, nil
		}
	}

	return rulesSpec{
		Target:  target,
		Compose: compose,
		Sep:     tx.GetString(override, "separator", "\n\n"),
	}, true, nil
}

// existingRuleFiles narrows a list of rule filenames to those present in
// rulesDir, keeping order.
func existingRuleFiles(rulesDir string, names []string) []string {
	present := make([]string, 0, len(names))
	for _, name := range names {
		if fileExists(filepath.Join(rulesDir, name)) {
			present = append(present, name)
		}
	}
	return present
}

// ── Apply ────────────────────────────────────────────────────────────

// applyRuleChange writes the composed rules to the target path.
//
// It resolves the same spec Plan did, so what gets written is what was planned.
func applyRuleChange(configDir string, rulesCfg map[string]any, rulesDir string, opts ApplyOpts, agent, path string) error {
	defn, ok := lookupAgent(configDir, agent)
	if !ok {
		// Plan processes unregistered agents from their config entry alone
		// (see planeAgents), so apply has to accept them on the same terms.
		defn = agentreg.AgentDefinition{Name: agent}
	}

	spec, takes, err := resolveRulesSpec(defn, planeOverride(configDir, rulesCfg, defn.Name), opts, rulesDir)
	if err != nil {
		return err
	}
	if !takes {
		return fmt.Errorf("agent %q takes no rules but a change was planned for it", agent)
	}

	desired, err := composeRules(rulesDir, spec.Compose, spec.Sep)
	if err != nil {
		return err
	}
	return tx.WriteTextAtomic(path, desired)
}
