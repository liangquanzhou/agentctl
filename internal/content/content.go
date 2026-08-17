// Package content implements the Content Plane: rules, hooks, commands, files,
// and ignore distribution with snapshot-based rollback.
//
// It composes rule source files into per-agent target files (e.g. CLAUDE.md),
// injects managed hooks into agent settings files, syncs command directories,
// copies explicitly managed files, and writes ignore patterns — all
// transactionally via tx primitives.
package content

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	agentreg "agentctl/internal/agents"
	"agentctl/internal/tx"
)

// ── Defaults ─────────────────────────────────────────────────────────

// DefaultConfigDir returns the canonical agentctl config directory.
func DefaultConfigDir() string {
	return filepath.Join(tx.HomeDir(), ".config", "agentctl")
}

// ── Disabled agents ──────────────────────────────────────────────────

// registryView caches the three lookups the content planes need from the agent
// registry, keyed by config dir.
//
// The registry is loaded from <configDir>/agents rather than the default
// location, so every input to a plan comes from the same config dir it was
// asked about — a plan for one config dir must not be shaped by another's
// agent definitions.
type registryView struct {
	byName   map[string]agentreg.AgentDefinition
	disabled map[string]bool
	alias    map[string]string
}

var registryViews = map[string]*registryView{}

func loadRegistryView(configDir string) *registryView {
	if view, ok := registryViews[configDir]; ok {
		return view
	}
	registry := agentreg.LoadAgentRegistry(filepath.Join(configDir, "agents"))
	view := &registryView{
		byName:   registry,
		disabled: agentreg.DisabledNames(registry),
		alias:    agentreg.BuildAliasMap(registry),
	}
	registryViews[configDir] = view
	return view
}

// agentRegistry returns the agent registry for a config dir.
func agentRegistry(configDir string) map[string]agentreg.AgentDefinition {
	return loadRegistryView(configDir).byName
}

// agentDisabled reports whether a config "agents" key refers to a disabled
// agent, so all agent-scoped content planes skip its entries.
func agentDisabled(configDir, name string) bool {
	return loadRegistryView(configDir).disabled[strings.ToLower(name)]
}

// canonicalAgent resolves a config key — a canonical name or an alias — to the
// agent it names, so an entry keyed "claude" still reaches "claude-code".
func canonicalAgent(configDir, key string) (string, bool) {
	name, ok := loadRegistryView(configDir).alias[strings.ToLower(key)]
	return name, ok
}

// lookupAgent returns an agent's registry definition by canonical name or alias.
func lookupAgent(configDir, key string) (agentreg.AgentDefinition, bool) {
	name, ok := canonicalAgent(configDir, key)
	if !ok {
		return agentreg.AgentDefinition{}, false
	}
	defn, ok := agentRegistry(configDir)[name]
	return defn, ok
}

// ResetDisabledAgentsCache clears the cached registry views (intended for testing).
func ResetDisabledAgentsCache() {
	registryViews = map[string]*registryView{}
}

// planeAgent pairs an enabled agent with its override entry for one plane.
type planeAgent struct {
	Name     string
	Defn     agentreg.AgentDefinition
	Override map[string]any // nil when this plane's config has no entry for it
}

// planeAgents returns every enabled agent together with its override for one
// plane's config, in deterministic name order.
//
// The registry is the enrolment list — the config is not. An agent absent from a
// plane's config still gets processed and falls back to its tier defaults.
// Enumerating config keys instead is what let four agents run with no rules and
// five with no conversation write-back while validation still reported
// everything valid: a missing key meant the loop never reached that agent.
func planeAgents(configDir string, planeCfg map[string]any) []planeAgent {
	entries := make(map[string]planeAgent)

	for name, defn := range agentRegistry(configDir) {
		if defn.Disabled {
			continue
		}
		entries[name] = planeAgent{Name: name, Defn: defn}
	}

	for key, raw := range planeCfg {
		cfg, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if name, known := canonicalAgent(configDir, key); known {
			// Disabled agents have no entry, so an override for one stays out.
			if entry, live := entries[name]; live {
				entry.Override = cfg
				entries[name] = entry
			}
			continue
		}
		// A config entry naming no registered agent is still processed, from its
		// own values alone: the registry decides who receives tier defaults, not
		// who is allowed to exist. Validation reports the gap so an unregistered
		// agent does not quietly miss out on defaults.
		entries[key] = planeAgent{
			Name:     key,
			Defn:     agentreg.AgentDefinition{Name: key},
			Override: cfg,
		}
	}

	names := make([]string, 0, len(entries))
	for name := range entries {
		names = append(names, name)
	}
	sort.Strings(names)

	plane := make([]planeAgent, 0, len(names))
	for _, name := range names {
		plane = append(plane, entries[name])
	}
	return plane
}

