package content

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	agentreg "agentctl/internal/agents"
	"agentctl/internal/tx"
)

// ── Template ─────────────────────────────────────────────────────────

// templateSub replaces {{agent}} with the agent name.
func templateSub(s, agent string) string {
	return strings.ReplaceAll(s, "{{agent}}", agent)
}

// ── Hooks adapters ───────────────────────────────────────────────────

// hookAdapter describes how a hook format maps to its file injection.
type hookAdapter struct {
	InjectKey string
	FileType  string // "json" or "toml"
}

// hooksAdapters maps format name to adapter metadata.
var hooksAdapters = map[string]hookAdapter{
	"claude_hooks": {InjectKey: "hooks", FileType: "json"},
	"codex_hooks":  {InjectKey: "hooks", FileType: "json"},
	"gemini_hooks": {InjectKey: "hooks", FileType: "json"},
	"codex_notify": {InjectKey: "notify", FileType: "toml"},
}

// buildHooksClaude builds the Claude Code / Gemini hooks structure from config.
// Returns a map[string]any suitable for JSON injection.
// For gemini_hooks format, also passes through "matcher" field.
func buildHooksClaude(agent string, hookCfg map[string]any) map[string]any {
	events := tx.GetMap(hookCfg, "events")
	if events == nil {
		return map[string]any{}
	}

	format := tx.GetString(hookCfg, "format", "")

	result := make(map[string]any)
	for eventName, entriesRaw := range events {
		entries, ok := entriesRaw.([]any)
		if !ok {
			continue
		}
		hooksList := make([]any, 0, len(entries))
		for _, entryRaw := range entries {
			entry, ok := entryRaw.(map[string]any)
			if !ok {
				continue
			}
			hook := map[string]any{
				"type":    tx.GetString(entry, "type", "command"),
				"command": templateSub(tx.GetString(entry, "command", ""), agent),
			}
			if timeout, ok := entry["timeout"]; ok {
				hook["timeout"] = timeout
			}
			if statusMessage := tx.GetString(entry, "statusMessage", ""); statusMessage != "" {
				hook["statusMessage"] = statusMessage
			}
			wrapper := map[string]any{
				"hooks": []any{hook},
			}
			// Gemini CLI requires "matcher" on each hook group
			if format == "gemini_hooks" {
				matcher := tx.GetString(entry, "matcher", "*")
				wrapper["matcher"] = matcher
			}
			hooksList = append(hooksList, wrapper)
		}
		result[eventName] = hooksList
	}
	return result
}

// buildHooksCodex builds the Codex notify array from config.
func buildHooksCodex(agent string, hookCfg map[string]any) []string {
	notifyRaw := tx.GetStringSlice(hookCfg, "notify")
	if notifyRaw == nil {
		return []string{}
	}
	result := make([]string, len(notifyRaw))
	for i, part := range notifyRaw {
		result[i] = templateSub(part, agent)
	}
	return result
}

// mergeUnmanagedHookEvents preserves host-managed event groups while letting
// agentctl fully replace every event declared in its own config.
func mergeUnmanagedHookEvents(current, desired map[string]any, preserve bool) map[string]any {
	if !preserve {
		return desired
	}
	merged := make(map[string]any, len(current)+len(desired))
	for event, hooks := range current {
		merged[event] = hooks
	}
	for event, hooks := range desired {
		merged[event] = hooks
	}
	return merged
}

// ── Config loading ───────────────────────────────────────────────────

// loadHooksConfig loads hooks/config.json from configDir.
func loadHooksConfig(configDir string) (map[string]any, error) {
	path := filepath.Join(configDir, "hooks", "config.json")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return map[string]any{"agents": map[string]any{}}, nil
	}
	cfg, err := tx.ReadJSON(path)
	if err != nil {
		return nil, fmt.Errorf("hooks config: %w", err)
	}
	if err := validateHooksConfig(cfg); err != nil {
		return nil, fmt.Errorf("hooks config validation: %w", err)
	}
	return cfg, nil
}

// ── Config validation ────────────────────────────────────────────────

