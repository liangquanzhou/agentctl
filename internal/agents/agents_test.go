package agents

import (
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
)

func fixturesDir() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "testdata", "agents")
}

// ── Builtins ─────────────────────────────────────────────────────────

func TestBuiltinsContainAllAgents(t *testing.T) {
	builtins := builtinAgents()

	expected := []string{"claude-code", "claude-desktop", "claude-3p", "codex", "gemini-cli", "antigravity", "opencode", "openclaw", "smartwork"}
	for _, name := range expected {
		if _, ok := builtins[name]; !ok {
			t.Errorf("builtinAgents() missing expected agent %q", name)
		}
	}

	if len(builtins) != len(expected) {
		t.Errorf("builtinAgents() has %d agents, want %d", len(builtins), len(expected))
	}
}

// ── LoadAgentRegistry ────────────────────────────────────────────────

func TestLoadAgentRegistry_NoTOMLReturnsBuiltins(t *testing.T) {
	// Use a directory that does not exist to get pure builtins.
	registry := LoadAgentRegistry("/nonexistent/agents/dir")

	builtins := builtinAgents()
	if len(registry) != len(builtins) {
		t.Fatalf("registry has %d agents, want %d builtins", len(registry), len(builtins))
	}

	for name := range builtins {
		if _, ok := registry[name]; !ok {
			t.Errorf("registry missing builtin %q", name)
		}
	}
}

func TestLoadAgentRegistry_TOMLOverrideReplacesBuiltin(t *testing.T) {
	registry := LoadAgentRegistry(fixturesDir())

	codex, ok := registry["codex"]
	if !ok {
		t.Fatal("registry missing 'codex' after TOML override")
	}

	// override-codex.toml sets path = "~/.codex-custom/config.toml"
	if codex.MCPPath == "" {
		t.Fatal("codex MCPPath is empty after override")
	}

	// The path should be expanded from ~, containing "codex-custom".
	home := home()
	wantPath := filepath.Join(home, ".codex-custom", "config.toml")
	if codex.MCPPath != wantPath {
		t.Errorf("codex MCPPath = %q, want %q", codex.MCPPath, wantPath)
	}

	// Aliases should be ["cx"] from the override TOML.
	if len(codex.Aliases) != 1 || codex.Aliases[0] != "cx" {
		t.Errorf("codex Aliases = %v, want [cx]", codex.Aliases)
	}
}

func TestLoadAgentRegistry_TOMLAddsNewAgent(t *testing.T) {
	registry := LoadAgentRegistry(fixturesDir())

	cursor, ok := registry["cursor"]
	if !ok {
		t.Fatal("registry missing 'cursor' from cursor.toml")
	}

	if cursor.DisplayOrder != 10 {
		t.Errorf("cursor DisplayOrder = %d, want 10", cursor.DisplayOrder)
	}

	if len(cursor.Aliases) != 1 || cursor.Aliases[0] != "cur" {
		t.Errorf("cursor Aliases = %v, want [cur]", cursor.Aliases)
	}

	wantPath := filepath.Join(home(), ".cursor", "mcp.json")
	if cursor.MCPPath != wantPath {
		t.Errorf("cursor MCPPath = %q, want %q", cursor.MCPPath, wantPath)
	}

	wantSkills := filepath.Join(home(), ".cursor", "skills")
	if cursor.SkillsTarget != wantSkills {
		t.Errorf("cursor SkillsTarget = %q, want %q", cursor.SkillsTarget, wantSkills)
	}
}

func TestLoadAgentRegistry_NonOverriddenBuiltinsPreserved(t *testing.T) {
	registry := LoadAgentRegistry(fixturesDir())

	// Non-overridden builtins should remain unchanged.
	builtins := builtinAgents()
	for _, name := range []string{"claude-code", "claude-desktop", "claude-3p", "gemini-cli", "antigravity", "opencode", "openclaw", "smartwork"} {
		got, ok := registry[name]
		if !ok {
			t.Errorf("registry missing builtin %q", name)
			continue
		}
		want := builtins[name]
		if got.MCPPath != want.MCPPath {
			t.Errorf("%s MCPPath = %q, want %q", name, got.MCPPath, want.MCPPath)
		}
		if got.MCPFileType != want.MCPFileType {
			t.Errorf("%s MCPFileType = %q, want %q", name, got.MCPFileType, want.MCPFileType)
		}
		if got.DisplayOrder != want.DisplayOrder {
			t.Errorf("%s DisplayOrder = %d, want %d", name, got.DisplayOrder, want.DisplayOrder)
		}
	}
}