// planeOverride returns an agent's entry from a plane's config, or nil. Reads
// from a nil map are safe, so callers can pass the result straight through.
func planeOverride(configDir string, planeCfg map[string]any, agent string) map[string]any {
	agents := tx.GetMap(planeCfg, "agents")
	for key, raw := range agents {
		name, known := canonicalAgent(configDir, key)
		if !known {
			// Unregistered agent: match on the literal key, matching how
			// planeAgents admits it.
			name = key
		}
		if name != agent {
			continue
		}
		if cfg, ok := raw.(map[string]any); ok {
			return cfg
		}
	}
	return nil
}

// ── Option structs ───────────────────────────────────────────────────

// PlanOpts holds parameters for ContentPlan.
type PlanOpts struct {
	Scope      string // "global" (default) or "project"
	ProjectDir string // required when Scope=="project"
	TypeFilter string // "" (all), "rules", "hooks", "commands", "files", "ignore"
}

// ApplyOpts holds parameters for ContentApply.
type ApplyOpts struct {
	BreakGlass bool
	Reason     string
	Scope      string // "global" (default) or "project"
	ProjectDir string // required when Scope=="project"
	TypeFilter string // "" (all), "rules", "hooks", "commands", "files", "ignore"
}

// ── Valid type filters ───────────────────────────────────────────────

var validTypeFilters = map[string]bool{
	"rules":    true,
	"hooks":    true,
	"commands": true,
	"files":    true,
	"ignore":   true,
}

// ── Plan ─────────────────────────────────────────────────────────────

