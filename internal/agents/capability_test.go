package agents

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

// ── Tier catalogue fixture ───────────────────────────────────────────

const (
	testMemoryServer = "memory-server"
	testMemoryRule   = "memory-rule.md"
)

// testTiers builds a catalogue with neutral names. The mechanism under test is
// environment-agnostic — real tier contents live in <configDir>/tiers.json — so
// the fixtures carry no toolchain names either.
func testTiers() *TierTable {
	return &TierTable{
		MemoryServer: testMemoryServer,
		MemoryRule:   testMemoryRule,
		tiers: map[string]TierDefaults{
			"full": {
				RulesCompose: []string{"shared.md", testMemoryRule, "third.md", "fourth.md", "fifth.md", "sixth.md"},
				Skills:       []string{"*"},
				MCPServers:   []string{"server-a", "server-b", "server-c", "server-d", "server-e", "server-f", "server-g", "server-h", testMemoryServer},
			},
			"office": {
				RulesCompose: []string{"shared.md", testMemoryRule, "third.md", "fourth.md"},
				Skills:       []string{"*"},
				MCPServers:   []string{"server-a", "server-b", "server-c", testMemoryServer},
			},
			"minimal": {
				RulesCompose: []string{"shared.md", testMemoryRule},
				MCPServers:   []string{testMemoryServer},
			},
		},
	}
}

// testTierCatalogueBytes serialises testTiers() into the on-disk format, so the
// fixture has one source: an independently written JSON literal would be a
// second declaration of the same thing, which is the very problem this mechanism
// exists to remove.
func testTierCatalogueBytes(t *testing.T) []byte {
	t.Helper()
	table := testTiers()
	tiers := map[string]any{}
	for name, defaults := range table.tiers {
		tiers[name] = map[string]any{
			"rules_compose": defaults.RulesCompose,
			"skills":        defaults.Skills,
			"mcp_servers":   defaults.MCPServers,
		}
	}
	data, err := json.Marshal(map[string]any{
		"memory_carriers": map[string]any{
			"mcp_server": table.MemoryServer,
			"rules_file": table.MemoryRule,
		},
		"tiers": tiers,
	})
	if err != nil {
		t.Fatalf("marshalling tier catalogue: %v", err)
	}
	return data
}