func TestLoadAgentRegistry_MalformedTOMLSkipped(t *testing.T) {
	tmp := t.TempDir()

	// Write a malformed TOML (missing required agent.name).
	malformedPath := filepath.Join(tmp, "bad.toml")
	os.WriteFile(malformedPath, []byte(`
[mcp]
path = "~/.bad/mcp.json"
`), 0o644)

	registry := LoadAgentRegistry(tmp)

	// Should fall back to builtins only.
	builtins := builtinAgents()
	if len(registry) != len(builtins) {
		t.Errorf("registry has %d agents, want %d builtins (malformed should be skipped)",
			len(registry), len(builtins))
	}

	// The malformed file should not have introduced any extra agent.
	for name := range registry {
		if _, ok := builtins[name]; !ok {
			t.Errorf("registry contains unexpected agent %q from malformed TOML", name)
		}
	}
}

// ── Builder helpers ──────────────────────────────────────────────────

func TestBuildAliasMap_IncludesSelfAndAliases(t *testing.T) {
	registry := LoadAgentRegistry(fixturesDir())
	aliases := BuildAliasMap(registry)

	// Each agent's canonical name maps to itself.
	for name := range registry {
		canonical, ok := aliases[name]
		if !ok {
			t.Errorf("BuildAliasMap missing self-mapping for %q", name)
			continue
		}
		if canonical != name {
			t.Errorf("BuildAliasMap[%q] = %q, want %q", name, canonical, name)
		}
	}

	// Check specific aliases.
	checks := map[string]string{
		"claude":    "claude-code", // builtin alias
		"cowork-3p": "claude-3p",   // builtin alias
		"gemini":    "gemini-cli",  // builtin alias
		"cx":        "codex",       // override alias
		"cur":       "cursor",      // new agent alias
	}
	for alias, wantCanonical := range checks {
		got, ok := aliases[alias]
		if !ok {
			t.Errorf("BuildAliasMap missing alias %q", alias)
			continue
		}
		if got != wantCanonical {
			t.Errorf("BuildAliasMap[%q] = %q, want %q", alias, got, wantCanonical)
		}
	}
}

func TestBuildAgentSpecs_MatchesBuiltins(t *testing.T) {
	builtins := builtinAgents()
	specs := BuildAgentSpecs(builtins)

	if len(specs) != len(builtins) {
		t.Fatalf("BuildAgentSpecs returned %d specs, want %d", len(specs), len(builtins))
	}

	for name, defn := range builtins {
		spec, ok := specs[name]
		if !ok {
			t.Errorf("BuildAgentSpecs missing agent %q", name)
			continue
		}
		if spec.Key != name {
			t.Errorf("spec[%q].Key = %q, want %q", name, spec.Key, name)
		}
		if spec.FileType != defn.MCPFileType {
			t.Errorf("spec[%q].FileType = %q, want %q", name, spec.FileType, defn.MCPFileType)
		}
		if spec.Path != defn.MCPPath {
			t.Errorf("spec[%q].Path = %q, want %q", name, spec.Path, defn.MCPPath)
		}
		if len(spec.PreserveServers) != len(defn.MCPPreserve) {
			t.Errorf("spec[%q].PreserveServers = %v, want %v", name, spec.PreserveServers, defn.MCPPreserve)
		}
	}
}