// ContentPlan detects drift between desired and current content state.
//
// PlanOpts.Scope can be "global" (default) or "project".  When "project" is
// used, only agents with a "project" sub-config in their rules are processed,
// and PlanOpts.ProjectDir supplies the root.
//
// PlanOpts.TypeFilter limits processing to a single content type: "rules",
// "hooks", "commands", "files", or "ignore". Empty string processes all types.
func ContentPlan(configDir string, opts PlanOpts) (map[string]any, error) {
	// Default scope
	if opts.Scope == "" {
		opts.Scope = "global"
	}

	// Validate scope
	if opts.Scope != "global" && opts.Scope != "project" {
		return nil, fmt.Errorf("invalid scope: %q (expected 'global' or 'project')", opts.Scope)
	}

	// Validate type filter
	if opts.TypeFilter != "" && !validTypeFilters[opts.TypeFilter] {
		valid := []string{"commands", "files", "hooks", "ignore", "rules"}
		return nil, fmt.Errorf("invalid type_filter: %q (expected one of %v or empty)", opts.TypeFilter, valid)
	}

	// Project scope + type_filter constraint
	if opts.Scope == "project" && opts.TypeFilter != "" && opts.TypeFilter != "rules" {
		return nil, fmt.Errorf("scope='project' only supports type_filter='' or 'rules', got %q", opts.TypeFilter)
	}

	rulesCfg, err := loadRulesConfig(configDir)
	if err != nil {
		return nil, err
	}
	rulesDir := filepath.Join(configDir, "rules")

	var items []map[string]any
	rulesSeenTargets := make(map[string]string)

	// --- Rules ---
	if opts.TypeFilter == "" || opts.TypeFilter == "rules" {
		for _, pa := range planeAgents(configDir, tx.GetMap(rulesCfg, "agents")) {
			agent := pa.Name

			spec, takes, specErr := resolveRulesSpec(pa.Defn, pa.Override,
				ApplyOpts{Scope: opts.Scope, ProjectDir: opts.ProjectDir}, rulesDir)
			if specErr != nil {
				return nil, specErr
			}
			if !takes {
				// No target declared anywhere: this agent receives no rules.
				continue
			}
			targetPath, compose, sep := spec.Target, spec.Compose, spec.Sep

			desired, err := composeRules(rulesDir, compose, sep)
			if err != nil {
				return nil, fmt.Errorf("rules compose for agent %q: %w", agent, err)
			}

			if seenDesired, ok := rulesSeenTargets[targetPath]; ok {
				if seenDesired != desired {
					return nil, fmt.Errorf("duplicate target with different desired content: %s", targetPath)
				}
			} else {
				rulesSeenTargets[targetPath] = desired
			}

			current := readFileText(targetPath)
			items = append(items, map[string]any{
				"agent":        agent,
				"type":         "rules",
				"path":         targetPath,
				"exists":       fileExists(targetPath),
				"changed":      current != desired,
				"desired_hash": shortHash(desired),
				"current_hash": func() string {
					if current == "" {
						return ""
					}
					return shortHash(current)
				}(),
			})
		}
	}

	// Project scope only applies to rules
	if opts.Scope == "project" {
		result := map[string]any{
			"generated_at": tx.UTCNowISO(),
			"items":        nilItems(items),
		}
		legacyPath := filepath.Join(configDir, "registry", "content.json")
		if fileExists(legacyPath) {
			result["warnings"] = []string{
				fmt.Sprintf("legacy %s found — run migration to split config", legacyPath),
			}
		}
		return result, nil
	}

	// --- Hooks ---
	if opts.TypeFilter == "" || opts.TypeFilter == "hooks" {
		hooksSeenTargets := make(map[string]bool)
		hooksCfg, err := loadHooksConfig(configDir)
		if err != nil {
			return nil, err
		}
		for _, pa := range planeAgents(configDir, tx.GetMap(hooksCfg, "agents")) {
			agent := pa.Name

			spec, takes, specErr := resolveHooksSpec(pa.Defn, pa.Override)
			if specErr != nil {
				return nil, specErr
			}
			if !takes {
				continue
			}
			targetPath, format, hookCfg := spec.Target, spec.Format, spec.Cfg
			adapter := hooksAdapters[format]

			contentTargetKey := targetPath + "#hooks"
			if hooksSeenTargets[contentTargetKey] {
				return nil, fmt.Errorf("duplicate hooks target: %s", targetPath)
			}
			hooksSeenTargets[contentTargetKey] = true

			// Read current hooks from existing file
			var currentHooks any
			if fileExists(targetPath) {
				var fullCfg map[string]any
				if adapter.FileType == "toml" {
					fullCfg, err = tx.ReadTOML(targetPath)
				} else {
					fullCfg, err = tx.ReadJSON(targetPath)
				}
				if err != nil {
					return nil, fmt.Errorf("reading hooks target %s: %w", targetPath, err)
				}
				if v, ok := fullCfg[adapter.InjectKey]; ok {
					currentHooks = v
				} else {
					if adapter.FileType == "toml" {
						currentHooks = []any{}
					} else {
						currentHooks = map[string]any{}
					}
				}
			} else {
				if adapter.FileType == "toml" {
					currentHooks = []any{}
				} else {
					currentHooks = map[string]any{}
				}
			}

			// Build desired hooks
			var desiredHooks any
			if format == "codex_notify" {
				desiredHooks = buildHooksCodex(agent, hookCfg)
			} else {
				desired := buildHooksClaude(agent, hookCfg)
				current, _ := currentHooks.(map[string]any)
				desiredHooks = mergeUnmanagedHookEvents(
					current,
					desired,
					tx.GetBool(hookCfg, "preserve_unmanaged_events", false),
				)
			}

			currentJSON, _ := json.Marshal(currentHooks)
			desiredJSON, _ := json.Marshal(desiredHooks)
			changed := tx.Normalize(json.RawMessage(currentJSON)) != tx.Normalize(json.RawMessage(desiredJSON))

			items = append(items, map[string]any{
				"agent":      agent,
				"type":       "hooks",
				"path":       targetPath,
				"inject_key": adapter.InjectKey,
				"exists":     fileExists(targetPath),
				"changed":    changed,
				"format":     format,
			})
		}
	}

	// --- Commands (directory sync) ---
	if opts.TypeFilter == "" || opts.TypeFilter == "commands" {
		commandsCfg, err := loadCommandsConfig(configDir)
		if err != nil {
			return nil, err
		}
		commandsDir := filepath.Join(configDir, "commands")
		agents := tx.GetMap(commandsCfg, "agents")
		for _, agent := range sortedMapKeys(agents) {
			if agentDisabled(configDir, agent) {
				continue
			}
			cmdCfgRaw := agents[agent]
			cmdCfg, ok := cmdCfgRaw.(map[string]any)
			if !ok {
				continue
			}
			targetDir, err := resolvePath(tx.GetString(cmdCfg, "target_dir", ""))
			if err != nil {
				return nil, err
			}
			format := tx.GetString(cmdCfg, "format", "")
			syncItems := dirSyncPlan(commandsDir, targetDir, agent, "commands", format)
			items = append(items, syncItems...)
		}
	}

	// --- Explicitly managed files ---
	if opts.TypeFilter == "" || opts.TypeFilter == "files" {
		fileItems, err := managedFilesPlan(configDir)
		if err != nil {
			return nil, err
		}
		items = append(items, fileItems...)
	}

	// --- Ignore ---
	if opts.TypeFilter == "" || opts.TypeFilter == "ignore" {
		ignoreCfg, err := loadIgnoreConfig(configDir)
		if err != nil {
			return nil, err
		}
		patternsRaw, _ := ignoreCfg["patterns"].([]any)
		patterns := make([]string, 0, len(patternsRaw))
		for _, p := range patternsRaw {
			if s, ok := p.(string); ok {
				patterns = append(patterns, s)
			}
		}

		if len(patterns) > 0 {
			desiredIgnore := buildIgnoreContent(patterns)
			agents := tx.GetMap(ignoreCfg, "agents")
			for _, agent := range sortedMapKeys(agents) {
				if agentDisabled(configDir, agent) {
					continue
				}
				ignCfgRaw := agents[agent]
				ignCfg, ok := ignCfgRaw.(map[string]any)
				if !ok {
					continue
				}
				targetPath, err := resolvePath(tx.GetString(ignCfg, "target", ""))
				if err != nil {
					return nil, err
				}
				current := readFileText(targetPath)
				items = append(items, map[string]any{
					"agent":   agent,
					"type":    "ignore",
					"path":    targetPath,
					"exists":  fileExists(targetPath),
					"changed": current != desiredIgnore,
				})
			}
		}
	}

	result := map[string]any{
		"generated_at": tx.UTCNowISO(),
		"items":        nilItems(items),
	}

	// L1: legacy content.json detection — emit as non-fatal warning, not validation error
	legacyPath := filepath.Join(configDir, "registry", "content.json")
	if fileExists(legacyPath) {
		result["warnings"] = []string{
			fmt.Sprintf("legacy %s found — run migration to split config", legacyPath),
		}
	}

	return result, nil
}

