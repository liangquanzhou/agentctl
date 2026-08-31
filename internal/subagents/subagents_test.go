package subagents

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseSubagentMD(t *testing.T) {
	raw := []byte(`---
name: test-agent
description: Test description
model_tier: balanced
tools: [Read, Write, Bash]
sandbox: workspace-write
reasoning_effort: high
---
# Instructions
Do something useful.`)

	fm, body, err := ParseSubagentMD(raw)
	if err != nil {
		t.Fatalf("ParseSubagentMD failed: %v", err)
	}

	if fm["name"] != "test-agent" {
		t.Errorf("expected name 'test-agent', got '%v'", fm["name"])
	}
	if fm["description"] != "Test description" {
		t.Errorf("expected description 'Test description', got '%v'", fm["description"])
	}
	if fm["model_tier"] != "balanced" {
		t.Errorf("expected model_tier 'balanced', got '%v'", fm["model_tier"])
	}
	if fm["sandbox"] != "workspace-write" {
		t.Errorf("expected sandbox 'workspace-write', got '%v'", fm["sandbox"])
	}
	if fm["reasoning_effort"] != "high" {
		t.Errorf("expected reasoning_effort 'high', got '%v'", fm["reasoning_effort"])
	}

	tools, ok := fm["tools"].([]string)
	if !ok || len(tools) != 3 || tools[0] != "Read" || tools[1] != "Write" || tools[2] != "Bash" {
		t.Errorf("tools parsing failed: %v", fm["tools"])
	}

	if body != "# Instructions\nDo something useful." {
		t.Errorf("body mismatch: got %q", body)
	}
}

func TestConvertForAgent(t *testing.T) {
	raw := []byte(`---
name: test-agent
description: Test description
model_tier: balanced
tools: [Read, Bash]
sandbox: read-only
reasoning_effort: xhigh
---
You are a test agent.`)

	cfg := &SubagentsConfig{
		ModelMap: map[string]map[string]string{
			"balanced": {
				"claude-code": "sonnet",
				"codex":       "gpt-5.6-terra",
				"antigravity": "gemini-3.7-flash",
				"smartwork":   "deepseek-v4-pro",
			},
		},
	}

	// 1. Claude Code
	claudeOut, ext, err := ConvertForAgent(raw, "claude-code", cfg)
	if err != nil || ext != ".md" {
		t.Fatalf("claude-code convert failed: %v, ext=%s", err, ext)
	}
	claudeStr := string(claudeOut)
	if !contains(claudeStr, "model: sonnet") || !contains(claudeStr, "name: test-agent") || !contains(claudeStr, "effort: xhigh") {
		t.Errorf("unexpected claude output: %s", claudeStr)
	}

	// 2. Codex
	codexOut, ext, err := ConvertForAgent(raw, "codex", cfg)
	if err != nil || ext != ".toml" {
		t.Fatalf("codex convert failed: %v, ext=%s", err, ext)
	}
	codexStr := string(codexOut)
	if !contains(codexStr, `name = "test-agent"`) || !contains(codexStr, `model = "gpt-5.6-terra"`) || !contains(codexStr, `model_reasoning_effort = "xhigh"`) || !contains(codexStr, `developer_instructions = """`) {
		t.Errorf("unexpected codex output: %s", codexStr)
	}

	// 3. Antigravity
	agyOut, ext, err := ConvertForAgent(raw, "antigravity", cfg)
	if err != nil || ext != ".md" {
		t.Fatalf("antigravity convert failed: %v, ext=%s", err, ext)
	}
	agyStr := string(agyOut)
	if !contains(agyStr, "model: gemini-3.7-flash") || !contains(agyStr, "effort: xhigh") || !contains(agyStr, "subagent: true") {
		t.Errorf("unexpected antigravity output: %s", agyStr)
	}

	// 4. SmartWork
	swOut, ext, err := ConvertForAgent(raw, "smartwork", cfg)
	if err != nil || ext != ".toml" {
		t.Fatalf("smartwork convert failed: %v, ext=%s", err, ext)
	}
	swStr := string(swOut)
	if !contains(swStr, `name = "test-agent"`) || !contains(swStr, `model = "deepseek-v4-pro"`) || !contains(swStr, `model_reasoning_effort = "xhigh"`) {
		t.Errorf("unexpected smartwork output: %s", swStr)
	}
}

func TestSubagentsSyncAndStatus(t *testing.T) {
	tempDir := t.TempDir()
	sourceDir := filepath.Join(tempDir, "source")
	targetClaude := filepath.Join(tempDir, "claude-agents")
	targetCodex := filepath.Join(tempDir, "codex-agents")
	stateDir := filepath.Join(tempDir, "state")

	os.MkdirAll(sourceDir, 0755)
	os.MkdirAll(targetClaude, 0755)
	os.MkdirAll(targetCodex, 0755)

	// Write source agent definition
	agentContent := `---
name: researcher
description: Research codebase
model_tier: economical
tools: [Read, Grep]
reasoning_effort: medium
---
Find facts.`
	os.WriteFile(filepath.Join(sourceDir, "researcher.md"), []byte(agentContent), 0644)

	cfg := &SubagentsConfig{
		AgentFilter: map[string][]string{
			"claude-code": {"*"},
			"codex":       {"*"},
		},
		ModelMap: map[string]map[string]string{
			"economical": {
				"claude-code": "haiku",
				"codex":       "gpt-5.6-luna",
			},
		},
	}

	targets := map[string]string{
		"claude-code": targetClaude,
		"codex":       targetCodex,
	}

	// Sync
	syncResult := SubagentsSync(sourceDir, targets, stateDir, false, cfg)
	if errs, ok := syncResult["errors"].([]string); ok && len(errs) > 0 {
		t.Fatalf("sync errors: %v", errs)
	}

	// Verify target files created
	if _, err := os.Stat(filepath.Join(targetClaude, "researcher.md")); err != nil {
		t.Errorf("claude researcher.md not created: %v", err)
	}
	if _, err := os.Stat(filepath.Join(targetCodex, "researcher.toml")); err != nil {
		t.Errorf("codex researcher.toml not created: %v", err)
	}

	// Verify status in sync
	statusResult := SubagentsStatus(sourceDir, targets, cfg)
	if unsynced, ok := statusResult["unsynced_total"].(int); !ok || unsynced != 0 {
		t.Errorf("expected unsynced_total=0, got %v", statusResult["unsynced_total"])
	}
}

func contains(s, substr string) bool {
	return filepath.Clean(s) != "" && len(s) >= len(substr) && stringContains(s, substr)
}

func stringContains(s, substr string) bool {
	for i := 0; i+len(substr) <= len(s); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}
