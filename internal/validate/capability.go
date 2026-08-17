package validate

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"agentctl/internal/agents"
)

// warningPrefix marks a finding that is worth reporting but must not fail
// validation.
const warningPrefix = "warning: "

// findingsPass reports whether a set of findings still counts as valid, i.e.
// every one of them is warning-level.
func findingsPass(findings []string) bool {
	for _, finding := range findings {
		if !strings.HasPrefix(finding, warningPrefix) {
			return false
		}
	}
	return true
}

// checkCapabilityInvariants cross-checks the capability declared in the agent
// registry against what the planes actually configure.
//
// Per-plane schema checks structurally cannot catch this class of problem: every
// plane's config was individually valid while four agents ran with no
// behavioural rules and five with no conversation write-back, because each check
// only ever saw its own file. "Valid" and "correct" diverge exactly here, so
// these checks compare declaration against reality across planes.
func checkCapabilityInvariants(configDir string, loaded map[string]map[string]any) []string {
	agentsDir := filepath.Join(configDir, "agents")
	if _, err := os.Stat(agentsDir); err != nil {
		// This config dir declares no agent registry, so the capability mechanism
		// does not apply to it. Falling back to the builtin defaults here would
		// only produce findings about agents this config dir does not manage.
		return nil
	}

	registry := agents.LoadAgentRegistry(agentsDir)
	alias := agents.BuildAliasMap(registry)

	rulesCfg := loaded["rules/config.json"]
	hooksCfg := loaded["hooks/config.json"]
	profiles := loaded["profiles.json"]
	rulesDir := filepath.Join(configDir, "rules")

	var out []string

	// skills/config.json is not among the files ValidateConfig preloads, so it is
	// read here. A missing file is fine — that plane simply has no overrides — but
	// an unparseable one must be reported rather than silently disabling every
	// skills check below, which is the difference between "no override" and
	// "we could not tell".
	var skillsCfg map[string]any
	skillsPath := filepath.Join(configDir, "skills", "config.json")
	if _, statErr := os.Stat(skillsPath); statErr == nil {
		parsed, parseErr := loadJSON(skillsPath)
		if parseErr != nil {
			out = append(out, fmt.Sprintf(
				"skills/config.json: invalid json (%v) — its capability checks were skipped", parseErr))
		} else {
			skillsCfg = parsed
		}
	}

	names := make([]string, 0, len(registry))
	for name := range registry {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		defn := registry[name]
		if defn.Disabled {
			continue
		}

		if !defn.TierIsDeclared() {
			out = append(out, fmt.Sprintf(
				"agents/%s.toml: [capability] tier is %q, which tiers.json does not declare — set one "+
					"of %v. It has no default because both plausible defaults are wrong: the widest "+
					"tier silently escalates an agent and the narrowest silently strips one",
				name, defn.CapTier, defn.KnownTiers()))
			continue // every check below reads the tier
		}
		if !agents.ValidMemory(defn.CapMemory) {
			out = append(out, fmt.Sprintf(
				"agents/%s.toml: [capability] memory is %q — must be \"rw\", \"ro\" or \"none\"",
				name, defn.CapMemory))
			continue
		}

		resolved, _ := defn.ResolveCapability()

		// The write-back promise must be keepable. This is the invariant that
		// stops the read-only leak: agents that could read shared memory but
		// never wrote to it, so work done in them was invisible everywhere else.
		if defn.WantsMemoryWriteback() && !hasWritebackPath(defn, hooksCfg, alias) {
			out = append(out, fmt.Sprintf(
				"agents/%s.toml: declares memory = \"rw\" but no write-back path exists — add hook "+
					"events for it in hooks/config.json, or point [capability] writeback_probe at the "+
					"plugin that archives its conversations, or declare memory = \"ro\" if the agent "+
					"genuinely cannot write back",
				name))
		}

		// An agent that participates in shared memory needs the server to read it.
		memoryServer, _ := defn.MemoryCarriers()
		if defn.CapMemory != agents.MemoryNone && memoryServer != "" {
			if servers := declaredServers(profiles, name); servers != nil && !containsValue(servers, memoryServer) {
				out = append(out, fmt.Sprintf(
					"agents/%s.toml: declares memory = %q but mcp/profiles.json does not give it %s, "+
						"so it cannot read shared memory",
					name, defn.CapMemory, memoryServer))
			}
		}

		out = append(out, checkRuleFilesExist(name, defn, rulesDir)...)
		out = append(out, checkPlaneMatchesTier(name, memoryServer, resolved, profiles, skillsCfg)...)
	}

	// Plane-side checks: keys that name nothing, name a decommissioned agent, or
	// name the same agent twice. mcp/profiles.json belongs here too — it is keyed
	// by agent exactly like the others, so it accumulates the same stale and
	// duplicate keys.
	for planeName, cfg := range map[string]map[string]any{
		"rules/config.json":  rulesCfg,
		"hooks/config.json":  hooksCfg,
		"skills/config.json": skillsCfg,
		"mcp/profiles.json":  profiles,
	} {
		out = append(out, checkPlaneKeys(planeName, cfg, registry, alias)...)
	}

	sort.Strings(out)
	return out
}