// nilItems ensures a nil slice is replaced with an empty slice so JSON
// serialisation emits [] instead of null.  The concrete type
// []map[string]any is preserved so callers can type-assert directly.
func nilItems(items []map[string]any) []map[string]any {
	if items == nil {
		return []map[string]any{}
	}
	return items
}

// ── Apply ────────────────────────────────────────────────────────────

// changeMeta tracks a single file change for rollback purposes.
type changeMeta struct {
	Agent     string
	Type      string
	Path      string
	PreExists bool
	Snapshot  string
	PreHash   string
	PostHash  string
}

// ContentApply applies content changes with snapshot-based rollback on failure.
func ContentApply(configDir, stateDir string, opts ApplyOpts) (map[string]any, error) {
	// Default scope
	if opts.Scope == "" {
		opts.Scope = "global"
	}

	// Validate type filter
	if opts.TypeFilter != "" && !validTypeFilters[opts.TypeFilter] {
		valid := []string{"commands", "files", "hooks", "ignore", "rules"}
		return nil, fmt.Errorf("invalid type_filter: %q (expected one of %v or empty)", opts.TypeFilter, valid)
	}

	// Project scope + type_filter constraint
	if opts.Scope == "project" && opts.TypeFilter != "" && opts.TypeFilter != "rules" {
		return nil, fmt.Errorf("scope='project' only supports type_filter='' or 'rules', got %q", opts.TypeFilter)
	}

	// Break glass requires reason
	if opts.BreakGlass && opts.Reason == "" {
		return nil, fmt.Errorf("--break-glass requires --reason")
	}

	// Ensure state directory structure
	if err := tx.EnsureStateDirs(stateDir); err != nil {
		return nil, fmt.Errorf("ensure state dirs: %w", err)
	}

	// Acquire lock
	lockPath := filepath.Join(stateDir, "locks", "apply.lock")
	lockFD, err := tx.AcquireLock(lockPath, tx.DefaultLockTimeout)
	if err != nil {
		return nil, fmt.Errorf("acquire lock: %w", err)
	}

	// Generate run ID
	now := time.Now().UTC()
	runID := now.Format("20060102-150405") + "-" + randomHex(8)
	snapshotDir := filepath.Join(stateDir, "snapshots", runID)
	if err := os.MkdirAll(snapshotDir, 0o755); err != nil {
		tx.ReleaseLock(lockFD)
		return nil, fmt.Errorf("create snapshot dir: %w", err)
	}

	// Build manifest
	actor := os.Getenv("USER")
	if actor == "" {
		actor = "unknown"
	}
	manifest := map[string]any{
		"run_id":        runID,
		"timestamp":     tx.UTCNowISO(),
		"actor":         actor,
		"command":       "content_apply",
		"result":        "success",
		"severity":      "info",
		"reason":        opts.Reason,
		"break_glass":   opts.BreakGlass,
		"changed_files": []any{},
	}

	var backupMeta []changeMeta
	start := time.Now().UTC()

	var applyErr error

	func() {
		defer func() {
			// Write manifest and release lock in all cases
			duration := time.Now().UTC().Sub(start)
			manifest["duration_ms"] = int(duration.Milliseconds())
			runsPath := filepath.Join(stateDir, "runs", runID+".json")
			if wErr := tx.WriteJSONAtomic(runsPath, manifest); wErr != nil {
				fmt.Fprintf(os.Stderr, "warning: failed to write content manifest: %v\n", wErr)
			}
			tx.ReleaseLock(lockFD)
		}()

		// Load configs inside lock to avoid TOCTOU
		var rulesCfg, hooksCfg, commandsCfg, ignoreCfg map[string]any
		var loadErr error

		if opts.TypeFilter == "" || opts.TypeFilter == "rules" {
			rulesCfg, loadErr = loadRulesConfig(configDir)
			if loadErr != nil {
				applyErr = loadErr
				return
			}
		} else {
			rulesCfg = map[string]any{"agents": map[string]any{}}
		}

		if opts.TypeFilter == "" || opts.TypeFilter == "hooks" {
			hooksCfg, loadErr = loadHooksConfig(configDir)
			if loadErr != nil {
				applyErr = loadErr
				return
			}
		} else {
			hooksCfg = map[string]any{"agents": map[string]any{}}
		}

		if opts.TypeFilter == "" || opts.TypeFilter == "commands" {
			commandsCfg, loadErr = loadCommandsConfig(configDir)
			if loadErr != nil {
				applyErr = loadErr
				return
			}
		} else {
			commandsCfg = map[string]any{"agents": map[string]any{}}
		}

		if opts.TypeFilter == "" || opts.TypeFilter == "files" {
			_, loadErr = loadFilesConfig(configDir)
			if loadErr != nil {
				applyErr = loadErr
				return
			}
		}

		if opts.TypeFilter == "" || opts.TypeFilter == "ignore" {
			ignoreCfg, loadErr = loadIgnoreConfig(configDir)
			if loadErr != nil {
				applyErr = loadErr
				return
			}
		} else {
			ignoreCfg = map[string]any{"patterns": []any{}, "agents": map[string]any{}}
		}

		rulesDir := filepath.Join(configDir, "rules")
		_ = commandsCfg // used below
		_ = ignoreCfg   // used below

		// Get plan to determine what needs changing
		planResult, planErr := ContentPlan(configDir, PlanOpts{
			Scope:      opts.Scope,
			ProjectDir: opts.ProjectDir,
			TypeFilter: opts.TypeFilter,
		})
		if planErr != nil {
			applyErr = planErr
			return
		}

		planItems, _ := planResult["items"].([]map[string]any)
		seq := 0

		for _, item := range planItems {

			changed := tx.GetBool(item, "changed", false)
			if !changed {
				continue
			}

			path := tx.GetString(item, "path", "")
			itemType := tx.GetString(item, "type", "")
			itemAgent := tx.GetString(item, "agent", "")

			// Sequenced snapshot to avoid collision
			preExists, snapPath, snapErr := tx.SnapshotWithSeq(path, snapshotDir, seq)
			seq++
			if snapErr != nil {
				applyErr = fmt.Errorf("snapshot %s: %w", path, snapErr)
				rbErrs := rollbackChanges(backupMeta)
				if len(rbErrs) > 0 {
					manifest["result"] = "partial_rollback"
					manifest["rollback_errors"] = rbErrs
				} else {
					manifest["result"] = "rolled_back"
				}
				manifest["severity"] = "critical"
				manifest["error"] = applyErr.Error()
				return
			}

			var preHash string
			if preExists {
				var hashErr error
				preHash, hashErr = tx.SHA256File(path)
				if hashErr != nil {
					fmt.Fprintf(os.Stderr, "warning: pre-hash %s: %v\n", path, hashErr)
				}
			}

			// Apply the change
			var writeErr error
			switch itemType {
			case "rules":
				writeErr = applyRuleChange(configDir, rulesCfg, rulesDir, opts, itemAgent, path)
			case "hooks":
				writeErr = applyHookChange(configDir, hooksCfg, itemAgent, path)
			case "commands":
				writeErr = applyCommandChange(item, path)
			case "files":
				writeErr = applyManagedFileChange(item, path)
			case "ignore":
				writeErr = applyIgnoreChange(ignoreCfg, path)
			default:
				writeErr = fmt.Errorf("unknown item type: %s", itemType)
			}

			if writeErr != nil {
				applyErr = fmt.Errorf("apply %s for %s: %w", itemType, itemAgent, writeErr)
				rbErrs := rollbackChanges(backupMeta)
				if len(rbErrs) > 0 {
					manifest["result"] = "partial_rollback"
					manifest["rollback_errors"] = rbErrs
				} else {
					manifest["result"] = "rolled_back"
				}
				manifest["severity"] = "critical"
				manifest["error"] = applyErr.Error()
				return
			}

			postHash, hashErr := tx.SHA256File(path)
			if hashErr != nil {
				fmt.Fprintf(os.Stderr, "warning: post-hash %s: %v\n", path, hashErr)
			}

			change := changeMeta{
				Agent:     itemAgent,
				Type:      itemType,
				Path:      path,
				PreExists: preExists,
				Snapshot:  snapPath,
				PreHash:   preHash,
				PostHash:  postHash,
			}
			backupMeta = append(backupMeta, change)

			// Also append to manifest
			manifestChange := map[string]any{
				"agent":      itemAgent,
				"type":       itemType,
				"path":       path,
				"pre_exists": preExists,
				"snapshot":   nilIfEmpty(snapPath),
				"pre_hash":   nilIfEmpty(preHash),
				"post_hash":  postHash,
			}
			if itemType == "files" {
				manifestChange["name"] = tx.GetString(item, "name", "")
				manifestChange["pre_mode"] = nilIfEmpty(tx.GetString(item, "current_mode", ""))
				if info, statErr := os.Stat(path); statErr == nil {
					manifestChange["post_mode"] = fmt.Sprintf("%04o", info.Mode().Perm())
				}
			}
			changedFiles, _ := manifest["changed_files"].([]any)
			changedFiles = append(changedFiles, manifestChange)
			manifest["changed_files"] = changedFiles
		}

		changedFiles, _ := manifest["changed_files"].([]any)
		if len(changedFiles) == 0 {
			manifest["result"] = "no_changes"
		}
	}()

	if applyErr != nil {
		return manifest, applyErr
	}
	return manifest, nil
}

