package agents

// Capability tiers describe what an agent is entitled to across planes, so the
// entitlement is declared once instead of being re-listed by hand in every
// plane's config. A plane's config entry becomes an override on top of the tier
// default rather than the enrolment list itself: an agent missing from a config
// gets its tier default, never silence.
//
// The tier names and their contents live in <configDir>/tiers.json — see
// TierTable. Only the mechanism is here.

// Memory axis, orthogonal to tier. Unlike tiers, these are mechanism rather than
// configuration: they name which side of the shared memory an agent can reach,
// and the set of answers does not vary by environment.
const (
	MemoryReadWrite = "rw"   // reads the graph and writes conversations back
	MemoryReadOnly  = "ro"   // reads only — no write-back path exists
	MemoryNone      = "none" // not wired to shared memory at all
)

// ValidMemory reports whether mode names a known memory mode.
func ValidMemory(mode string) bool {
	switch mode {
	case MemoryReadWrite, MemoryReadOnly, MemoryNone:
		return true
	}
	return false
}

// TierIsDeclared reports whether this agent's tier exists in the catalogue.
func (d AgentDefinition) TierIsDeclared() bool {
	return d.tiers.Valid(d.CapTier)
}

// KnownTiers returns the tier names the catalogue declares, for error messages.
func (d AgentDefinition) KnownTiers() []string {
	return d.tiers.Names()
}

// ResolveCapability returns the agent's effective capability set: its tier
// default, then its own add/remove adjustments, then the memory axis.
//
// MCP profiles apply their disabled_for lists *after* this, so a server disabled
// for an agent stays disabled no matter what the tier grants — disabled_for is
// always the last subtraction there.
//
// ok is false when the tier is unset or undeclared; callers must treat that as
// an error rather than substituting a default.
func (d AgentDefinition) ResolveCapability() (TierDefaults, bool) {
	resolved, ok := d.tiers.Defaults(d.CapTier)
	if !ok {
		return TierDefaults{}, false
	}

	resolved.MCPServers = mergeSet(resolved.MCPServers, d.CapMCPAdd, d.CapMCPRemove)
	resolved.Skills = mergeSet(resolved.Skills, d.CapSkillsAdd, d.CapSkillsRemove)

	if d.CapMemory == MemoryNone {
		resolved.MCPServers = removeFrom(resolved.MCPServers, []string{d.tiers.MemoryServer})
		resolved.RulesCompose = removeFrom(resolved.RulesCompose, []string{d.tiers.MemoryRule})
	}

	return resolved, true
}

// WantsMemoryWriteback reports whether this agent should have a conversation
// extraction path installed, so validation can insist the path actually exists
// rather than trusting the declaration.
func (d AgentDefinition) WantsMemoryWriteback() bool {
	return d.CapMemory == MemoryReadWrite
}

// MemoryCarriers returns the shared-memory server and rule file names, so
// validation can check reachability without reaching for the catalogue itself.
func (d AgentDefinition) MemoryCarriers() (server, rule string) {
	if d.tiers == nil {
		return "", ""
	}
	return d.tiers.MemoryServer, d.tiers.MemoryRule
}

// ── Plane derivations ────────────────────────────────────────────────

// ResolveRulesCompose returns the ordered rule files for this agent: the tier's
// shared list followed by its agent-specific additions.
//
// Order matters — it becomes the section order of the composed instruction file
// — so additions always append. An agent needing a rule file mid-sequence
// overrides the whole compose list in the rules config instead.
func (d AgentDefinition) ResolveRulesCompose() ([]string, bool) {
	resolved, ok := d.ResolveCapability()
	if !ok {
		return nil, false
	}
	compose := make([]string, 0, len(resolved.RulesCompose)+len(d.RulesExtraCompose))
	compose = append(compose, resolved.RulesCompose...)
	compose = append(compose, d.RulesExtraCompose...)

	// The memory axis subtracts last here too, matching the MCP side. Without
	// this, extra_compose could hand the shared-memory discipline back to an agent
	// that declares memory = "none" — the axis would bind one plane and not the
	// other. ResolveCapability already stripped it from the tier's own list; this
	// is what also covers the agent's additions.
	if d.CapMemory == MemoryNone && d.tiers != nil {
		compose = removeFrom(compose, []string{d.tiers.MemoryRule})
	}

	return dedupe(compose), true
}

// ResolveHooksFormat returns the hooks adapter to use: the plane's override when
// it supplies one, otherwise the registry declaration.
//
// The registry is the source here. Previously format lived only in the hooks
// config while this field went unread — two declarations of the same fact, one of
// them dead, which is the pattern the capability mechanism exists to remove.
func (d AgentDefinition) ResolveHooksFormat(override string) string {
	if override != "" {
		return override
	}
	return d.HooksFormat
}

// ── Set merging ──────────────────────────────────────────────────────

// mergeSet applies additions then removals to base, keeping order stable and
// dropping duplicates. Removal runs last so an entry named in both loses.
func mergeSet(base, add, remove []string) []string {
	if len(add) == 0 && len(remove) == 0 {
		return base
	}
	merged := append(append([]string{}, base...), add...)
	return removeFrom(dedupe(merged), remove)
}

// removeFrom returns items with every member of drop removed. An empty name in
// drop matches nothing, so an unconfigured memory carrier cannot silently strip
// entries.
func removeFrom(items, drop []string) []string {
	unwanted := make(map[string]bool, len(drop))
	for _, name := range drop {
		if name != "" {
			unwanted[name] = true
		}
	}
	if len(unwanted) == 0 {
		return items
	}
	kept := make([]string, 0, len(items))
	for _, name := range items {
		if !unwanted[name] {
			kept = append(kept, name)
		}
	}
	return kept
}

// dedupe returns items with later duplicates dropped, preserving first order.
func dedupe(items []string) []string {
	seen := make(map[string]bool, len(items))
	unique := make([]string, 0, len(items))
	for _, name := range items {
		if seen[name] {
			continue
		}
		seen[name] = true
		unique = append(unique, name)
	}
	return unique
}