// hasWritebackPath reports whether an agent actually has somewhere its
// conversations get archived: hook events distributed by agentctl, or a
// plugin-shaped path whose existence proves the agent archives on its own.
//
// This checks the fact rather than re-encoding another tool's hardcoded list of
// supported agents, which would just be one more parallel declaration to drift.
func hasWritebackPath(defn agents.AgentDefinition, hooksCfg map[string]any, alias map[string]string) bool {
	if entry := planeEntry(hooksCfg, defn.Name, alias); entry != nil {
		if events, ok := entry["events"].(map[string]any); ok && len(events) > 0 {
			return true
		}
		// notify counts because the codex_notify format has no events — validation
		// of that format requires notify instead — so it is the only way such an
		// agent can express a hook at all. Like the probe below, it shows a hook is
		// configured, not that the command behind it archives anything.
		if notify, ok := entry["notify"].([]any); ok && len(notify) > 0 {
			return true
		}
	}
	if defn.WritebackProbe != "" {
		if _, err := os.Stat(defn.WritebackProbe); err == nil {
			return true
		}
	}
	return false
}

// checkRuleFilesExist reports tier rule files missing from the rules directory.
// The planes skip these rather than failing, so without this they would vanish
// from an agent's instructions with no signal at all.
func checkRuleFilesExist(name string, defn agents.AgentDefinition, rulesDir string) []string {
	if defn.RulesTarget == "" {
		return nil // agent takes no rules (GUI agents keep them in app settings)
	}
	compose, ok := defn.ResolveRulesCompose()
	if !ok {
		return nil
	}
	var out []string
	for _, file := range compose {
		if _, err := os.Stat(filepath.Join(rulesDir, file)); err != nil {
			out = append(out, fmt.Sprintf(
				"%sagents/%s.toml: tier %q composes %s but rules/%s does not exist, so it is silently "+
					"omitted from that agent's instructions",
				warningPrefix, name, defn.CapTier, file, file))
		}
	}
	return out
}

// checkPlaneMatchesTier compares the MCP and skills a plane actually assigns
// against what the tier declares.
//
// Those two planes read their lists directly rather than deriving them from the
// tier, so the tier stays the single declaration by being checked against them
// here — a drifted list gets reported instead of quietly diverging.
func checkPlaneMatchesTier(name, memoryServer string, resolved agents.TierDefaults, profiles, skillsCfg map[string]any) []string {
	var out []string

	if servers := declaredServers(profiles, name); servers != nil {
		if missing := difference(resolved.MCPServers, servers); len(missing) > 0 {
			out = append(out, fmt.Sprintf(
				"%smcp/profiles.json: %s is missing tier servers %s — its capability tier grants them",
				warningPrefix, name, strings.Join(missing, ", ")))
		}
		if extra := difference(servers, resolved.MCPServers); len(extra) > 0 {
			// Deliberately does not just say "use mcp_add": kg-memory shows up here
			// only when memory = "none", and the memory axis subtracts after
			// mcp_add, so adding it back would leave this warning standing forever.
			hint := "declare them in [capability] mcp_add, or drop them here"
			if memoryServer != "" && containsValue(extra, memoryServer) {
				hint = fmt.Sprintf("drop %s here, or change memory to \"ro\"/\"rw\" — "+
					"mcp_add cannot restore it while memory = \"none\"", memoryServer)
			}
			out = append(out, fmt.Sprintf(
				"%smcp/profiles.json: %s has servers its tier does not grant: %s — %s",
				warningPrefix, name, strings.Join(extra, ", "), hint))
		}
	}

	if skills := declaredSkills(skillsCfg, name); skills != nil && len(resolved.Skills) > 0 {
		if !sameSet(skills, resolved.Skills) {
			out = append(out, fmt.Sprintf(
				"%sskills/config.json: %s lists %s but its tier grants %s",
				warningPrefix, name, strings.Join(skills, ", "), strings.Join(resolved.Skills, ", ")))
		}
	}

	return out
}

