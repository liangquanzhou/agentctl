// Package validate provides config validation for agentctl.
package validate

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"agentctl/internal/agents"
	"agentctl/internal/tx"
)

// MCP schema files that must exist.
var mcpFiles = []string{"servers.json", "profiles.json", "compat.json"}

// staleTargetConventions lists rules targets that the owning tool no longer
// reads — composing them succeeds but the agent silently ignores the file
// ("compose succeeded ≠ consumed").
var staleTargetConventions = []struct {
	Path string // ~-prefixed target path known to be stale
	Hint string
}{
	{"~/.codex/instructions.md", "codex >=0.14 only reads ~/.codex/AGENTS.md; instructions.md is silently ignored"},
}

// ValidateConfig validates the concept-based config directory layout.
// Returns (ok, errors).
func ValidateConfig(configDir string) (bool, []string) {
	var errors []string
	loaded := make(map[string]map[string]any)
	mcpDir := filepath.Join(configDir, "mcp")

	// ── MCP files ────────────────────────────────────────────────────
	for _, filename := range mcpFiles {
		path := filepath.Join(mcpDir, filename)
		if _, err := os.Stat(path); os.IsNotExist(err) {
			errors = append(errors, fmt.Sprintf("missing file: %s", path))
			continue
		}
		data, err := loadJSON(path)
		if err != nil {
			errors = append(errors, fmt.Sprintf("invalid json in %s: %v", path, err))
			continue
		}
		// Basic schema validation
		if schemaErr := validateMCPSchema(filename, data); schemaErr != "" {
			errors = append(errors, fmt.Sprintf("schema error in %s: %s", path, schemaErr))
			continue
		}
		loaded[filename] = data
	}

	// ── Optional split config files ──────────────────────────────────
	optionalConfigs := []struct {
		path string
		key  string
	}{
		{filepath.Join(configDir, "rules", "config.json"), "rules/config.json"},
		{filepath.Join(configDir, "hooks", "config.json"), "hooks/config.json"},
		{filepath.Join(configDir, "commands", "config.json"), "commands/config.json"},
		{filepath.Join(configDir, "ignore.json"), "ignore.json"},
	}
	for _, cfg := range optionalConfigs {
		if _, err := os.Stat(cfg.path); os.IsNotExist(err) {
			continue
		}
		data, err := loadJSON(cfg.path)
		if err != nil {
			errors = append(errors, fmt.Sprintf("invalid json in %s: %v", cfg.path, err))
			continue
		}
		// Structural validation
		if schemaErrs := validateOptionalConfig(cfg.key, data); len(schemaErrs) > 0 {
			for _, se := range schemaErrs {
				errors = append(errors, fmt.Sprintf("schema error in %s: %s", cfg.path, se))
			}
			continue
		}
		loaded[cfg.key] = data
	}

	// ── Cross-file checks (MCP) ─────────────────────────────────────
	if len(errors) == 0 {
		if servers, ok := loaded["servers.json"]; ok {
			if profiles, ok := loaded["profiles.json"]; ok {
				if compat, ok := loaded["compat.json"]; ok {
					errors = append(errors, crossCheckMCP(servers, profiles, compat)...)
				}
			}
		}
	}

	// ── Cross-file checks (content) ─────────────────────────────────

	// Build set of known agent names (canonical + aliases) for validation.
	// The agent registry is a machine-global resource (~/.config/agentctl/agents),
	// NOT config-dir-local: engine/skills/content always load the global registry,
	// so validate must read the same source or enabled/disabled state would
	// diverge between validation and execution.
	registry := agents.LoadAgentRegistry("")
	aliasMap := agents.BuildAliasMap(registry)
	disabledNames := agents.DisabledNames(registry)
	knownAgents := make(map[string]bool)
	for name := range registry {
		knownAgents[name] = true
	}
	for alias := range aliasMap {
		knownAgents[alias] = true
	}

	home := tx.HomeDir()
	rulesSeenTargets := make(map[string]string)
	rulesDir := filepath.Join(configDir, "rules")

	if rulesCfg, ok := loaded["rules/config.json"]; ok {
		agentsMap := tx.GetMap(rulesCfg, "agents")
		for agent, val := range agentsMap {
			if !knownAgents[agent] {
				errors = append(errors, fmt.Sprintf("rules/config.json: unknown agent '%s'", agent))
			}
			ruleCfg, ok := val.(map[string]any)
			if !ok {
				continue
			}
			// Check compose source files exist
			if compose, ok := ruleCfg["compose"].([]any); ok {
				for _, item := range compose {
					if filename, ok := item.(string); ok {
						srcPath := filepath.Join(rulesDir, filename)
						if _, err := os.Stat(srcPath); os.IsNotExist(err) {
							errors = append(errors, fmt.Sprintf("rules/config.json agent '%s': compose file not found: %s", agent, filename))
						}
					}
				}
			}
			target := tx.GetString(ruleCfg, "target", "")
			resolved := resolveForValidation(target)
			if !strings.HasPrefix(resolved, home+string(filepath.Separator)) && resolved != home {
				errors = append(errors, fmt.Sprintf("rules/config.json agent '%s': target escapes home: %s", agent, target))
			}
			// Consumption-convention check: a compose that succeeds is not
			// necessarily read — some targets are filenames the tool no
			// longer honors. Skip disabled agents so stale entries never
			// block decommissioning.
			if !disabledNames[strings.ToLower(agent)] {
				for _, conv := range staleTargetConventions {
					if resolved == resolveForValidation(conv.Path) {
						errors = append(errors, fmt.Sprintf("rules/config.json agent '%s': stale target %s — %s", agent, target, conv.Hint))
					}
				}
			}
			signature := rulesAliasSignature(ruleCfg)
			if seenSignature, ok := rulesSeenTargets[resolved]; ok {
				if seenSignature != signature {
					errors = append(errors, fmt.Sprintf("rules/config.json: duplicate target with different compose %s", target))
				}
			} else {
				rulesSeenTargets[resolved] = signature
			}
		}
	}

	if hooksCfg, ok := loaded["hooks/config.json"]; ok {
		hooksSeenTargets := make(map[string]bool)
		hooksAgents := tx.GetMap(hooksCfg, "agents")
		for agent, val := range hooksAgents {
			if !knownAgents[agent] {
				errors = append(errors, fmt.Sprintf("hooks/config.json: unknown agent '%s'", agent))
			}
			hookCfg, ok := val.(map[string]any)
			if !ok {
				continue
			}
			target := tx.GetString(hookCfg, "target", "")
			resolved := resolveForValidation(target)
			if !strings.HasPrefix(resolved, home+string(filepath.Separator)) && resolved != home {
				errors = append(errors, fmt.Sprintf("hooks/config.json agent '%s': target escapes home: %s", agent, target))
			}
			hooksKey := resolved + "#hooks"
			if hooksSeenTargets[hooksKey] {
				errors = append(errors, fmt.Sprintf("hooks/config.json: duplicate hooks target %s", target))
			}
			hooksSeenTargets[hooksKey] = true
		}
	}

	// M1: validate commands targets are under $HOME
	if commandsCfg, ok := loaded["commands/config.json"]; ok {
		cmdsAgents := tx.GetMap(commandsCfg, "agents")
		for agent, val := range cmdsAgents {
			if !knownAgents[agent] {
				errors = append(errors, fmt.Sprintf("commands/config.json: unknown agent '%s'", agent))
			}
			cmdCfg, ok := val.(map[string]any)
			if !ok {
				continue
			}
			target := tx.GetString(cmdCfg, "target_dir", "")
			if target == "" {
				errors = append(errors, fmt.Sprintf("commands/config.json agent '%s': empty target_dir", agent))
				continue
			}
			resolved := resolveForValidation(target)
			if !strings.HasPrefix(resolved, home+string(filepath.Separator)) && resolved != home {
				errors = append(errors, fmt.Sprintf("commands/config.json agent '%s': target_dir escapes home: %s", agent, target))
			}
		}
	}

	// M1: validate ignore targets are under $HOME
	if ignoreCfg, ok := loaded["ignore.json"]; ok {
		ignAgents := tx.GetMap(ignoreCfg, "agents")
		for agent, val := range ignAgents {
			if !knownAgents[agent] {
				errors = append(errors, fmt.Sprintf("ignore.json: unknown agent '%s'", agent))
			}
			ignCfg, ok := val.(map[string]any)
			if !ok {
				continue
			}
			target := tx.GetString(ignCfg, "target", "")
			if target == "" {
				errors = append(errors, fmt.Sprintf("ignore.json agent '%s': empty target", agent))
				continue
			}
			resolved := resolveForValidation(target)
			if !strings.HasPrefix(resolved, home+string(filepath.Separator)) && resolved != home {
				errors = append(errors, fmt.Sprintf("ignore.json agent '%s': target escapes home: %s", agent, target))
			}
		}
	}

	return len(errors) == 0, errors
}