func TestBuildSkillsTargets_UsesAliasAsKey(t *testing.T) {
	registry := builtinAgents()
	targets := BuildSkillsTargets(registry)

	// claude-code has alias "claude", so key should be "claude".
	if _, ok := targets["claude"]; !ok {
		t.Error("BuildSkillsTargets missing alias-based key 'claude' for claude-code")
	}
	// Canonical name should also be present.
	if _, ok := targets["claude-code"]; !ok {
		t.Error("BuildSkillsTargets missing canonical key 'claude-code'")
	}

	// gemini-cli has alias "gemini".
	if _, ok := targets["gemini"]; !ok {
		t.Error("BuildSkillsTargets missing alias-based key 'gemini' for gemini-cli")
	}
	if _, ok := targets["gemini-cli"]; !ok {
		t.Error("BuildSkillsTargets missing canonical key 'gemini-cli'")
	}

	// codex has no aliases in builtins (empty slice), so key = "codex".
	if _, ok := targets["codex"]; !ok {
		t.Error("BuildSkillsTargets missing key 'codex'")
	}

	// All targets should be non-empty strings.
	for key, dir := range targets {
		if dir == "" {
			t.Errorf("BuildSkillsTargets[%q] is empty", key)
		}
	}
	if _, ok := targets["trae-cn"]; ok {
		t.Error("BuildSkillsTargets must not include removed Trae CN support")
	}
	for _, dir := range targets {
		if strings.Contains(strings.ToLower(dir), "trae-cn") {
			t.Errorf("BuildSkillsTargets retained Trae CN path %q", dir)
		}
	}
}

func TestBuildDisplayOrder_Sorted(t *testing.T) {
	registry := builtinAgents()
	order := BuildDisplayOrder(registry)

	if len(order) != len(registry) {
		t.Fatalf("BuildDisplayOrder returned %d items, want %d", len(order), len(registry))
	}

	// Builtins preserve their relative display order.
	expected := []string{"claude-code", "claude-desktop", "claude-3p", "codex", "gemini-cli", "antigravity", "opencode", "openclaw", "smartwork"}
	for i, name := range expected {
		if order[i] != name {
			t.Errorf("BuildDisplayOrder[%d] = %q, want %q", i, order[i], name)
		}
	}
}

func TestBuildDisplayOrder_WithOverride(t *testing.T) {
	registry := LoadAgentRegistry(fixturesDir())
	order := BuildDisplayOrder(registry)

	// cursor and smartwork both have display_order=10; alphabetical tie-break applies.
	last := order[len(order)-1]
	if last != "smartwork" {
		t.Errorf("BuildDisplayOrder last = %q, want 'smartwork' (display_order=10 tie-break)", last)
	}

	// Verify the result is sorted by display order.
	for i := 1; i < len(order); i++ {
		prevOrder := registry[order[i-1]].DisplayOrder
		currOrder := registry[order[i]].DisplayOrder
		if prevOrder > currOrder {
			t.Errorf("BuildDisplayOrder not sorted: %q (order=%d) before %q (order=%d)",
				order[i-1], prevOrder, order[i], currOrder)
		}
		// If same display order, should be alphabetical.
		if prevOrder == currOrder && order[i-1] > order[i] {
			t.Errorf("BuildDisplayOrder tie-break not alphabetical: %q before %q",
				order[i-1], order[i])
		}
	}

	// Verify all agents are included.
	orderSet := make(map[string]bool)
	for _, name := range order {
		orderSet[name] = true
	}
	for name := range registry {
		if !orderSet[name] {
			t.Errorf("BuildDisplayOrder missing agent %q", name)
		}
	}
}

func TestBuildManagedKeys(t *testing.T) {
	registry := builtinAgents()
	keys := BuildManagedKeys(registry)

	// claude-code should have two managed keys.
	ccKeys := keys["claude-code"]
	sort.Strings(ccKeys)
	if len(ccKeys) != 2 {
		t.Fatalf("claude-code managed keys count = %d, want 2", len(ccKeys))
	}
	wantCC := []string{"mcpServers", "projects.*.mcpServers"}
	sort.Strings(wantCC)
	for i, k := range wantCC {
		if ccKeys[i] != k {
			t.Errorf("claude-code managed_keys[%d] = %q, want %q", i, ccKeys[i], k)
		}
	}

	// codex should have one managed key.
	cxKeys := keys["codex"]
	if len(cxKeys) != 1 || cxKeys[0] != "mcp_servers" {
		t.Errorf("codex managed_keys = %v, want [mcp_servers]", cxKeys)
	}
}

