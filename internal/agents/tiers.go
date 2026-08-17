package agents

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"agentctl/internal/tx"
)

// TierTable is the tier catalogue: which capability each tier grants, loaded
// from <configDir>/tiers.json.
//
// This lives in configuration rather than in this package on purpose. agentctl
// is the distribution mechanism — tiers, override merging, the memory axis — and
// the mechanism is environment-agnostic. Which MCP servers or rule files a tier
// actually grants is a property of one person's toolchain, so hard-coding it here
// would make the tool usable in exactly one environment and would require a
// rebuild to change a list.
type TierTable struct {
	// MemoryServer and MemoryRule name the shared-memory carriers the memory
	// axis subtracts when an agent declares memory = "none". They are
	// environment-specific for the same reason the tiers are.
	MemoryServer string
	MemoryRule   string

	tiers map[string]TierDefaults
}

// TierDefaults is the per-plane capability set a tier grants.
//
// RulesCompose is order-sensitive — it determines the section order of the
// composed instruction file — so it is never merged via add/remove. An agent
// needing extra rule files appends them through [rules] extra_compose, and a
// genuinely different composition overrides it wholesale.
// Skills and MCPServers are unordered sets, so both support add/remove.
type TierDefaults struct {
	RulesCompose []string
	Skills       []string
	MCPServers   []string
}

// DefaultTiersPath returns the tier catalogue path for a config dir.
func DefaultTiersPath(configDir string) string {
	return filepath.Join(configDir, "tiers.json")
}

// LoadTierTable reads the tier catalogue. A missing file yields an empty table
// rather than an error: the registry still loads, and validation reports that no
// tier resolves, which is a clearer failure than inventing defaults nobody
// declared.
func LoadTierTable(path string) (*TierTable, error) {
	table := &TierTable{tiers: map[string]TierDefaults{}}

	if _, err := os.Stat(path); err != nil {
		return table, nil
	}
	data, err := tx.ReadJSON(path)
	if err != nil {
		return table, fmt.Errorf("tier catalogue %s: %w", path, err)
	}

	carriers := tx.GetMap(data, "memory_carriers")
	table.MemoryServer = tx.GetString(carriers, "mcp_server", "")
	table.MemoryRule = tx.GetString(carriers, "rules_file", "")

	for name, raw := range tx.GetMap(data, "tiers") {
		entry, ok := raw.(map[string]any)
		if !ok {
			return table, fmt.Errorf("tier catalogue %s: tier %q must be an object", path, name)
		}
		table.tiers[name] = TierDefaults{
			RulesCompose: tx.GetStringSlice(entry, "rules_compose"),
			Skills:       tx.GetStringSlice(entry, "skills"),
			MCPServers:   tx.GetStringSlice(entry, "mcp_servers"),
		}
	}

	return table, nil
}

// Names returns the declared tier names in deterministic order.
func (t *TierTable) Names() []string {
	if t == nil {
		return nil
	}
	names := make([]string, 0, len(t.tiers))
	for name := range t.tiers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Valid reports whether tier is declared in the catalogue.
func (t *TierTable) Valid(tier string) bool {
	if t == nil {
		return false
	}
	_, ok := t.tiers[tier]
	return ok
}

// Defaults returns the capability set for tier. ok is false when the tier is
// unset or undeclared, and callers must treat that as an error rather than
// substituting something: guessing the widest tier would silently escalate an
// agent and guessing the narrowest would silently strip one, which is the
// failure mode this whole mechanism exists to remove.
func (t *TierTable) Defaults(tier string) (TierDefaults, bool) {
	if t == nil {
		return TierDefaults{}, false
	}
	defaults, ok := t.tiers[tier]
	if !ok {
		return TierDefaults{}, false
	}
	// Copy so callers cannot mutate the catalogue.
	return TierDefaults{
		RulesCompose: append([]string{}, defaults.RulesCompose...),
		Skills:       append([]string{}, defaults.Skills...),
		MCPServers:   append([]string{}, defaults.MCPServers...),
	}, true
}