func rulesAliasSignature(ruleCfg map[string]any) string {
	compose := tx.GetStringSlice(ruleCfg, "compose")
	separator := tx.GetString(ruleCfg, "separator", "\n\n")
	data, _ := json.Marshal(map[string]any{
		"compose":   compose,
		"separator": separator,
	})
	return string(data)
}

// validHooksFormats lists the accepted hooks format values.
var validHooksFormats = map[string]bool{
	"claude_hooks": true,
	"codex_hooks":  true,
	"gemini_hooks": true,
	"codex_notify": true,
}

// validateOptionalConfig performs structural validation on optional config files.
// Returns a list of validation error messages (empty if valid).
func validateOptionalConfig(key string, data map[string]any) []string {
	switch key {
	case "rules/config.json":
		return validateRulesSchema(data)
	case "hooks/config.json":
		return validateHooksSchema(data)
	case "commands/config.json":
		return validateCommandsSchema(data)
	case "ignore.json":
		return validateIgnoreSchema(data)
	}
	return nil
}

func validateRulesSchema(data map[string]any) []string {
	var errs []string
	agents, ok := data["agents"]
	if !ok {
		errs = append(errs, "missing required key: agents")
		return errs
	}
	agentsMap, ok := agents.(map[string]any)
	if !ok {
		errs = append(errs, "agents must be an object")
		return errs
	}
	for name, val := range agentsMap {
		agentCfg, ok := val.(map[string]any)
		if !ok {
			errs = append(errs, fmt.Sprintf("agent '%s': expected object", name))
			continue
		}
		if _, ok := agentCfg["compose"]; !ok {
			errs = append(errs, fmt.Sprintf("agent '%s': missing required key: compose", name))
		} else if _, ok := agentCfg["compose"].([]any); !ok {
			errs = append(errs, fmt.Sprintf("agent '%s': compose must be an array", name))
		}
		if _, ok := agentCfg["target"]; !ok {
			errs = append(errs, fmt.Sprintf("agent '%s': missing required key: target", name))
		} else if _, ok := agentCfg["target"].(string); !ok {
			errs = append(errs, fmt.Sprintf("agent '%s': target must be a string", name))
		}
	}
	return errs
}