// ── Disabled agents ──────────────────────────────────────────────────

func TestLoadAgentRegistry_DisabledFlag(t *testing.T) {
	registry := LoadAgentRegistry(fixturesDir())

	ghost, ok := registry["ghost"]
	if !ok {
		t.Fatal("registry missing 'ghost' — disabled agents must stay in the catalog")
	}
	if !ghost.Disabled {
		t.Error("ghost should be Disabled (enabled = false in TOML)")
	}
	if cursor := registry["cursor"]; cursor.Disabled {
		t.Error("cursor has no enabled key and must default to enabled")
	}
}

func TestExecutionHelpers_SkipDisabled(t *testing.T) {
	registry := LoadAgentRegistry(fixturesDir())

	if _, ok := BuildAgentSpecs(registry)["ghost"]; ok {
		t.Error("BuildAgentSpecs must skip disabled agents")
	}
	skillsTargets := BuildSkillsTargets(registry)
	if _, ok := skillsTargets["ghost"]; ok {
		t.Error("BuildSkillsTargets must skip disabled agents (canonical key)")
	}
	if _, ok := skillsTargets["gh"]; ok {
		t.Error("BuildSkillsTargets must skip disabled agents (alias key)")
	}
	if _, ok := BuildManagedKeys(registry)["ghost"]; ok {
		t.Error("BuildManagedKeys must skip disabled agents")
	}

	// Catalog-facing helpers keep the full set.
	if _, ok := BuildAliasMap(registry)["ghost"]; !ok {
		t.Error("BuildAliasMap must keep disabled agents (known identity)")
	}
	found := false
	for _, name := range BuildDisplayOrder(registry) {
		if name == "ghost" {
			found = true
		}
	}
	if !found {
		t.Error("BuildDisplayOrder must keep disabled agents (inventory display)")
	}
}

func TestDisabledNames_IncludesAliases(t *testing.T) {
	registry := LoadAgentRegistry(fixturesDir())
	disabled := DisabledNames(registry)
	if !disabled["ghost"] || !disabled["gh"] {
		t.Errorf("DisabledNames should contain canonical name and alias, got %v", disabled)
	}
	if disabled["codex"] {
		t.Error("enabled agent must not appear in DisabledNames")
	}
}

func TestProbeAll_ReportsEnabled(t *testing.T) {
	registry := LoadAgentRegistry(fixturesDir())
	for _, ps := range ProbeAll(registry) {
		if ps.Name == "trae-cn" {
			t.Error("ProbeAll must not include removed Trae CN support")
		}
		if ps.Name == "ghost" && ps.Enabled {
			t.Error("ghost probe should report Enabled=false")
		}
		if ps.Name == "codex" && !ps.Enabled {
			t.Error("codex probe should report Enabled=true")
		}
	}
}

func TestBuildSkillsPreserve(t *testing.T) {
	registry := map[string]AgentDefinition{
		"smartwork": {
			Name:           "smartwork",
			Aliases:        []string{"sw"},
			SkillsPreserve: []string{"smartwork-cli", "ddp", "gws-*"},
		},
		"codex": {
			Name: "codex",
		},
		"disabled-agent": {
			Name:           "disabled-agent",
			Disabled:       true,
			SkillsPreserve: []string{"foo"},
		},
	}
	preserve := BuildSkillsPreserve(registry)
	if len(preserve["smartwork"]) != 3 {
		t.Errorf("expected 3 preserve skills for smartwork, got %v", preserve["smartwork"])
	}
	if len(preserve["sw"]) != 3 {
		t.Errorf("expected 3 preserve skills for alias sw, got %v", preserve["sw"])
	}
	if _, ok := preserve["codex"]; ok {
		t.Errorf("expected no preserve skills for codex, got %v", preserve["codex"])
	}
	if _, ok := preserve["disabled-agent"]; ok {
		t.Errorf("expected disabled agent to be excluded from preserve, got %v", preserve["disabled-agent"])
	}
}
