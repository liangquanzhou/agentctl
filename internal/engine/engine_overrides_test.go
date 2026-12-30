package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestMergePreservedServers(t *testing.T) {
	current := map[string]any{
		"browser_bridge": map[string]any{"url": "http://localhost:8764/mcp"},
		"stale":          map[string]any{"command": "old"},
	}
	desired := map[string]any{
		"context7": map[string]any{"command": "context7-mcp"},
	}

	merged := mergePreservedServers(current, desired, []string{"browser_bridge"})

	if _, ok := merged["browser_bridge"]; !ok {
		t.Fatal("preserved server should remain")
	}
	if _, ok := merged["context7"]; !ok {
		t.Fatal("managed desired server should remain")
	}
	if _, ok := merged["stale"]; ok {
		t.Fatal("unlisted current server should not be preserved")
	}
	if _, ok := desired["browser_bridge"]; ok {
		t.Fatal("merge should not mutate desired map")
	}
}

func TestBuildDesiredMCPServers_AppliesPerAgentOverrides(t *testing.T) {
	registry := map[string]map[string]any{
		"servers.json": {
			"servers": map[string]any{
				"multi-model-mcp": map[string]any{
					"command": "node",
					"args":    []any{"server.js"},
					"env": map[string]any{
						"BASE": "1",
					},
					"envRef": []any{"SHARED_TOKEN"},
				},
			},
		},
		"profiles.json": {
			"agents": map[string]any{
				"codex": map[string]any{
					"servers": []any{"multi-model-mcp"},
					"overrides": map[string]any{
						"multi-model-mcp": map[string]any{
							"env": map[string]any{
								"CALLER_AGENT": "codex",
							},
						},
					},
				},
				"claude-code": map[string]any{
					"servers": []any{"multi-model-mcp"},
					"overrides": map[string]any{
						"multi-model-mcp": map[string]any{
							"env": map[string]any{
								"CALLER_AGENT": "claude-code",
							},
						},
					},
				},
			},
			"servers": map[string]any{},
		},
		"compat.json": {
			"legacy_enabled": false,
		},
	}

	envValues := map[string]string{
		"SHARED_TOKEN": "secret",
	}

	codexDesired := buildDesiredMCPServers("codex", registry, envValues)
	claudeDesired := buildDesiredMCPServers("claude-code", registry, envValues)

	codexServer, ok := codexDesired["multi-model-mcp"].(map[string]any)
	if !ok {
		t.Fatalf("expected codex multi-model-mcp entry, got %#v", codexDesired["multi-model-mcp"])
	}
	claudeServer, ok := claudeDesired["multi-model-mcp"].(map[string]any)
	if !ok {
		t.Fatalf("expected claude multi-model-mcp entry, got %#v", claudeDesired["multi-model-mcp"])
	}

	codexEnv, ok := codexServer["env"].(map[string]string)
	if !ok {
		t.Fatalf("expected codex env map[string]string, got %#v", codexServer["env"])
	}
	claudeEnv, ok := claudeServer["env"].(map[string]string)
	if !ok {
		t.Fatalf("expected claude env map[string]string, got %#v", claudeServer["env"])
	}

	if got := codexEnv["BASE"]; got != "1" {
		t.Fatalf("expected base env to be preserved for codex, got %q", got)
	}
	if got := codexEnv["SHARED_TOKEN"]; got != "secret" {
		t.Fatalf("expected envRef to resolve for codex, got %q", got)
	}
	if got := codexEnv["CALLER_AGENT"]; got != "codex" {
		t.Fatalf("expected codex override env, got %q", got)
	}
	if got := claudeEnv["CALLER_AGENT"]; got != "claude-code" {
		t.Fatalf("expected claude override env, got %q", got)
	}
	if got := codexEnv["CALLER_AGENT"]; got == claudeEnv["CALLER_AGENT"] {
		t.Fatalf("expected per-agent overrides to stay isolated, got %q for both", got)
	}

	serversFile := registry["servers.json"]
	servers := serversFile["servers"].(map[string]any)
	base := servers["multi-model-mcp"].(map[string]any)
	baseEnv := base["env"].(map[string]any)
	if _, exists := baseEnv["CALLER_AGENT"]; exists {
		t.Fatalf("expected base server spec to remain unchanged, got %#v", baseEnv)
	}
}

