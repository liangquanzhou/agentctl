package validate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// capEnv writes agent TOMLs into a fresh config dir and returns its path.
func capEnv(t *testing.T, tomls map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	agentsDir := filepath.Join(dir, "agents")
	if err := os.MkdirAll(agentsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range tomls {
		path := filepath.Join(agentsDir, name+".toml")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Tier contents are per config dir, so the catalogue has to exist here too or
	// no tier resolves and every check below the tier check is skipped.
	catalogue := `{
  "memory_carriers": {"mcp_server": "memory-server", "rules_file": "memory-rule.md"},
  "tiers": {
    "minimal": {"rules_compose": ["shared.md", "memory-rule.md"], "mcp_servers": ["memory-server"]},
    "office": {"rules_compose": ["shared.md", "memory-rule.md"], "skills": ["*"], "mcp_servers": ["memory-server"]}
  }
}`
	if err := os.WriteFile(filepath.Join(dir, "tiers.json"), []byte(catalogue), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// findingsContain reports whether any finding mentions all the given fragments.
func findingsContain(findings []string, fragments ...string) bool {
	for _, finding := range findings {
		matched := true
		for _, fragment := range fragments {
			if !strings.Contains(finding, fragment) {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

// findingsFor narrows findings to those naming one agent. LoadAgentRegistry
// always merges the builtin agents in, so a test config dir holding a single
// TOML still yields findings about every builtin; without narrowing, those would
// drown the assertion.
func findingsFor(findings []string, agent string) []string {
	var out []string
	for _, finding := range findings {
		if strings.Contains(finding, agent) {
			out = append(out, finding)
		}
	}
	return out
}

func errorsOnly(findings []string) []string {
	var out []string
	for _, finding := range findings {
		if !strings.HasPrefix(finding, warningPrefix) {
			out = append(out, finding)
		}
	}
	return out
}

const soloMinimal = `
[agent]
name = "solo"

[mcp]
path = "~/.solo/config.json"

[capability]
tier = "minimal"
memory = "%s"
`

// ── Tier declaration ─────────────────────────────────────────────────

func TestCapability_UnsetTierIsError(t *testing.T) {
	configDir := capEnv(t, map[string]string{"solo": `
[agent]
name = "solo"

[mcp]
path = "~/.solo/config.json"
`})

	findings := checkCapabilityInvariants(configDir, map[string]map[string]any{})
	if !findingsContain(errorsOnly(findings), "solo", "tier is \"\"") {
		t.Errorf("expected an error about the unset tier, got: %v", findings)
	}
}

func TestCapability_InvalidMemoryIsError(t *testing.T) {
	configDir := capEnv(t, map[string]string{"solo": `
[agent]
name = "solo"

[mcp]
path = "~/.solo/config.json"

[capability]
tier = "minimal"
memory = "read-write"
`})

	findings := checkCapabilityInvariants(configDir, map[string]map[string]any{})
	if !findingsContain(errorsOnly(findings), "solo", "memory is \"read-write\"") {
		t.Errorf("expected an error about the invalid memory mode, got: %v", findings)
	}
}

// ── The write-back promise ───────────────────────────────────────────

// An agent may only claim memory = "rw" if conversations really do get archived
// somewhere. This is the invariant that closes the read-only leak: agents that
// could read shared memory but never wrote back, so work done in them stayed
// invisible to every other agent.
func TestCapability_ReadWriteWithoutAnyPathIsError(t *testing.T) {
	configDir := capEnv(t, map[string]string{"solo": strings.Replace(soloMinimal, "%s", "rw", 1)})

	findings := checkCapabilityInvariants(configDir, map[string]map[string]any{})
	if !findingsContain(errorsOnly(findings), "solo", "no write-back path exists") {
		t.Errorf("expected an error about the missing write-back path, got: %v", findings)
	}
}

func TestCapability_HookEventsSatisfyReadWrite(t *testing.T) {
	configDir := capEnv(t, map[string]string{"solo": strings.Replace(soloMinimal, "%s", "rw", 1)})

	loaded := map[string]map[string]any{
		"hooks/config.json": {
			"agents": map[string]any{
				"solo": map[string]any{
					"events": map[string]any{
						"SessionEnd": []any{map[string]any{"command": "archive"}},
					},
				},
			},
		},
	}

	findings := checkCapabilityInvariants(configDir, loaded)
	if findingsContain(findingsFor(findings, "solo"), "no write-back path") {
		t.Errorf("hook events should satisfy memory=rw, got: %v", findingsFor(findings, "solo"))
	}
}

// A plugin outside the hooks plane counts too, proven by its file existing —
// checking the fact rather than re-encoding another tool's supported-agent list,
// which would just be one more parallel declaration free to drift.
func TestCapability_WritebackProbeSatisfiesReadWrite(t *testing.T) {
	tmpHome, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", tmpHome)

	probe := filepath.Join(tmpHome, "plugin", "archive.ts")
	if err := os.MkdirAll(filepath.Dir(probe), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(probe, []byte("// archives conversations"), 0o600); err != nil {
		t.Fatal(err)
	}

	configDir := capEnv(t, map[string]string{"solo": `
[agent]
name = "solo"

[mcp]
path = "~/.solo/config.json"

[capability]
tier = "minimal"
memory = "rw"
writeback_probe = "~/plugin/archive.ts"
`})

	findings := checkCapabilityInvariants(configDir, map[string]map[string]any{})
	if findingsContain(findingsFor(findings, "solo"), "no write-back path") {
		t.Errorf("an existing writeback_probe should satisfy memory=rw, got: %v", findingsFor(findings, "solo"))
	}
}

// A probe pointing at nothing does not count — otherwise declaring the path
// would be enough, which is the same false comfort as checking that a plugin
// file exists without checking the agent loads it.
func TestCapability_MissingProbeDoesNotSatisfyReadWrite(t *testing.T) {
	tmpHome, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", tmpHome)

	configDir := capEnv(t, map[string]string{"solo": `
[agent]
name = "solo"

[mcp]
path = "~/.solo/config.json"

[capability]
tier = "minimal"
memory = "rw"
writeback_probe = "~/plugin/absent.ts"
`})

	findings := checkCapabilityInvariants(configDir, map[string]map[string]any{})
	if !findingsContain(errorsOnly(findings), "solo", "no write-back path exists") {
		t.Errorf("a probe path that does not exist must not satisfy memory=rw, got: %v", findings)
	}
}

func TestCapability_ReadOnlyNeedsNoWriteback(t *testing.T) {
	configDir := capEnv(t, map[string]string{"solo": strings.Replace(soloMinimal, "%s", "ro", 1)})

	findings := checkCapabilityInvariants(configDir, map[string]map[string]any{})
	if findingsContain(findingsFor(findings, "solo"), "no write-back path") {
		t.Errorf("memory=ro must not require a write-back path, got: %v", findingsFor(findings, "solo"))
	}
}

// ── Shared-memory reachability ───────────────────────────────────────

func TestCapability_SharedMemoryNeedsTheServer(t *testing.T) {
	configDir := capEnv(t, map[string]string{"solo": strings.Replace(soloMinimal, "%s", "ro", 1)})

	loaded := map[string]map[string]any{
		"profiles.json": {
			"agents": map[string]any{
				"solo": map[string]any{"servers": []any{"something-else"}},
			},
		},
	}

	findings := checkCapabilityInvariants(configDir, loaded)
	if !findingsContain(errorsOnly(findings), "solo", "memory-server") {
		t.Errorf("expected an error about the missing kg-memory server, got: %v", findings)
	}
}

// ── Plane keys ───────────────────────────────────────────────────────

func TestCapability_DecommissionedAgentKeyIsWarningNotError(t *testing.T) {
	configDir := capEnv(t, map[string]string{"ghost": `
[agent]
name = "ghost"
enabled = false

[mcp]
path = "~/.ghost/config.json"
`})

	loaded := map[string]map[string]any{
		"rules/config.json": {
			"agents": map[string]any{"ghost": map[string]any{"target": "~/GHOST.md"}},
		},
	}

	findings := checkCapabilityInvariants(configDir, loaded)
	if !findingsContain(findings, warningPrefix, "ghost", "decommissioned") {
		t.Errorf("expected a warning about the decommissioned agent, got: %v", findings)
	}
	if errs := errorsOnly(findingsFor(findings, "ghost")); len(errs) > 0 {
		t.Errorf("a leftover entry for a decommissioned agent must not fail validation, got: %v", errs)
	}
}

// Two keys naming one agent means one of them silently loses, since both would
// write the same target file.
func TestCapability_SameAgentUnderTwoKeysIsError(t *testing.T) {
	configDir := capEnv(t, map[string]string{"solo": `
[agent]
name = "solo"
aliases = ["s"]

[mcp]
path = "~/.solo/config.json"

[capability]
tier = "minimal"
memory = "none"
`})

	loaded := map[string]map[string]any{
		"rules/config.json": {
			"agents": map[string]any{
				"solo": map[string]any{"target": "~/A.md"},
				"s":    map[string]any{"target": "~/B.md"},
			},
		},
	}

	findings := checkCapabilityInvariants(configDir, loaded)
	if !findingsContain(errorsOnly(findings), "solo", "several keys") {
		t.Errorf("expected an error about one agent under several keys, got: %v", findings)
	}
}

func TestCapability_UnknownKeyIsWarning(t *testing.T) {
	configDir := capEnv(t, map[string]string{"solo": strings.Replace(soloMinimal, "%s", "none", 1)})

	loaded := map[string]map[string]any{
		"rules/config.json": {
			"agents": map[string]any{"typoo": map[string]any{"target": "~/T.md"}},
		},
	}

	findings := checkCapabilityInvariants(configDir, loaded)
	if !findingsContain(findings, warningPrefix, "typoo", "names no registered agent") {
		t.Errorf("expected a warning about the unregistered key, got: %v", findings)
	}
}

// ── Scope ────────────────────────────────────────────────────────────

// A config dir with no agent registry is not governed by the capability
// mechanism, so asserting builtin defaults against it would only produce
// findings about agents it does not manage.
func TestCapability_NoAgentsDirSkipsAllChecks(t *testing.T) {
	findings := checkCapabilityInvariants(t.TempDir(), map[string]map[string]any{})
	if len(findings) != 0 {
		t.Errorf("expected no findings without an agents dir, got: %v", findings)
	}
}

// ── Findings verdict ─────────────────────────────────────────────────

func TestFindingsPass(t *testing.T) {
	tests := []struct {
		name     string
		findings []string
		want     bool
	}{
		{"nothing found", nil, true},
		{"only warnings", []string{warningPrefix + "a", warningPrefix + "b"}, true},
		{"one error among warnings", []string{warningPrefix + "a", "hard error"}, false},
		{"only errors", []string{"hard error"}, false},
	}

	for _, tc := range tests {
		if got := findingsPass(tc.findings); got != tc.want {
			t.Errorf("%s: findingsPass = %v, want %v", tc.name, got, tc.want)
		}
	}
}