// ── Rollback ─────────────────────────────────────────────────────────

// rollbackChanges restores files from snapshots in reverse order.
// Returns a list of errors encountered during rollback (empty if all succeeded).
func rollbackChanges(metas []changeMeta) []string {
	var errs []string
	for i := len(metas) - 1; i >= 0; i-- {
		meta := metas[i]
		if meta.PreExists && meta.Snapshot != "" {
			if err := tx.EnsureParent(meta.Path); err != nil {
				errs = append(errs, fmt.Sprintf("rollback ensure parent %s: %v", meta.Path, err))
				continue
			}
			if err := tx.CopyFile(meta.Snapshot, meta.Path); err != nil {
				errs = append(errs, fmt.Sprintf("rollback restore %s: %v", meta.Path, err))
			}
		} else {
			// File did not exist before — remove it
			if err := os.Remove(meta.Path); err != nil && !os.IsNotExist(err) {
				errs = append(errs, fmt.Sprintf("rollback remove %s: %v", meta.Path, err))
			}
		}
	}
	return errs
}

// ── Utilities ────────────────────────────────────────────────────────

// randomHex returns n random hex characters using crypto/rand-quality source.
// Falls back to a timestamp-based value if crypto/rand fails.
func randomHex(n int) string {
	// Use a combination of time and PID for uniqueness without importing
	// crypto/rand (which can block on some systems). This is for run IDs,
	// not security purposes.
	now := time.Now().UnixNano()
	pid := os.Getpid()
	h := sha256.Sum256([]byte(fmt.Sprintf("%d-%d", now, pid)))
	hex := hex.EncodeToString(h[:])
	if n > len(hex) {
		n = len(hex)
	}
	return hex[:n]
}

// nilIfEmpty returns nil if s is empty, otherwise returns s.
// Used for JSON serialization where empty strings should be null.
func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
