// Package validate provides config validation for agentctl.
package validate

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"agentctl/internal/agents"
	"agentctl/internal/tx"
)

// MCP schema files that must exist.
var mcpFiles = []string{"servers.json", "profiles.json", "compat.json"}
var mcpEnvNameRegex = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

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
		{filepath.Join(configDir, "files", "config.json"), "files/config.json"},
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

	if filesCfg, ok := loaded["files/config.json"]; ok {
		filesDir := filepath.Join(configDir, "files")
		seenTargets := make(map[string]string)
		for name, val := range tx.GetMap(filesCfg, "files") {
			fileCfg, ok := val.(map[string]any)
			if !ok {
				continue
			}

			source := tx.GetString(fileCfg, "source", "")
			resolvedSource, sourceErr := resolveManagedFileSourceForValidation(filesDir, source)
			if sourceErr != nil {
				errors = append(errors, fmt.Sprintf("files/config.json file '%s': %v", name, sourceErr))
			}

			target := tx.GetString(fileCfg, "target", "")
			if target != "" && !filepath.IsAbs(tx.ExpandUser(target)) {
				errors = append(errors, fmt.Sprintf("files/config.json file '%s': target must be absolute or start with ~", name))
				continue
			}
			resolvedTarget := resolveForValidation(target)
			if err := tx.IsUnderHome(resolvedTarget); err != nil {
				errors = append(errors, fmt.Sprintf("files/config.json file '%s': target escapes home: %s", name, target))
			}
			if err := tx.RejectSymlink(resolvedTarget); err != nil {
				errors = append(errors, fmt.Sprintf("files/config.json file '%s': %v", name, err))
			}
			if previous, exists := seenTargets[resolvedTarget]; exists {
				errors = append(errors, fmt.Sprintf("files/config.json: duplicate target %s for '%s' and '%s'", target, previous, name))
			} else {
				seenTargets[resolvedTarget] = name
			}
			if sourceErr == nil && filepath.Clean(resolvedSource) == filepath.Clean(resolvedTarget) {
				errors = append(errors, fmt.Sprintf("files/config.json file '%s': source and target must differ", name))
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

	// Cross-plane capability invariants. Everything above validates one file at a
	// time, which is why a config could be fully "valid" while agents silently
	// went without rules or write-back.
	errors = append(errors, checkCapabilityInvariants(configDir, loaded)...)

	// Warnings are reported but do not fail validation.
	return findingsPass(errors), errors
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
	case "files/config.json":
		return validateFilesSchema(data)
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

func validateFilesSchema(data map[string]any) []string {
	var errs []string
	files, ok := data["files"]
	if !ok {
		return []string{"missing required key: files"}
	}
	filesMap, ok := files.(map[string]any)
	if !ok {
		return []string{"files must be an object"}
	}
	for name, val := range filesMap {
		if strings.TrimSpace(name) == "" {
			errs = append(errs, "file name cannot be empty")
			continue
		}
		fileCfg, ok := val.(map[string]any)
		if !ok {
			errs = append(errs, fmt.Sprintf("file '%s': expected object", name))
			continue
		}
		for _, field := range []string{"source", "target", "mode"} {
			value, exists := fileCfg[field]
			if !exists {
				errs = append(errs, fmt.Sprintf("file '%s': missing required key: %s", name, field))
				continue
			}
			text, isString := value.(string)
			if !isString {
				errs = append(errs, fmt.Sprintf("file '%s': %s must be a string", name, field))
				continue
			}
			if strings.TrimSpace(text) == "" {
				errs = append(errs, fmt.Sprintf("file '%s': %s cannot be empty", name, field))
			}
		}

		if source, ok := fileCfg["source"].(string); ok && source != "" {
			if filepath.IsAbs(source) {
				errs = append(errs, fmt.Sprintf("file '%s': source must be relative to files directory", name))
			} else {
				for _, part := range strings.Split(filepath.Clean(source), string(filepath.Separator)) {
					if part == ".." {
						errs = append(errs, fmt.Sprintf("file '%s': source path traversal", name))
						break
					}
				}
			}
		}

		if mode, ok := fileCfg["mode"].(string); ok && mode != "" {
			parsed, err := strconv.ParseUint(mode, 8, 32)
			if len(mode) != 4 || mode[0] != '0' || err != nil || parsed > 0o777 {
				errs = append(errs, fmt.Sprintf("file '%s': mode must use four octal digits such as 0755", name))
			}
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

func resolveManagedFileSourceForValidation(filesDir, source string) (string, error) {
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
		return "", fmt.Errorf("cannot resolve files directory: %w", err)
	}
	path, err := filepath.Abs(filepath.Join(base, source))
	if err != nil {
		return "", fmt.Errorf("cannot resolve source: %w", err)
	}
	if err := tx.RejectSymlink(path); err != nil {
		return "", err
	}

	baseReal, err := filepath.EvalSymlinks(base)
	if err != nil {
		return "", fmt.Errorf("cannot resolve files directory symlinks: %w", err)
	}
	pathReal, err := filepath.EvalSymlinks(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("source file not found: %s", source)
		}
		return "", fmt.Errorf("cannot resolve source symlinks: %w", err)
	}
	if !strings.HasPrefix(pathReal, baseReal+string(filepath.Separator)) || pathReal == baseReal {
		return "", fmt.Errorf("source escapes files directory: %s", source)
	}
	info, err := os.Stat(pathReal)
	if err != nil {
		return "", fmt.Errorf("cannot stat source: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("source is not a regular file: %s", source)
	}
	return pathReal, nil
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
		if rawServers, ok := data["servers"]; ok {
			servers, ok := rawServers.(map[string]any)
			if !ok {
				return "servers must be an object"
			}
			names := make([]string, 0, len(servers))
			for name := range servers {
				names = append(names, name)
			}
			sort.Strings(names)
			for _, name := range names {
				spec, ok := servers[name].(map[string]any)
				if !ok {
					return fmt.Sprintf("server '%s' must be an object", name)
				}
				if specErr := validateMCPServerSpec("server '"+name+"'", spec); specErr != "" {
					return specErr
				}
			}
		}
		if policyErr := validateMCPServerPolicies(data); policyErr != "" {
			return policyErr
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

func validateMCPServerSpec(context string, spec map[string]any) string {
	transport := "stdio"
	if rawTransport, exists := spec["transport"]; exists {
		value, ok := rawTransport.(string)
		if !ok || (value != "stdio" && value != "streamable_http") {
			return context + ": transport must be stdio or streamable_http"
		}
		transport = value
	}

	if rawEnabled, exists := spec["enabled"]; exists {
		if _, ok := rawEnabled.(bool); !ok {
			return context + ": enabled must be a boolean"
		}
	}
	if rawCwd, exists := spec["cwd"]; exists {
		if _, ok := rawCwd.(string); !ok {
			return context + ": cwd must be a string"
		}
	}

	if transport == "stdio" {
		for _, field := range []string{"url", "headers", "bearerTokenEnvRef"} {
			if _, exists := spec[field]; exists {
				return fmt.Sprintf("%s: %s is only allowed for streamable_http servers", context, field)
			}
		}
		return ""
	}

	rawURL, ok := spec["url"].(string)
	parsedURL, parseErr := url.Parse(rawURL)
	if !ok || strings.TrimSpace(rawURL) == "" || parseErr != nil ||
		(parsedURL.Scheme != "http" && parsedURL.Scheme != "https") || parsedURL.Host == "" || parsedURL.User != nil {
		return context + ": url must be an absolute HTTP(S) URL"
	}

	for _, field := range []string{"command", "args", "env", "envRef"} {
		if _, exists := spec[field]; exists {
			return fmt.Sprintf("%s: %s is not allowed for streamable_http servers", context, field)
		}
	}

	if rawHeaders, exists := spec["headers"]; exists {
		headers, ok := rawHeaders.(map[string]any)
		if !ok {
			return context + ": headers must contain string keys and values"
		}
		for name, rawValue := range headers {
			if strings.TrimSpace(name) == "" {
				return context + ": headers must contain string keys and values"
			}
			if _, ok := rawValue.(string); !ok {
				return context + ": headers must contain string keys and values"
			}
			if strings.EqualFold(strings.TrimSpace(name), "authorization") {
				return context + ": Authorization header is not allowed; use bearerTokenEnvRef"
			}
		}
	}

	hasBearerRef := false
	if rawBearerRef, exists := spec["bearerTokenEnvRef"]; exists {
		bearerRef, ok := rawBearerRef.(string)
		if !ok || !mcpEnvNameRegex.MatchString(bearerRef) {
			return context + ": bearerTokenEnvRef must be an environment variable name"
		}
		hasBearerRef = true
	}
	if hasBearerRef && parsedURL.Scheme == "http" && !isMCPLoopbackHost(parsedURL.Hostname()) {
		return context + ": authenticated streamable_http requires HTTPS unless the host is loopback"
	}

	return ""
}

func isMCPLoopbackHost(host string) bool {
	normalized := strings.TrimSuffix(strings.ToLower(host), ".")
	if normalized == "localhost" {
		return true
	}
	ip := net.ParseIP(normalized)
	if ip == nil {
		return false
	}
	if ipv4 := ip.To4(); ipv4 != nil {
		return ipv4[0] == 127
	}
	return ip.Equal(net.IPv6loopback)
}

func validateMCPServerSpecForAgent(context, _ string, spec map[string]any) string {
	return validateMCPServerSpec(context, spec)
}

func cloneMCPValidationValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			out[key] = cloneMCPValidationValue(item)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for index, item := range typed {
			out[index] = cloneMCPValidationValue(item)
		}
		return out
	default:
		return value
	}
}

func mergeMCPValidationSpec(destination, source map[string]any) {
	for key, value := range source {
		sourceMap, sourceIsMap := value.(map[string]any)
		destinationMap, destinationIsMap := destination[key].(map[string]any)
		if sourceIsMap && destinationIsMap {
			mergeMCPValidationSpec(destinationMap, sourceMap)
			continue
		}
		destination[key] = cloneMCPValidationValue(value)
	}
}

func mcpValidationTransport(spec map[string]any) string {
	transport := tx.GetString(spec, "transport", "stdio")
	if transport == "" {
		return "stdio"
	}
	return transport
}

func clearMCPValidationTransportFields(spec, override map[string]any) {
	overrideTransport, explicitlySet := override["transport"].(string)
	if !explicitlySet || overrideTransport == mcpValidationTransport(spec) {
		return
	}

	switch overrideTransport {
	case "stdio":
		for _, field := range []string{"url", "headers", "bearerTokenEnvRef"} {
			delete(spec, field)
		}
	case "streamable_http":
		for _, field := range []string{"command", "args", "env", "envRef"} {
			delete(spec, field)
		}
	}
}

func effectiveMCPValidationSpec(base, override map[string]any) map[string]any {
	effective, _ := cloneMCPValidationValue(base).(map[string]any)
	clearMCPValidationTransportFields(effective, override)
	mergeMCPValidationSpec(effective, override)
	return effective
}

func containsMCPString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func validateMCPServerPolicies(data map[string]any) string {
	rawPolicies, exists := data["policies"]
	if !exists {
		return ""
	}
	policies, ok := rawPolicies.(map[string]any)
	if !ok {
		return "policies must be an object"
	}

	allowed := map[string]bool{
		"forbid_authorization_headers_in_args": true,
		"forbid_envref_in_args":                true,
	}
	var unknown []string
	for key := range policies {
		if !allowed[key] {
			unknown = append(unknown, key)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return fmt.Sprintf("unsupported MCP policy: %s", unknown[0])
	}
	for key := range allowed {
		if value, exists := policies[key]; exists {
			if _, ok := value.(bool); !ok {
				return fmt.Sprintf("MCP policy %s must be a boolean", key)
			}
		}
	}

	forbidAuthorization := tx.GetBool(policies, "forbid_authorization_headers_in_args", false)
	forbidEnvRef := tx.GetBool(policies, "forbid_envref_in_args", false)
	if !forbidAuthorization && !forbidEnvRef {
		return ""
	}

	servers := tx.GetMap(data, "servers")
	names := make([]string, 0, len(servers))
	for name := range servers {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		spec, ok := servers[name].(map[string]any)
		if !ok {
			continue
		}
		if policyErr := validateMCPArgPolicySpec("server '"+name+"'", spec, forbidAuthorization, forbidEnvRef); policyErr != "" {
			return policyErr
		}
	}
	return ""
}

func validateMCPArgPolicySpec(context string, spec map[string]any, forbidAuthorization, forbidEnvRef bool) string {
	args := tx.GetStringSlice(spec, "args")
	if forbidAuthorization {
		for _, arg := range args {
			compact := strings.ToLower(strings.Join(strings.Fields(arg), ""))
			if strings.Contains(compact, "authorization:") {
				return context + ": Authorization headers are forbidden in args"
			}
		}
	}
	if forbidEnvRef {
		for _, key := range tx.GetStringSlice(spec, "envRef") {
			for _, arg := range args {
				if mcpArgReferencesEnv(arg, key) {
					return fmt.Sprintf("%s: envRef '%s' is forbidden in args", context, key)
				}
			}
		}
	}
	return ""
}

func mcpArgReferencesEnv(arg, key string) bool {
	if key == "" {
		return false
	}
	if strings.Contains(arg, "${"+key+"}") {
		return true
	}

	needle := "$" + key
	for searchFrom := 0; searchFrom < len(arg); {
		relative := strings.Index(arg[searchFrom:], needle)
		if relative < 0 {
			return false
		}
		start := searchFrom + relative
		end := start + len(needle)
		if end == len(arg) || !isShellVariableNameByte(arg[end]) {
			return true
		}
		searchFrom = end
	}
	return false
}

func isShellVariableNameByte(value byte) bool {
	return value == '_' || value >= 'A' && value <= 'Z' || value >= 'a' && value <= 'z' || value >= '0' && value <= '9'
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

	agentNamesForSpecValidation := make([]string, 0, len(profilesAgents))
	for agent := range profilesAgents {
		agentNamesForSpecValidation = append(agentNamesForSpecValidation, agent)
	}
	sort.Strings(agentNamesForSpecValidation)
	for _, agent := range agentNamesForSpecValidation {
		profile := tx.GetMap(profilesAgents, agent)
		overrides := tx.GetMap(profile, "overrides")
		assignedServers := append([]string(nil), tx.GetStringSlice(profile, "servers")...)
		sort.Strings(assignedServers)
		for _, serverName := range assignedServers {
			serverProfile := tx.GetMap(tx.GetMap(profiles, "servers"), serverName)
			if containsMCPString(tx.GetStringSlice(serverProfile, "disabled_for"), agent) {
				continue
			}
			base := tx.GetMap(serverSpecs, serverName)
			override := tx.GetMap(overrides, serverName)
			if base == nil {
				continue
			}
			if override == nil {
				override = map[string]any{}
			}
			effective := effectiveMCPValidationSpec(base, override)
			context := fmt.Sprintf("agent '%s' effective server '%s'", agent, serverName)
			if specErr := validateMCPServerSpecForAgent(context, agent, effective); specErr != "" {
				errors = append(errors, "profiles.json "+specErr)
			}
		}
	}

	policies := tx.GetMap(servers, "policies")
	forbidAuthorization := tx.GetBool(policies, "forbid_authorization_headers_in_args", false)
	forbidEnvRef := tx.GetBool(policies, "forbid_envref_in_args", false)
	if forbidAuthorization || forbidEnvRef {
		agentNames := make([]string, 0, len(profilesAgents))
		for agent := range profilesAgents {
			agentNames = append(agentNames, agent)
		}
		sort.Strings(agentNames)
		for _, agent := range agentNames {
			profile := tx.GetMap(profilesAgents, agent)
			overrides := tx.GetMap(profile, "overrides")
			serverNames := make([]string, 0, len(overrides))
			for serverName := range overrides {
				serverNames = append(serverNames, serverName)
			}
			sort.Strings(serverNames)
			for _, serverName := range serverNames {
				override := tx.GetMap(overrides, serverName)
				base := tx.GetMap(serverSpecs, serverName)
				if override == nil || base == nil {
					continue
				}
				effective := effectiveMCPValidationSpec(base, override)
				context := fmt.Sprintf("agent '%s' override for server '%s'", agent, serverName)
				if policyErr := validateMCPArgPolicySpec(context, effective, forbidAuthorization, forbidEnvRef); policyErr != "" {
					errors = append(errors, "profiles.json "+policyErr)
				}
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