// checkPlaneKeys reports config keys that name no agent, name a decommissioned
// one, or name the same agent twice under different spellings.
func checkPlaneKeys(planeName string, cfg map[string]any, registry map[string]agents.AgentDefinition, alias map[string]string) []string {
	agentsMap, _ := cfg["agents"].(map[string]any)
	if len(agentsMap) == 0 {
		return nil
	}

	var out []string
	claimed := make(map[string][]string)

	keys := make([]string, 0, len(agentsMap))
	for key := range agentsMap {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	for _, key := range keys {
		canonical, known := alias[strings.ToLower(key)]
		if !known {
			out = append(out, fmt.Sprintf(
				"%s%s: key %q names no registered agent, so it receives no capability-tier defaults "+
					"(it still works from its own values)",
				warningPrefix, planeName, key))
			continue
		}
		if registry[canonical].Disabled {
			out = append(out, fmt.Sprintf(
				"%s%s: key %q belongs to decommissioned agent %q and is no longer distributed",
				warningPrefix, planeName, key, canonical))
			continue
		}
		claimed[canonical] = append(claimed[canonical], key)
	}

	canonicals := make([]string, 0, len(claimed))
	for canonical := range claimed {
		canonicals = append(canonicals, canonical)
	}
	sort.Strings(canonicals)

	for _, canonical := range canonicals {
		if spellings := claimed[canonical]; len(spellings) > 1 {
			// Deliberately an error, unlike the two warnings above: two keys naming
			// one agent means both resolve to the same target, so one of them is
			// silently dead and which one wins depends on map iteration order. A
			// stale or unregistered key merely misses out on defaults; this one
			// makes the config lie about what gets applied.
			out = append(out, fmt.Sprintf(
				"%s: agent %q is configured under several keys (%s) — keep one, the canonical name",
				planeName, canonical, strings.Join(spellings, ", ")))
		}
	}

	return out
}

// ── Small helpers ────────────────────────────────────────────────────

// planeEntry returns a plane config entry for an agent, resolving aliases.
func planeEntry(cfg map[string]any, agent string, alias map[string]string) map[string]any {
	agentsMap, _ := cfg["agents"].(map[string]any)
	for key, raw := range agentsMap {
		canonical, known := alias[strings.ToLower(key)]
		if !known {
			canonical = key
		}
		if canonical != agent {
			continue
		}
		if entry, ok := raw.(map[string]any); ok {
			return entry
		}
	}
	return nil
}

// declaredServers returns the servers profiles.json assigns to an agent, or nil
// when the agent has no profile at all (distinct from an empty list).
func declaredServers(profiles map[string]any, agent string) []string {
	agentsMap, _ := profiles["agents"].(map[string]any)
	profile, ok := agentsMap[agent].(map[string]any)
	if !ok {
		return nil
	}
	raw, present := profile["servers"]
	if !present {
		return nil
	}
	return toStrings(raw)
}

// declaredSkills returns the skills list configured for an agent, or nil.
func declaredSkills(skillsCfg map[string]any, agent string) []string {
	agentsMap, _ := skillsCfg["agents"].(map[string]any)
	entry, ok := agentsMap[agent].(map[string]any)
	if !ok {
		return nil
	}
	raw, present := entry["skills"]
	if !present {
		return nil
	}
	return toStrings(raw)
}

func toStrings(raw any) []string {
	arr, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func containsValue(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}

// difference returns the members of want that are absent from have, sorted.
func difference(want, have []string) []string {
	present := make(map[string]bool, len(have))
	for _, item := range have {
		present[item] = true
	}
	var missing []string
	for _, item := range want {
		if !present[item] {
			missing = append(missing, item)
		}
	}
	sort.Strings(missing)
	return missing
}

func sameSet(a, b []string) bool {
	return len(difference(a, b)) == 0 && len(difference(b, a)) == 0
}