func validateHooksSchema(data map[string]any) []string {
	var errs []string
	agents, ok := data["agents"]
	if !ok {
		errs = append(errs, "missing required key: agents")
		return errs
	}
	agentsMap, ok := agents.(map[string]any)
	if !ok {
		errs = append(errs, "agents must be an object")
		return errs
	}
	for name, val := range agentsMap {
		agentCfg, ok := val.(map[string]any)
		if !ok {
			errs = append(errs, fmt.Sprintf("agent '%s': expected object", name))
			continue
		}
		if _, ok := agentCfg["target"]; !ok {
			errs = append(errs, fmt.Sprintf("agent '%s': missing required key: target", name))
		} else if _, ok := agentCfg["target"].(string); !ok {
			errs = append(errs, fmt.Sprintf("agent '%s': target must be a string", name))
		}
		if formatRaw, ok := agentCfg["format"]; !ok {
			errs = append(errs, fmt.Sprintf("agent '%s': missing required key: format", name))
		} else if formatStr, ok := formatRaw.(string); !ok {
			errs = append(errs, fmt.Sprintf("agent '%s': format must be a string", name))
		} else if !validHooksFormats[formatStr] {
			errs = append(errs, fmt.Sprintf("agent '%s': format must be one of claude_hooks, codex_hooks, gemini_hooks, codex_notify", name))
		}
	}
	return errs
}