// validateHooksConfig validates the structure of hooks config, including
// format-specific constraints (events vs notify).
func validateHooksConfig(cfg map[string]any) error {
	agents := tx.GetMap(cfg, "agents")
	if agents == nil {
		return nil
	}
	for name, val := range agents {
		agentCfg, ok := val.(map[string]any)
		if !ok {
			return fmt.Errorf("agent %q: expected object", name)
		}
		// "target" and "format" may come from the agent's TOML instead, so their
		// absence here is not an error; resolveHooksSpec reports the case where
		// neither source supplies them. A format that *is* written here must
		// still name a real adapter.
		format := tx.GetString(agentCfg, "format", "")
		if format != "" {
			if _, ok := hooksAdapters[format]; !ok {
				return fmt.Errorf("agent %q: unknown hooks format: %s", name, format)
			}
		}
		// Model constraint: codex_notify requires notify, others require events
		if format == "codex_notify" {
			events := tx.GetMap(agentCfg, "events")
			if events != nil && len(events) > 0 {
				return fmt.Errorf("agent %q: codex_notify format must use 'notify', not 'events'", name)
			}
			notify := tx.GetStringSlice(agentCfg, "notify")
			if len(notify) == 0 {
				return fmt.Errorf("agent %q: codex_notify format requires 'notify' list", name)
			}
		} else {
			notify := tx.GetStringSlice(agentCfg, "notify")
			if len(notify) > 0 {
				return fmt.Errorf("agent %q: %s format must use 'events', not 'notify'", name, format)
			}
		}
	}
	return nil
}

// ── Spec resolution ──────────────────────────────────────────────────

// hooksSpec is one agent's resolved hooks plan.
type hooksSpec struct {
	Target string
	Format string
	Cfg    map[string]any // the config entry, carrying events and preserve flags
}

// resolveHooksSpec merges an agent's registry declaration with its hooks config
// entry. Plan and Apply both resolve through here so they cannot disagree.
//
// takes is false when there is nothing to inject. Hook events are only ever
// declared in the config: the write-back command belongs to kg-memory-mcp, and
// generating it here would bake another tool's CLI into agentctl — including for
// the agents that tool does not support, where the generated command would just
// fail. So an agent with no entry receives no hooks, and the case that actually
// matters (an agent declaring memory = "rw" with no write-back path anywhere) is
// reported by validation instead.
func resolveHooksSpec(defn agentreg.AgentDefinition, override map[string]any) (hooksSpec, bool, error) {
	if len(tx.GetMap(override, "events")) == 0 {
		return hooksSpec{}, false, nil
	}

	target := defn.HooksTarget
	if raw := tx.GetString(override, "target", ""); raw != "" {
		resolved, err := resolvePath(raw)
		if err != nil {
			return hooksSpec{}, false, err
		}
		target = resolved
	}
	if target == "" {
		return hooksSpec{}, false, fmt.Errorf(
			"agent %q: hook events declared but no target — set [hooks] target in the agent TOML", defn.Name)
	}

	format := defn.ResolveHooksFormat(tx.GetString(override, "format", ""))
	if _, known := hooksAdapters[format]; !known {
		return hooksSpec{}, false, fmt.Errorf("unknown hooks format: %s", format)
	}

	return hooksSpec{Target: target, Format: format, Cfg: override}, true, nil
}

// ── Apply ────────────────────────────────────────────────────────────

// applyHookChange injects hooks into the target settings file (JSON or TOML).
//
// It resolves the same spec Plan did, so what gets injected is what was planned.
func applyHookChange(configDir string, hooksCfg map[string]any, agent, path string) error {
	defn, ok := lookupAgent(configDir, agent)
	if !ok {
		// Plan admits unregistered agents from their config entry alone.
		defn = agentreg.AgentDefinition{Name: agent}
	}

	spec, takes, err := resolveHooksSpec(defn, planeOverride(configDir, hooksCfg, defn.Name))
	if err != nil {
		return err
	}
	if !takes {
		return fmt.Errorf("agent %q takes no hooks but a change was planned for it", agent)
	}

	hookCfg := spec.Cfg
	format := spec.Format
	adapter := hooksAdapters[format]

	// Read existing file, preserving all other fields
	var full map[string]any
	if fileExists(path) {
		var readErr error
		if adapter.FileType == "toml" {
			full, readErr = tx.ReadTOML(path)
		} else {
			full, readErr = tx.ReadJSON(path)
		}
		if readErr != nil {
			return fmt.Errorf("reading %s: %w", path, readErr)
		}
	} else {
		full = map[string]any{}
	}

	// Build and inject desired hooks
	if format == "codex_notify" {
		notifySlice := buildHooksCodex(agent, hookCfg)
		// Convert []string to []any for TOML serialization compatibility
		anySlice := make([]any, len(notifySlice))
		for i, s := range notifySlice {
			anySlice[i] = s
		}
		full[adapter.InjectKey] = anySlice
	} else {
		desired := buildHooksClaude(agent, hookCfg)
		current, _ := full[adapter.InjectKey].(map[string]any)
		full[adapter.InjectKey] = mergeUnmanagedHookEvents(
			current,
			desired,
			tx.GetBool(hookCfg, "preserve_unmanaged_events", false),
		)
	}

	// Write back
	if adapter.FileType == "toml" {
		return tx.WriteTOMLAtomic(path, full)
	}
	return tx.WriteJSONAtomic(path, full)
}