func TestBuildDesiredMCPServers_ExpandsEnvRefsInArgs(t *testing.T) {
	registry := map[string]map[string]any{
		"servers.json": {
			"servers": map[string]any{
				"remote-mcp": map[string]any{
					"command": "mcp-remote",
					"args": []any{
						"http://127.0.0.1:28582/v1/example/example",
						"--header",
						"Authorization:Bearer ${MCP_TOKEN}",
						"--header",
						"literal:${UNKNOWN_TOKEN}",
					},
					"envRef": []any{"MCP_TOKEN"},
				},
			},
		},
		"profiles.json": {
			"agents": map[string]any{
				"codex": map[string]any{
					"servers": []any{"remote-mcp"},
				},
			},
			"servers": map[string]any{},
		},
		"compat.json": {
			"legacy_enabled": false,
		},
	}

	desired := buildDesiredMCPServers("codex", registry, map[string]string{
		"MCP_TOKEN": "secret-token",
	})
	server := desired["remote-mcp"].(map[string]any)
	args := server["args"].([]any)

	if got := args[2]; got != "Authorization:Bearer secret-token" {
		t.Fatalf("expected envRef placeholder to expand in args, got %#v", got)
	}
	if got := args[4]; got != "literal:${UNKNOWN_TOKEN}" {
		t.Fatalf("expected unknown placeholders to be preserved, got %#v", got)
	}
}

func TestBuildDesiredOpencode_ExpandsEnvRefsInCommandArgs(t *testing.T) {
	registry := map[string]map[string]any{
		"servers.json": {
			"servers": map[string]any{
				"remote-mcp": map[string]any{
					"command": "mcp-remote",
					"args": []any{
						"http://127.0.0.1:28582/v1/example/example",
						"--header",
						"Authorization:Bearer ${MCP_TOKEN}",
					},
					"envRef": []any{"MCP_TOKEN"},
				},
			},
		},
		"profiles.json": {
			"agents": map[string]any{
				"opencode": map[string]any{
					"servers": []any{"remote-mcp"},
				},
			},
			"servers": map[string]any{},
		},
		"compat.json": {
			"legacy_enabled": false,
		},
	}

	desired := buildDesiredOpencode("opencode", registry, map[string]string{
		"MCP_TOKEN": "secret-token",
	})
	server := desired["remote-mcp"].(map[string]any)
	command := server["command"].([]any)

	if got := command[3]; got != "Authorization:Bearer secret-token" {
		t.Fatalf("expected envRef placeholder to expand in opencode command args, got %#v", got)
	}
}

func TestBuildDesiredOpencode_AppliesPerAgentOverrides(t *testing.T) {
	registry := map[string]map[string]any{
		"servers.json": {
			"servers": map[string]any{
				"multi-model-mcp": map[string]any{
					"command": "node",
					"args":    []any{"server.js"},
				},
			},
		},
		"profiles.json": {
			"agents": map[string]any{
				"opencode": map[string]any{
					"servers": []any{"multi-model-mcp"},
					"overrides": map[string]any{
						"multi-model-mcp": map[string]any{
							"env": map[string]any{
								"CALLER_AGENT": "opencode",
							},
						},
					},
				},
			},
			"servers": map[string]any{},
		},
		"compat.json": {
			"legacy_enabled": false,
		},
	}

	desired := buildDesiredOpencode("opencode", registry, map[string]string{})
	server, ok := desired["multi-model-mcp"].(map[string]any)
	if !ok {
		t.Fatalf("expected opencode multi-model-mcp entry, got %#v", desired["multi-model-mcp"])
	}

	env, ok := server["environment"].(map[string]string)
	if !ok {
		t.Fatalf("expected opencode environment map[string]string, got %#v", server["environment"])
	}
	if got := env["CALLER_AGENT"]; got != "opencode" {
		t.Fatalf("expected opencode override env, got %q", got)
	}
}