// writeAgentTOML writes a TOML fixture into a temp config dir — agents/ plus the
// tier catalogue beside it — and returns the agents dir, so capability parsing
// can be exercised without touching shared fixtures.
func writeAgentTOML(t *testing.T, body string) string {
	t.Helper()
	configDir := t.TempDir()
	agentsDir := filepath.Join(configDir, "agents")
	if err := os.MkdirAll(agentsDir, 0o755); err != nil {
		t.Fatalf("creating agents dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(agentsDir, "probe.toml"), []byte(body), 0o600); err != nil {
		t.Fatalf("writing fixture: %v", err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "tiers.json"), testTierCatalogueBytes(t), 0o600); err != nil {
		t.Fatalf("writing tier catalogue: %v", err)
	}
	return agentsDir
}

// ── Tier tables ──────────────────────────────────────────────────────

// Builtins must NOT carry a tier. Tier names and contents belong to a config
// dir's catalogue, so a builtin default here would either name a tier that a
// given environment never declared, or quietly grant capability nobody asked
// for. Memory mode is different — it is mechanism, with a fixed set of answers.
func TestBuiltinsDeclareNoTierButValidMemory(t *testing.T) {
	for name, defn := range builtinAgents() {
		if defn.CapTier != "" {
			t.Errorf("builtin %q has CapTier = %q, want empty — tiers are declared per config dir",
				name, defn.CapTier)
		}
		if !ValidMemory(defn.CapMemory) {
			t.Errorf("builtin %q has CapMemory = %q, want rw|ro|none", name, defn.CapMemory)
		}
	}
}

func TestDefaultsForTier_KnownTiers(t *testing.T) {
	tests := []struct {
		tier      string
		wantMCP   int
		wantRules int
		wantStar  bool
	}{
		{"full", 9, 6, true},
		{"office", 4, 4, true},
		{"minimal", 1, 2, false},
	}

	for _, tc := range tests {
		defaults, ok := testTiers().Defaults(tc.tier)
		if !ok {
			t.Fatalf("testTiers().Defaults(%q) ok = false, want true", tc.tier)
		}
		if len(defaults.MCPServers) != tc.wantMCP {
			t.Errorf("tier %q has %d MCP servers, want %d", tc.tier, len(defaults.MCPServers), tc.wantMCP)
		}
		if len(defaults.RulesCompose) != tc.wantRules {
			t.Errorf("tier %q has %d rule files, want %d", tc.tier, len(defaults.RulesCompose), tc.wantRules)
		}
		gotStar := len(defaults.Skills) == 1 && defaults.Skills[0] == "*"
		if gotStar != tc.wantStar {
			t.Errorf("tier %q skills = %v, want star = %v", tc.tier, defaults.Skills, tc.wantStar)
		}
	}
}

func TestDefaultsForTier_UnknownTierIsNotOK(t *testing.T) {
	// Both plausible fallbacks are wrong, so an unknown tier must refuse to
	// resolve instead of guessing.
	for _, tier := range []string{"", "bogus", "Full", "data"} {
		if _, ok := testTiers().Defaults(tier); ok {
			t.Errorf("testTiers().Defaults(%q) ok = true, want false", tier)
		}
	}
}

func TestDefaultsForTier_ReturnsCopy(t *testing.T) {
	first, _ := testTiers().Defaults("full")
	first.MCPServers[0] = "mutated"
	first.RulesCompose[0] = "mutated.md"

	second, _ := testTiers().Defaults("full")
	if second.MCPServers[0] == "mutated" || second.RulesCompose[0] == "mutated.md" {
		t.Error("DefaultsForTier leaked the tier table: mutating the result changed later calls")
	}
}

func TestEveryTierCarriesSharedMemory(t *testing.T) {
	// The memory axis subtracts these; every tier must supply them first.
	for _, tier := range testTiers().Names() {
		defaults, _ := testTiers().Defaults(tier)
		if !contains(defaults.MCPServers, testMemoryServer) {
			t.Errorf("tier %q missing %q in MCP servers", tier, testMemoryServer)
		}
		if !contains(defaults.RulesCompose, testMemoryRule) {
			t.Errorf("tier %q missing %q in rules compose", tier, testMemoryRule)
		}
	}
}

// ── ResolveCapability ────────────────────────────────────────────────

func TestResolveCapability_AddAndRemove(t *testing.T) {
	defn := AgentDefinition{
		tiers:           testTiers(),
		CapTier:         "office",
		CapMemory:       MemoryReadWrite,
		CapMCPAdd:       []string{"playwright"},
		CapMCPRemove:    []string{"ews-mcp"},
		CapSkillsAdd:    []string{"extra-skill"},
		CapSkillsRemove: []string{"*"},
	}

	resolved, ok := defn.ResolveCapability()
	if !ok {
		t.Fatal("ResolveCapability ok = false, want true")
	}
	if !contains(resolved.MCPServers, "playwright") {
		t.Errorf("MCP servers = %v, want playwright added", resolved.MCPServers)
	}
	if contains(resolved.MCPServers, "ews-mcp") {
		t.Errorf("MCP servers = %v, want ews-mcp removed", resolved.MCPServers)
	}
	if contains(resolved.Skills, "*") {
		t.Errorf("skills = %v, want the star removed", resolved.Skills)
	}
	if !contains(resolved.Skills, "extra-skill") {
		t.Errorf("skills = %v, want extra-skill added", resolved.Skills)
	}
}

func TestResolveCapability_RemoveBeatsAdd(t *testing.T) {
	// Removal is the last subtraction, so an entry named in both loses.
	defn := AgentDefinition{
		tiers:        testTiers(),
		CapTier:      "minimal",
		CapMemory:    MemoryReadOnly,
		CapMCPAdd:    []string{"playwright"},
		CapMCPRemove: []string{"playwright"},
	}

	resolved, _ := defn.ResolveCapability()
	if contains(resolved.MCPServers, "playwright") {
		t.Errorf("MCP servers = %v, want playwright absent when both added and removed", resolved.MCPServers)
	}
}

func TestResolveCapability_AddIsDeduped(t *testing.T) {
	defn := AgentDefinition{
		tiers:     testTiers(),
		CapTier:   "office",
		CapMemory: MemoryReadWrite,
		CapMCPAdd: []string{"ews-mcp"}, // already in the office tier
	}

	resolved, _ := defn.ResolveCapability()
	count := 0
	for _, name := range resolved.MCPServers {
		if name == "ews-mcp" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("ews-mcp appears %d times, want 1", count)
	}
}

func TestResolveCapability_MemoryNoneStripsSharedMemory(t *testing.T) {
	defn := AgentDefinition{tiers: testTiers(), CapTier: "full", CapMemory: MemoryNone}

	resolved, ok := defn.ResolveCapability()
	if !ok {
		t.Fatal("ResolveCapability ok = false, want true")
	}
	if contains(resolved.MCPServers, testMemoryServer) {
		t.Errorf("MCP servers = %v, want %q stripped for memory=none", resolved.MCPServers, testMemoryServer)
	}
	if contains(resolved.RulesCompose, testMemoryRule) {
		t.Errorf("rules = %v, want %q stripped for memory=none", resolved.RulesCompose, testMemoryRule)
	}
	// The rest of the tier survives.
	if !contains(resolved.MCPServers, "server-a") {
		t.Errorf("MCP servers = %v, want the non-memory servers kept", resolved.MCPServers)
	}
}

func TestResolveCapability_MemoryReadOnlyKeepsSharedMemory(t *testing.T) {
	defn := AgentDefinition{tiers: testTiers(), CapTier: "office", CapMemory: MemoryReadOnly}

	resolved, _ := defn.ResolveCapability()
	if !contains(resolved.MCPServers, testMemoryServer) {
		t.Errorf("MCP servers = %v, want %q kept for memory=ro (reads still work)", resolved.MCPServers, testMemoryServer)
	}
}

func TestResolveCapability_UnsetTierIsNotOK(t *testing.T) {
	defn := AgentDefinition{tiers: testTiers(), CapMemory: MemoryReadWrite}
	if _, ok := defn.ResolveCapability(); ok {
		t.Error("ResolveCapability ok = true for an unset tier, want false")
	}
}

func TestWantsMemoryWriteback(t *testing.T) {
	tests := map[string]bool{
		MemoryReadWrite: true,
		MemoryReadOnly:  false,
		MemoryNone:      false,
	}
	for mode, want := range tests {
		defn := AgentDefinition{tiers: testTiers(), CapTier: "full", CapMemory: mode}
		if got := defn.WantsMemoryWriteback(); got != want {
			t.Errorf("memory %q: WantsMemoryWriteback() = %v, want %v", mode, got, want)
		}
	}
}

// ── Validators ───────────────────────────────────────────────────────

func TestValidTierAndValidMemory(t *testing.T) {
	for _, tier := range []string{"full", "office", "minimal"} {
		if !testTiers().Valid(tier) {
			t.Errorf("testTiers().Valid(%q) = false, want true", tier)
		}
	}
	for _, tier := range []string{"", "data", "FULL"} {
		if testTiers().Valid(tier) {
			t.Errorf("testTiers().Valid(%q) = true, want false", tier)
		}
	}
	for _, mode := range []string{MemoryReadWrite, MemoryReadOnly, MemoryNone} {
		if !ValidMemory(mode) {
			t.Errorf("ValidMemory(%q) = false, want true", mode)
		}
	}
	for _, mode := range []string{"", "read-write", "RW"} {
		if ValidMemory(mode) {
			t.Errorf("ValidMemory(%q) = true, want false", mode)
		}
	}
}

func TestTierNamesSorted(t *testing.T) {
	names := testTiers().Names()
	if !sort.StringsAreSorted(names) {
		t.Errorf("testTiers().Names() = %v, want sorted", names)
	}
	if len(names) != 3 {
		t.Errorf("testTiers().Names() has %d entries, want 3", len(names))
	}
}

// ── TOML parsing ─────────────────────────────────────────────────────

// TestParseTOML_NoCapabilitySectionLeavesTierUnset covers the path a
// TOML-only agent takes (kimi-code is not in builtinAgents, so its capability
// can only come from TOML). A missing section must leave the tier unset for
// validation to report — parseTOML must not error, because an error would make
// LoadAgentRegistry skip the file and silently fall back to a builtin.
func TestParseTOML_NoCapabilitySectionLeavesTierUnset(t *testing.T) {
	dir := writeAgentTOML(t, `
[agent]
name = "tomlonly"
display_order = 30

[mcp]
file_type = "json"
path = "~/.tomlonly/mcp.json"
inject_key = "mcpServers"
managed_keys = ["mcpServers"]
`)

	registry := LoadAgentRegistry(dir)
	defn, ok := registry["tomlonly"]
	if !ok {
		t.Fatal("registry missing 'tomlonly': parseTOML rejected a file with no [capability] section")
	}
	if defn.CapTier != "" {
		t.Errorf("CapTier = %q, want empty so validation can report it", defn.CapTier)
	}
	if defn.CapMemory != MemoryReadWrite {
		t.Errorf("CapMemory = %q, want %q by default", defn.CapMemory, MemoryReadWrite)
	}
	if _, resolvable := defn.ResolveCapability(); resolvable {
		t.Error("ResolveCapability succeeded with an unset tier, want refusal")
	}
}

func TestParseTOML_CapabilitySectionParsed(t *testing.T) {
	dir := writeAgentTOML(t, `
[agent]
name = "tiered"
display_order = 31

[mcp]
file_type = "json"
path = "~/.tiered/mcp.json"
inject_key = "mcpServers"
managed_keys = ["mcpServers"]

[capability]
tier = "office"
memory = "ro"
mcp_add = ["playwright"]
mcp_remove = ["ews-mcp"]
skills_remove = ["email"]
writeback_probe = "~/.tiered/plugin/archive.ts"
`)

	registry := LoadAgentRegistry(dir)
	defn, ok := registry["tiered"]
	if !ok {
		t.Fatal("registry missing 'tiered'")
	}

	if defn.CapTier != "office" {
		t.Errorf("CapTier = %q, want %q", defn.CapTier, "office")
	}
	if defn.CapMemory != MemoryReadOnly {
		t.Errorf("CapMemory = %q, want %q", defn.CapMemory, MemoryReadOnly)
	}
	if len(defn.CapMCPAdd) != 1 || defn.CapMCPAdd[0] != "playwright" {
		t.Errorf("CapMCPAdd = %v, want [playwright]", defn.CapMCPAdd)
	}
	if len(defn.CapMCPRemove) != 1 || defn.CapMCPRemove[0] != "ews-mcp" {
		t.Errorf("CapMCPRemove = %v, want [ews-mcp]", defn.CapMCPRemove)
	}
	if len(defn.CapSkillsRemove) != 1 || defn.CapSkillsRemove[0] != "email" {
		t.Errorf("CapSkillsRemove = %v, want [email]", defn.CapSkillsRemove)
	}

	wantProbe := filepath.Join(home(), ".tiered", "plugin", "archive.ts")
	if defn.WritebackProbe != wantProbe {
		t.Errorf("WritebackProbe = %q, want %q", defn.WritebackProbe, wantProbe)
	}

	resolved, ok := defn.ResolveCapability()
	if !ok {
		t.Fatal("ResolveCapability ok = false, want true")
	}
	if contains(resolved.MCPServers, "ews-mcp") || !contains(resolved.MCPServers, "playwright") {
		t.Errorf("resolved MCP servers = %v, want ews-mcp out and playwright in", resolved.MCPServers)
	}
}

func TestParseTOML_WritebackProbeOutsideHomeRejected(t *testing.T) {
	dir := writeAgentTOML(t, `
[agent]
name = "escaper"
display_order = 32

[mcp]
file_type = "json"
path = "~/.escaper/mcp.json"
inject_key = "mcpServers"
managed_keys = ["mcpServers"]

[capability]
tier = "minimal"
writeback_probe = "/etc/passwd"
`)

	registry := LoadAgentRegistry(dir)
	if _, ok := registry["escaper"]; ok {
		t.Error("registry accepted an agent whose writeback_probe escapes home")
	}
}

// ── Plane derivations ────────────────────────────────────────────────

func TestResolveRulesCompose_TierThenExtra(t *testing.T) {
	defn := AgentDefinition{
		tiers:             testTiers(),
		CapTier:           "minimal",
		CapMemory:         MemoryReadWrite,
		RulesExtraCompose: []string{"agent-specific.md"},
	}

	compose, ok := defn.ResolveRulesCompose()
	if !ok {
		t.Fatal("ResolveRulesCompose ok = false, want true")
	}
	if compose[0] != "shared.md" {
		t.Errorf("compose[0] = %q, want shared.md first", compose[0])
	}
	if last := compose[len(compose)-1]; last != "agent-specific.md" {
		t.Errorf("last entry = %q, want the agent-specific file appended", last)
	}
}

func TestResolveRulesCompose_Dedupes(t *testing.T) {
	// A file already supplied by the tier must not be composed twice.
	defn := AgentDefinition{
		tiers:             testTiers(),
		CapTier:           "minimal",
		CapMemory:         MemoryReadWrite,
		RulesExtraCompose: []string{"shared.md"},
	}

	compose, _ := defn.ResolveRulesCompose()
	count := 0
	for _, name := range compose {
		if name == "shared.md" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("shared.md composed %d times, want 1", count)
	}
}

// The memory axis has to bind both planes equally. extra_compose is appended
// after the tier resolves, so without an explicit subtraction afterwards an
// agent declaring memory = "none" could list memory-kg.md there and get the
// shared-memory discipline back — binding on the MCP side but not on rules.
func TestResolveRulesCompose_MemoryNoneBeatsExtraCompose(t *testing.T) {
	defn := AgentDefinition{
		tiers:             testTiers(),
		CapTier:           "minimal",
		CapMemory:         MemoryNone,
		RulesExtraCompose: []string{testMemoryRule, "agent-specific.md"},
	}

	compose, ok := defn.ResolveRulesCompose()
	if !ok {
		t.Fatal("ResolveRulesCompose ok = false, want true")
	}
	if contains(compose, testMemoryRule) {
		t.Errorf("compose = %v, want %q stripped even when extra_compose lists it", compose, testMemoryRule)
	}
	if !contains(compose, "agent-specific.md") {
		t.Errorf("compose = %v, want the unrelated extra file kept", compose)
	}
}

func TestResolveRulesCompose_UnsetTierIsNotOK(t *testing.T) {
	defn := AgentDefinition{tiers: testTiers(), RulesExtraCompose: []string{"x.md"}}
	if _, ok := defn.ResolveRulesCompose(); ok {
		t.Error("ResolveRulesCompose ok = true for an unset tier, want false")
	}
}

func TestResolveHooksFormat_OverrideWinsElseRegistry(t *testing.T) {
	defn := AgentDefinition{HooksFormat: "codex_hooks"}

	if got := defn.ResolveHooksFormat(""); got != "codex_hooks" {
		t.Errorf("ResolveHooksFormat(\"\") = %q, want the registry declaration", got)
	}
	if got := defn.ResolveHooksFormat("claude_hooks"); got != "claude_hooks" {
		t.Errorf("ResolveHooksFormat(override) = %q, want the override", got)
	}

	none := AgentDefinition{}
	if got := none.ResolveHooksFormat(""); got != "" {
		t.Errorf("ResolveHooksFormat with nothing declared = %q, want empty", got)
	}
}

// ── Registry invariants ──────────────────────────────────────────────

// TestBuiltinsWritebackDeclarationsAreSatisfiable guards the memory axis against
// declaring something the agent cannot do: memory=rw promises conversations get
// written back, so a write-back path must exist — either the agentctl hooks
// plane (target + format) or an agent-native plugin proven by WritebackProbe.
func TestBuiltinsWritebackDeclarationsAreSatisfiable(t *testing.T) {
	for name, defn := range builtinAgents() {
		if !defn.WantsMemoryWriteback() {
			continue
		}
		viaHooks := defn.HooksTarget != "" && defn.HooksFormat != ""
		viaPlugin := defn.WritebackProbe != ""
		if !viaHooks && !viaPlugin {
			t.Errorf("builtin %q declares memory=rw but has no write-back path "+
				"(hooks target+format or writeback_probe)", name)
		}
	}
}

// TestBuiltinsRulesTargetsAreUnique guards against two agents claiming the same
// instruction file, which the content plane rejects at apply time as a duplicate
// target — a collision better caught here than during a release.
func TestBuiltinsRulesTargetsAreUnique(t *testing.T) {
	claimed := make(map[string]string)
	for name, defn := range builtinAgents() {
		if defn.RulesTarget == "" {
			continue
		}
		if owner, taken := claimed[defn.RulesTarget]; taken {
			t.Errorf("agents %q and %q both claim rules target %q", owner, name, defn.RulesTarget)
			continue
		}
		claimed[defn.RulesTarget] = name
	}
}

// ── TOML parsing: rules and hooks targets ────────────────────────────

func TestParseTOML_RulesAndHooksTargets(t *testing.T) {
	dir := writeAgentTOML(t, `
[agent]
name = "targeted"
display_order = 33

[mcp]
file_type = "json"
path = "~/.targeted/mcp.json"
inject_key = "mcpServers"
managed_keys = ["mcpServers"]

[rules]
target = "~/.targeted/AGENTS.md"
extra_compose = ["targeted.md"]

[hooks]
format = "codex_hooks"
target = "~/.targeted/hooks.json"

[capability]
tier = "full"
`)

	registry := LoadAgentRegistry(dir)
	defn, ok := registry["targeted"]
	if !ok {
		t.Fatal("registry missing 'targeted'")
	}

	wantRules := filepath.Join(home(), ".targeted", "AGENTS.md")
	if defn.RulesTarget != wantRules {
		t.Errorf("RulesTarget = %q, want %q", defn.RulesTarget, wantRules)
	}
	wantHooks := filepath.Join(home(), ".targeted", "hooks.json")
	if defn.HooksTarget != wantHooks {
		t.Errorf("HooksTarget = %q, want %q", defn.HooksTarget, wantHooks)
	}
	if len(defn.RulesExtraCompose) != 1 || defn.RulesExtraCompose[0] != "targeted.md" {
		t.Errorf("RulesExtraCompose = %v, want [targeted.md]", defn.RulesExtraCompose)
	}

	compose, ok := defn.ResolveRulesCompose()
	if !ok {
		t.Fatal("ResolveRulesCompose ok = false, want true")
	}
	if last := compose[len(compose)-1]; last != "targeted.md" {
		t.Errorf("composed rules end with %q, want targeted.md", last)
	}
}

func TestParseTOML_RulesTargetOutsideHomeRejected(t *testing.T) {
	dir := writeAgentTOML(t, `
[agent]
name = "escaper2"
display_order = 34

[mcp]
file_type = "json"
path = "~/.escaper2/mcp.json"
inject_key = "mcpServers"
managed_keys = ["mcpServers"]

[rules]
target = "/etc/agents.md"

[capability]
tier = "minimal"
`)

	registry := LoadAgentRegistry(dir)
	if _, ok := registry["escaper2"]; ok {
		t.Error("registry accepted an agent whose rules.target escapes home")
	}
}

// contains reports whether items includes target.
func contains(items []string, target string) bool {
	for _, name := range items {
		if name == target {
			return true
		}
	}
	return false
}