func validateCommandsSchema(data map[string]any) []string {
	var errs []string
	agents, ok := data["agents"]
	if !ok {
		errs = append(errs, "missing required key: agents")
		return errs
	}
	agentsMap, ok := agents.(map[string]any)
	if !ok {
		errs = append(errs, "agents must be an object")
		return errs
	}
	for name, val := range agentsMap {
		agentCfg, ok := val.(map[string]any)
		if !ok {
			errs = append(errs, fmt.Sprintf("agent '%s': expected object", name))
			continue
		}
		if _, ok := agentCfg["target_dir"]; !ok {
			errs = append(errs, fmt.Sprintf("agent '%s': missing required key: target_dir", name))
		} else if _, ok := agentCfg["target_dir"].(string); !ok {
			errs = append(errs, fmt.Sprintf("agent '%s': target_dir must be a string", name))
		}
	}
	return errs
}

func validateIgnoreSchema(data map[string]any) []string {
	var errs []string
	if _, ok := data["patterns"]; !ok {
		errs = append(errs, "missing required key: patterns")
	} else if _, ok := data["patterns"].([]any); !ok {
		errs = append(errs, "patterns must be an array")
	}
	agents, ok := data["agents"]
	if !ok {
		errs = append(errs, "missing required key: agents")
		return errs
	}
	agentsMap, ok := agents.(map[string]any)
	if !ok {
		errs = append(errs, "agents must be an object")
		return errs
	}
	for name, val := range agentsMap {
		agentCfg, ok := val.(map[string]any)
		if !ok {
			errs = append(errs, fmt.Sprintf("agent '%s': expected object", name))
			continue
		}
		if _, ok := agentCfg["target"]; !ok {
			errs = append(errs, fmt.Sprintf("agent '%s': missing required key: target", name))
		} else if _, ok := agentCfg["target"].(string); !ok {
			errs = append(errs, fmt.Sprintf("agent '%s': target must be a string", name))
		}
	}
	return errs
}

func loadJSON(path string) (map[string]any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var result map[string]any
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, err
	}
	return result, nil
}

func resolveForValidation(path string) string {
	expanded := tx.ExpandUser(path)
	abs, err := filepath.Abs(expanded)
	if err != nil {
		return expanded
	}
	return abs
}

func validateMCPSchema(filename string, data map[string]any) string {
	// Check required meta fields
	for _, field := range []string{"schema_version", "generated_at", "managed_by"} {
		if _, ok := data[field]; !ok {
			return fmt.Sprintf("missing required field: %s", field)
		}
	}

	switch filename {
	case "servers.json":
		if servers, ok := data["servers"]; ok {
			if _, ok := servers.(map[string]any); !ok {
				return "servers must be an object"
			}
		}
	case "profiles.json":
		if agents, ok := data["agents"]; ok {
			if _, ok := agents.(map[string]any); !ok {
				return "agents must be an object"
			}
		}
	case "compat.json":
		// legacy_enabled should be bool
		if le, ok := data["legacy_enabled"]; ok {
			if _, ok := le.(bool); !ok {
				return "legacy_enabled must be a boolean"
			}
		}
	}
	return ""
}

func crossCheckMCP(servers, profiles, compat map[string]any) []string {
	var errors []string

	serverSpecs := tx.GetMap(servers, "servers")
	if serverSpecs == nil {
		serverSpecs = make(map[string]any)
	}
	serverNames := make(map[string]bool)
	for name := range serverSpecs {
		serverNames[name] = true
	}

	// Check profiles reference valid servers
	profilesAgents := tx.GetMap(profiles, "agents")
	for agent, val := range profilesAgents {
		profile, ok := val.(map[string]any)
		if !ok {
			continue
		}
		for _, serverName := range tx.GetStringSlice(profile, "servers") {
			if !serverNames[serverName] {
				errors = append(errors, fmt.Sprintf(
					"profiles.json references unknown server '%s' in agent '%s'",
					serverName, agent,
				))
			}
		}
	}

	// Check compat constraints
	legacyEnabled := tx.GetBool(compat, "legacy_enabled", true)
	if !legacyEnabled {
		pam := tx.GetMap(compat, "profilesPerAgent_map")
		dm := tx.GetMap(compat, "disabled_map")
		if len(pam) > 0 || len(dm) > 0 {
			errors = append(errors, "compat.json invalid: legacy_enabled=false requires empty profilesPerAgent_map and disabled_map")
		}
	}

	return errors
}