func TestBuildDesiredMCPServers_StreamableHTTPPerAgent(t *testing.T) {
	const secretSentinel = "must-not-be-materialized"
	registry := map[string]map[string]any{
		"servers.json": {
			"servers": map[string]any{
				"remote-mcp": map[string]any{
					"transport": "streamable_http",
					"url":       "http://127.0.0.1:28582/v1/example/example",
					"headers": map[string]any{
						"project-code": "example_project",
					},
					"bearerTokenEnvRef":   "MCP_TOKEN",
					"startup_timeout_sec": float64(120),
				},
				"public-remote-mcp": map[string]any{
					"transport": "streamable_http",
					"url":       "http://127.0.0.1:28582/v1/example/example",
					"headers": map[string]any{
						"project-code": "example_project",
					},
				},
			},
		},
		"profiles.json": {
			"agents":  map[string]any{},
			"servers": map[string]any{},
		},
		"compat.json": {
			"legacy_enabled": false,
		},
	}
	for _, agent := range []string{"claude-code", "codex", "smartwork", "kimi-code", "antigravity"} {
		registry["profiles.json"]["agents"].(map[string]any)[agent] = map[string]any{
			"servers": []any{"remote-mcp"},
		}
	}

	tests := []struct {
		agent  string
		server string
		want   map[string]any
	}{
		{
			agent:  "claude-code",
			server: "remote-mcp",
			want: map[string]any{
				"type": "http",
				"url":  "http://127.0.0.1:28582/v1/example/example",
				"headers": map[string]string{
					"project-code":  "example_project",
					"Authorization": "Bearer ${MCP_TOKEN}",
				},
			},
		},
		{
			agent:  "codex",
			server: "remote-mcp",
			want: map[string]any{
				"url":                  "http://127.0.0.1:28582/v1/example/example",
				"bearer_token_env_var": "MCP_TOKEN",
				"http_headers": map[string]string{
					"project-code": "example_project",
				},
				"startup_timeout_sec": int64(120),
			},
		},
		{
			agent:  "smartwork",
			server: "remote-mcp",
			want: map[string]any{
				"url":                  "http://127.0.0.1:28582/v1/example/example",
				"bearer_token_env_var": "MCP_TOKEN",
				"http_headers": map[string]string{
					"project-code": "example_project",
				},
				"startup_timeout_sec": int64(120),
			},
		},
		{
			agent:  "kimi-code",
			server: "remote-mcp",
			want: map[string]any{
				"url":               "http://127.0.0.1:28582/v1/example/example",
				"bearerTokenEnvVar": "MCP_TOKEN",
				"headers": map[string]string{
					"project-code": "example_project",
				},
			},
		},
		{
			agent:  "antigravity",
			server: "remote-mcp",
			want: map[string]any{
				"serverUrl": "http://127.0.0.1:28582/v1/example/example",
				"headers": map[string]string{
					"project-code":  "example_project",
					"Authorization": "Bearer " + secretSentinel,
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.agent, func(t *testing.T) {
			desired := buildDesiredMCPServers(tt.agent, registry, map[string]string{
				"MCP_TOKEN": secretSentinel,
			})
			got, ok := desired[tt.server].(map[string]any)
			if !ok {
				t.Fatalf("expected remote server object, got %#v", desired[tt.server])
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("unexpected %s remote config:\n got: %#v\nwant: %#v", tt.agent, got, tt.want)
			}
			encoded, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			if tt.agent != "antigravity" && strings.Contains(string(encoded), secretSentinel) {
				t.Fatalf("remote config materialized bearer token: %s", encoded)
			}
			if tt.agent == "antigravity" && !strings.Contains(string(encoded), secretSentinel) {
				t.Fatalf("Antigravity config did not materialize bearer token: %s", encoded)
			}
		})
	}
}

func TestResolvedServerSpec_TransportOverrideClearsMutuallyExclusiveFields(t *testing.T) {
	registry := map[string]map[string]any{
		"servers.json": {
			"servers": map[string]any{
				"remote-to-stdio": map[string]any{
					"transport":         "streamable_http",
					"url":               "https://example.test/mcp",
					"headers":           map[string]any{"project-code": "example"},
					"bearerTokenEnvRef": "MCP_TOKEN",
				},
				"stdio-to-remote": map[string]any{
					"command": "mcp-server",
					"args":    []any{"--serve"},
					"env":     map[string]any{"STATIC": "1"},
					"envRef":  []any{"MCP_TOKEN"},
				},
			},
		},
		"profiles.json": {
			"agents": map[string]any{
				"antigravity": map[string]any{
					"overrides": map[string]any{
						"remote-to-stdio": map[string]any{
							"transport": "stdio",
							"command":   "bridge-command",
							"args":      []any{"--fallback"},
						},
					},
				},
				"codex": map[string]any{
					"overrides": map[string]any{
						"stdio-to-remote": map[string]any{
							"transport":         "streamable_http",
							"url":               "https://example.test/mcp",
							"bearerTokenEnvRef": "MCP_TOKEN",
						},
					},
				},
			},
		},
	}

	stdio := resolvedServerSpec("antigravity", "remote-to-stdio", registry)
	for _, field := range []string{"url", "headers", "bearerTokenEnvRef"} {
		if _, exists := stdio[field]; exists {
			t.Errorf("remote-to-stdio override retained remote field %q: %#v", field, stdio)
		}
	}
	remote := resolvedServerSpec("codex", "stdio-to-remote", registry)
	for _, field := range []string{"command", "args", "env", "envRef"} {
		if _, exists := remote[field]; exists {
			t.Errorf("stdio-to-remote override retained stdio field %q: %#v", field, remote)
		}
	}
}

func TestBuildDesiredMCPServers_AntigravityOmniFallsBackToStdio(t *testing.T) {
	registry := map[string]map[string]any{
		"servers.json": {
			"servers": map[string]any{
				"omni-bench": map[string]any{
					"transport":         "streamable_http",
					"url":               "http://127.0.0.1:28582/v1/omni_bench_mcp/omni-bench",
					"bearerTokenEnvRef": "MCP_TOKEN",
				},
			},
		},
		"profiles.json": {
			"agents": map[string]any{
				"antigravity": map[string]any{
					"servers": []any{"omni-bench"},
					"overrides": map[string]any{
						"omni-bench": map[string]any{
							"transport": "stdio",
							"command":   "didi-mcp-remote",
							"args":      []any{"--fallback"},
							"env":       map[string]any{"STATIC": "1"},
						},
					},
				},
			},
			"servers": map[string]any{},
		},
		"compat.json": {"legacy_enabled": false},
	}

	desired := buildDesiredMCPServers("antigravity", registry, map[string]string{
		"MCP_TOKEN": "must-not-be-materialized",
	})
	got := desired["omni-bench"].(map[string]any)
	want := map[string]any{
		"command": "didi-mcp-remote",
		"args":    []any{"--fallback"},
		"env":     map[string]string{"STATIC": "1"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected Antigravity stdio fallback:\n got: %#v\nwant: %#v", got, want)
	}
}

func TestPlanAndApplyMaterializesAntigravityBearerButRedactsPlanOutput(t *testing.T) {
	const secretEnv = "AGENTCTL_TEST_ANTIGRAVITY_BEARER"
	const secretSentinel = "antigravity-secret-sentinel"
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv(secretEnv, secretSentinel)
	ResetAgentSpecsCache()
	t.Cleanup(ResetAgentSpecsCache)

	configDir := t.TempDir()
	mcpDir := filepath.Join(configDir, "mcp")
	if err := os.MkdirAll(mcpDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeRegistryFile := func(name string, value map[string]any) {
		t.Helper()
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(mcpDir, name), encoded, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	metadata := map[string]any{
		"schema_version": "1",
		"generated_at":   "2026-08-11T00:00:00Z",
		"managed_by":     "agentctl",
	}
	writeRegistryFile("servers.json", map[string]any{
		"schema_version": metadata["schema_version"],
		"generated_at":   metadata["generated_at"],
		"managed_by":     metadata["managed_by"],
		"servers": map[string]any{
			"omni-bench": map[string]any{
				"transport":         "streamable_http",
				"url":               "http://127.0.0.1:28582/v1/omni_bench_mcp/omni-bench",
				"bearerTokenEnvRef": secretEnv,
			},
		},
	})
	writeRegistryFile("profiles.json", map[string]any{
		"schema_version": metadata["schema_version"],
		"generated_at":   metadata["generated_at"],
		"managed_by":     metadata["managed_by"],
		"agents": map[string]any{
			"antigravity": map[string]any{
				"servers":   []any{"omni-bench"},
				"overrides": map[string]any{},
			},
		},
		"servers": map[string]any{},
	})
	writeRegistryFile("compat.json", map[string]any{
		"schema_version":       metadata["schema_version"],
		"generated_at":         metadata["generated_at"],
		"managed_by":           metadata["managed_by"],
		"legacy_enabled":       false,
		"profilesPerAgent_map": map[string]any{},
		"disabled_map":         map[string]any{},
	})

	secretsDir := t.TempDir()
	result, err := Plan(configDir, secretsDir)
	if err != nil {
		t.Fatalf("Plan should support Antigravity bearer materialization: %v", err)
	}
	if len(result.Agents) != 1 || result.Agents[0].Agent != "antigravity" {
		t.Fatalf("unexpected plan agents: %#v", result.Agents)
	}
	materialized, err := json.Marshal(result.Agents[0].Desired)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(materialized), secretSentinel) {
		t.Fatalf("internal desired state did not contain materialized bearer: %s", materialized)
	}
	publicPlan, err := json.Marshal(result.ToMap())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(publicPlan), secretSentinel) {
		t.Fatalf("public plan output exposed materialized bearer: %s", publicPlan)
	}

	stateDir := filepath.Join(homeDir, ".local", "state", "agentctl")
	if _, err := Apply(configDir, secretsDir, stateDir, false, "", "test"); err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	targetPath := filepath.Join(homeDir, ".gemini", "antigravity", "mcp_config.json")
	target, err := os.ReadFile(targetPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(target), secretSentinel) {
		t.Fatalf("Antigravity target did not contain materialized bearer: %s", target)
	}
	info, err := os.Stat(targetPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("Antigravity target mode = %04o, want 0600", got)
	}

	stable, err := Plan(configDir, secretsDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(stable.Agents) != 1 || stable.Agents[0].Changed {
		t.Fatalf("plan should be stable after apply: %#v", stable.Agents)
	}
}

func TestPlanRejectsMissingAntigravityBearerSecret(t *testing.T) {
	const missingSecretEnv = "AGENTCTL_TEST_MISSING_ANTIGRAVITY_BEARER"
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	ResetAgentSpecsCache()
	t.Cleanup(ResetAgentSpecsCache)

	configDir := t.TempDir()
	mcpDir := filepath.Join(configDir, "mcp")
	if err := os.MkdirAll(mcpDir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name string, value map[string]any) {
		t.Helper()
		value["schema_version"] = "1"
		value["generated_at"] = "2026-08-11T00:00:00Z"
		value["managed_by"] = "agentctl"
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(mcpDir, name), encoded, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("servers.json", map[string]any{
		"schema_version": "1",
		"servers": map[string]any{
			"omni-bench": map[string]any{
				"transport":         "streamable_http",
				"url":               "http://127.0.0.1:28582/v1/omni_bench_mcp/omni-bench",
				"bearerTokenEnvRef": missingSecretEnv,
			},
		},
	})
	write("profiles.json", map[string]any{
		"schema_version": "1",
		"agents": map[string]any{
			"antigravity": map[string]any{"servers": []any{"omni-bench"}},
		},
		"servers": map[string]any{},
	})
	write("compat.json", map[string]any{"schema_version": "1", "legacy_enabled": false})

	_, err := Plan(configDir, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "Antigravity bearer secret is unavailable") {
		t.Fatalf("Plan should fail closed when the bearer secret is unavailable, got %v", err)
	}
	if strings.Contains(err.Error(), missingSecretEnv) {
		t.Fatalf("Plan error exposed bearer reference name: %v", err)
	}
}

func TestBuildDesiredOpencode_StreamableHTTP(t *testing.T) {
	const secretSentinel = "must-not-be-materialized"
	registry := map[string]map[string]any{
		"servers.json": {
			"servers": map[string]any{
				"remote-mcp": map[string]any{
					"transport": "streamable_http",
					"url":       "http://127.0.0.1:28582/v1/example/example",
					"headers": map[string]any{
						"project-code": "example_project",
					},
					"bearerTokenEnvRef": "MCP_TOKEN",
				},
			},
		},
		"profiles.json": {
			"agents": map[string]any{
				"opencode": map[string]any{
					"servers": []any{"remote-mcp"},
				},
			},
			"servers": map[string]any{},
		},
		"compat.json": {
			"legacy_enabled": false,
		},
	}

	desired := buildDesiredOpencode("opencode", registry, map[string]string{
		"MCP_TOKEN": secretSentinel,
	})
	got := desired["remote-mcp"].(map[string]any)
	want := map[string]any{
		"type": "remote",
		"url":  "http://127.0.0.1:28582/v1/example/example",
		// OpenCode v2: no enabled field; enabled is the default. Only a
		// disabled server emits {"disabled": true}.
		"headers": map[string]string{
			"project-code":  "example_project",
			"Authorization": "Bearer {env:MCP_TOKEN}",
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected opencode remote config:\n got: %#v\nwant: %#v", got, want)
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), secretSentinel) {
		t.Fatalf("opencode config materialized bearer token: %s", encoded)
	}
}

func TestBuildDesiredMCPServers_PreservesEnabledAndCwd(t *testing.T) {
	registry := map[string]map[string]any{
		"servers.json": {
			"servers": map[string]any{
				"disabled-server": map[string]any{
					"command": "node",
					"args":    []any{"disabled.js"},
					"enabled": false,
					"cwd":     "/custom/path",
				},
			},
		},
		"profiles.json": {
			"agents": map[string]any{
				"codex": map[string]any{
					"servers": []any{"disabled-server"},
				},
			},
			"servers": map[string]any{},
		},
		"compat.json": {
			"legacy_enabled": false,
		},
	}

	desired := buildDesiredMCPServers("codex", registry, nil)
	server, ok := desired["disabled-server"].(map[string]any)
	if !ok {
		t.Fatalf("expected disabled-server entry, got %#v", desired["disabled-server"])
	}

	if enabled, ok := server["enabled"].(bool); !ok || enabled != false {
		t.Errorf("expected enabled=false, got %v", server["enabled"])
	}
	if cwd, ok := server["cwd"].(string); !ok || cwd != "/custom/path" {
		t.Errorf("expected cwd='/custom/path', got %v", server["cwd"])
	}
}
