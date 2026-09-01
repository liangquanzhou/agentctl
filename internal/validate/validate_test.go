package validate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func configFixture() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "testdata", "config")
}

// ── Missing files ────────────────────────────────────────────────────

func TestValidateMissingFiles(t *testing.T) {
	tmp := t.TempDir()

	ok, errs := ValidateConfig(tmp)
	if ok {
		t.Fatal("ValidateConfig should fail for empty dir, got ok=true")
	}

	if len(errs) == 0 {
		t.Fatal("ValidateConfig returned no errors for empty dir")
	}

	// Should report missing MCP files: servers.json, profiles.json, compat.json.
	foundMissing := map[string]bool{
		"servers.json":  false,
		"profiles.json": false,
		"compat.json":   false,
	}
	for _, errMsg := range errs {
		for filename := range foundMissing {
			if strings.Contains(errMsg, filename) && strings.Contains(errMsg, "missing file") {
				foundMissing[filename] = true
			}
		}
	}
	for filename, found := range foundMissing {
		if !found {
			t.Errorf("expected missing file error for %q, not found in: %v", filename, errs)
		}
	}
}

// ── Fixture config passes validation ─────────────────────────────────

func TestValidateFixtureOK(t *testing.T) {
	ok, errs := ValidateConfig(configFixture())
	if !ok {
		t.Errorf("ValidateConfig should pass for fixture config, got errors: %v", errs)
	}
	if len(errs) != 0 {
		t.Errorf("ValidateConfig returned errors for valid fixture: %v", errs)
	}
}

func TestValidateMCPServerArgPolicies(t *testing.T) {
	base := func() map[string]any {
		return map[string]any{
			"schema_version": "1",
			"generated_at":   "2026-08-11T00:00:00Z",
			"managed_by":     "agentctl",
			"policies": map[string]any{
				"forbid_authorization_headers_in_args": true,
				"forbid_envref_in_args":                true,
			},
			"servers": map[string]any{
				"safe": map[string]any{
					"args": []any{"--auth-ref", "MCP_TOKEN", "--secrets-file", "/safe/path"},
				},
			},
		}
	}

	if got := validateMCPSchema("servers.json", base()); got != "" {
		t.Fatalf("safe auth reference rejected: %s", got)
	}

	t.Run("authorization header", func(t *testing.T) {
		data := base()
		data["servers"].(map[string]any)["unsafe"] = map[string]any{
			"args": []any{"--header", "Authorization:Bearer sensitive-value"},
		}
		got := validateMCPSchema("servers.json", data)
		if !strings.Contains(got, "Authorization headers are forbidden") {
			t.Fatalf("expected Authorization policy error, got %q", got)
		}
		if strings.Contains(got, "sensitive-value") {
			t.Fatalf("policy error leaked argument value: %q", got)
		}
	})

	t.Run("braced envRef placeholder", func(t *testing.T) {
		data := base()
		data["servers"].(map[string]any)["unsafe"] = map[string]any{
			"args":   []any{"token=${MCP_TOKEN}"},
			"envRef": []any{"MCP_TOKEN"},
		}
		got := validateMCPSchema("servers.json", data)
		if !strings.Contains(got, "envRef 'MCP_TOKEN' is forbidden in args") {
			t.Fatalf("expected envRef policy error, got %q", got)
		}
	})

	t.Run("shell envRef placeholder", func(t *testing.T) {
		data := base()
		data["servers"].(map[string]any)["unsafe"] = map[string]any{
			"args":   []any{"token=$MCP_TOKEN:sensitive-value"},
			"envRef": []any{"MCP_TOKEN"},
		}
		got := validateMCPSchema("servers.json", data)
		if !strings.Contains(got, "envRef 'MCP_TOKEN' is forbidden in args") {
			t.Fatalf("expected shell envRef policy error, got %q", got)
		}
		if strings.Contains(got, "sensitive-value") {
			t.Fatalf("shell envRef policy error leaked argument value: %q", got)
		}
	})

	t.Run("shell envRef boundary", func(t *testing.T) {
		data := base()
		data["servers"].(map[string]any)["safe-boundaries"] = map[string]any{
			"args": []any{
				"$MCP_TOKEN2",
				"$MCP_TOKEN_SUFFIX",
				"${MCP_TOKEN2}",
				"${MCP_TOKEN_SUFFIX}",
			},
			"envRef": []any{"MCP_TOKEN"},
		}
		if got := validateMCPSchema("servers.json", data); got != "" {
			t.Fatalf("shell variable prefix produced a false positive: %q", got)
		}
	})

	t.Run("unknown policy", func(t *testing.T) {
		data := base()
		data["policies"].(map[string]any)["forbid_auth_in_arv"] = true
		if got := validateMCPSchema("servers.json", data); !strings.Contains(got, "unsupported MCP policy") {
			t.Fatalf("expected unknown policy error, got %q", got)
		}
	})
}

func TestValidateMCPServerArgPoliciesCoverAgentOverrides(t *testing.T) {
	servers := map[string]any{
		"policies": map[string]any{
			"forbid_authorization_headers_in_args": true,
			"forbid_envref_in_args":                true,
		},
		"servers": map[string]any{
			"base-env": map[string]any{
				"args":   []any{"--safe"},
				"envRef": []any{"MCP_TOKEN"},
			},
			"base-args": map[string]any{
				"args": []any{"token=$MCP_TOKEN"},
			},
		},
	}
	profiles := map[string]any{
		"agents": map[string]any{
			"codex": map[string]any{
				"servers": []any{"base-env", "base-args"},
				"overrides": map[string]any{
					"base-env": map[string]any{
						"args": []any{"--header", "Authorization:Bearer hidden"},
					},
					"base-args": map[string]any{
						"envRef": []any{"MCP_TOKEN"},
					},
				},
			},
		},
	}
	compat := map[string]any{
		"legacy_enabled":       false,
		"profilesPerAgent_map": map[string]any{},
		"disabled_map":         map[string]any{},
	}
	errors := crossCheckMCP(servers, profiles, compat)
	joined := strings.Join(errors, " | ")
	if !strings.Contains(joined, "Authorization headers are forbidden") {
		t.Fatalf("override Authorization header bypassed policy: %v", errors)
	}
	if !strings.Contains(joined, "envRef 'MCP_TOKEN' is forbidden in args") {
		t.Fatalf("split args/envRef override bypassed policy: %v", errors)
	}
	if strings.Contains(joined, "hidden") {
		t.Fatalf("override policy error leaked argument value: %q", joined)
	}
}

func TestValidateMCPStreamableHTTPServer(t *testing.T) {
	base := func(spec map[string]any) map[string]any {
		return map[string]any{
			"schema_version": "1",
			"generated_at":   "2026-08-11T00:00:00Z",
			"managed_by":     "agentctl",
			"servers": map[string]any{
				"remote": spec,
			},
		}
	}
	valid := map[string]any{
		"transport": "streamable_http",
		"url":       "http://127.0.0.1:28582/v1/example/example",
		"headers": map[string]any{
			"project-code": "example_project",
		},
		"bearerTokenEnvRef": "MCP_TOKEN",
	}
	if got := validateMCPSchema("servers.json", base(valid)); got != "" {
		t.Fatalf("valid streamable HTTP server rejected: %s", got)
	}

	authenticated := func(serverURL string) map[string]any {
		return map[string]any{
			"transport":         "streamable_http",
			"url":               serverURL,
			"bearerTokenEnvRef": "MCP_TOKEN",
		}
	}
	for name, serverURL := range map[string]string{
		"localhost":      "http://localhost:28582/mcp",
		"localhost fqdn": "http://localhost.:28582/mcp",
		"127 slash 8":    "http://127.255.1.2:28582/mcp",
		"ipv6 loopback":  "http://[::1]:28582/mcp",
		"remote HTTPS":   "https://mcphub.intra.xiaojukeji.com/mcp",
	} {
		t.Run("authenticated "+name, func(t *testing.T) {
			if got := validateMCPSchema("servers.json", base(authenticated(serverURL))); got != "" {
				t.Fatalf("safe authenticated endpoint rejected: %s", got)
			}
		})
	}
	if got := validateMCPSchema("servers.json", base(map[string]any{
		"transport": "streamable_http",
		"url":       "http://example.test/mcp",
	})); got != "" {
		t.Fatalf("unauthenticated HTTP endpoint should remain valid: %s", got)
	}

	for name, serverURL := range map[string]string{
		"remote hostname":  "http://mcphub.intra.xiaojukeji.com/private/path",
		"private address":  "http://10.0.0.1/private/path",
		"localhost suffix": "http://localhost.attacker.test/private/path",
		"wildcard address": "http://0.0.0.0/private/path",
	} {
		t.Run("authenticated plaintext "+name, func(t *testing.T) {
			spec := authenticated(serverURL)
			spec["bearerTokenEnvRef"] = "SENSITIVE_BEARER_REFERENCE"
			got := validateMCPSchema("servers.json", base(spec))
			if !strings.Contains(got, "authenticated streamable_http requires HTTPS unless the host is loopback") {
				t.Fatalf("expected authenticated HTTP rejection, got %q", got)
			}
			if strings.Contains(got, serverURL) || strings.Contains(got, "SENSITIVE_BEARER_REFERENCE") {
				t.Fatalf("authenticated HTTP validation error leaked URL or bearer reference: %q", got)
			}
		})
	}

	tests := []struct {
		name string
		spec map[string]any
		want string
	}{
		{
			name: "unknown transport",
			spec: map[string]any{"transport": "websocket"},
			want: "transport must be stdio or streamable_http",
		},
		{
			name: "missing URL",
			spec: map[string]any{"transport": "streamable_http"},
			want: "url must be an absolute HTTP(S) URL",
		},
		{
			name: "invalid URL",
			spec: map[string]any{"transport": "streamable_http", "url": "relative/path"},
			want: "url must be an absolute HTTP(S) URL",
		},
		{
			name: "mixed stdio command",
			spec: map[string]any{
				"transport": "streamable_http",
				"url":       "https://example.test/mcp",
				"command":   "mcp-server",
			},
			want: "command is not allowed",
		},
		{
			name: "invalid header value",
			spec: map[string]any{
				"transport": "streamable_http",
				"url":       "https://example.test/mcp",
				"headers": map[string]any{
					"project-code": 42,
				},
			},
			want: "headers must contain string keys and values",
		},
		{
			name: "literal authorization header",
			spec: map[string]any{
				"transport": "streamable_http",
				"url":       "https://example.test/mcp",
				"headers": map[string]any{
					"Authorization": "Bearer sensitive-value",
				},
			},
			want: "Authorization header is not allowed",
		},
		{
			name: "invalid bearer reference",
			spec: map[string]any{
				"transport":         "streamable_http",
				"url":               "https://example.test/mcp",
				"bearerTokenEnvRef": "not-valid-name",
			},
			want: "bearerTokenEnvRef must be an environment variable name",
		},
		{
			name: "remote field on stdio",
			spec: map[string]any{
				"command": "mcp-server",
				"url":     "https://example.test/mcp",
			},
			want: "url is only allowed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := validateMCPSchema("servers.json", base(tt.spec))
			if !strings.Contains(got, tt.want) {
				t.Fatalf("expected error containing %q, got %q", tt.want, got)
			}
			if strings.Contains(got, "sensitive-value") {
				t.Fatalf("validation error leaked header value: %q", got)
			}
		})
	}

	if got := validateMCPSchema("servers.json", base(map[string]any{
		"command": "mcp-server",
		"args":    []any{"--safe"},
	})); got != "" {
		t.Fatalf("legacy stdio server should remain valid: %s", got)
	}
}

func TestValidateMCPStreamableHTTPServerCoversAgentOverrides(t *testing.T) {
	servers := map[string]any{
		"servers": map[string]any{
			"remote": map[string]any{
				"transport": "streamable_http",
				"url":       "https://example.test/mcp",
			},
		},
	}
	profiles := map[string]any{
		"agents": map[string]any{
			"codex": map[string]any{
				"servers": []any{"remote"},
				"overrides": map[string]any{
					"remote": map[string]any{
						"url": "relative/path",
					},
				},
			},
		},
	}
	compat := map[string]any{
		"legacy_enabled": false,
	}
	errors := crossCheckMCP(servers, profiles, compat)
	if joined := strings.Join(errors, " | "); !strings.Contains(joined, "url must be an absolute HTTP(S) URL") {
		t.Fatalf("invalid remote override bypassed validation: %v", errors)
	}
}

func TestValidateMCPStreamableHTTPTransportSwitchOverrides(t *testing.T) {
	servers := map[string]any{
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
	}
	profiles := map[string]any{
		"agents": map[string]any{
			"antigravity": map[string]any{
				"servers": []any{"remote-to-stdio"},
				"overrides": map[string]any{
					"remote-to-stdio": map[string]any{
						"transport": "stdio",
						"command":   "bridge-command",
						"args":      []any{"--fallback"},
					},
				},
			},
			"codex": map[string]any{
				"servers": []any{"stdio-to-remote"},
				"overrides": map[string]any{
					"stdio-to-remote": map[string]any{
						"transport":         "streamable_http",
						"url":               "https://example.test/mcp",
						"bearerTokenEnvRef": "MCP_TOKEN",
					},
				},
			},
		},
	}
	compat := map[string]any{"legacy_enabled": false}
	if errors := crossCheckMCP(servers, profiles, compat); len(errors) != 0 {
		t.Fatalf("valid transport-switch overrides rejected: %v", errors)
	}
}

func TestValidateMCPStreamableHTTPAntigravityBearerAllowedForMaterialization(t *testing.T) {
	servers := map[string]any{
		"servers": map[string]any{
			"omni-bench": map[string]any{
				"transport":         "streamable_http",
				"url":               "http://127.0.0.1:28582/v1/omni_bench_mcp/omni-bench",
				"bearerTokenEnvRef": "MCP_TOKEN",
			},
		},
	}
	profiles := map[string]any{
		"agents": map[string]any{
			"antigravity": map[string]any{
				"servers":   []any{"omni-bench"},
				"overrides": map[string]any{},
			},
		},
	}
	compat := map[string]any{"legacy_enabled": false}
	errors := crossCheckMCP(servers, profiles, compat)
	if len(errors) != 0 {
		t.Fatalf("Antigravity bearer reference should be materialized by the renderer: %v", errors)
	}
}

// ── legacy_enabled=false requires empty maps ─────────────────────────

func TestValidateLegacyFalseRequiresEmptyMaps(t *testing.T) {
	tmp := t.TempDir()
	mcpDir := filepath.Join(tmp, "mcp")
	os.MkdirAll(mcpDir, 0o755)

	// servers.json -- valid, with one server.
	writeJSON(t, filepath.Join(mcpDir, "servers.json"), map[string]any{
		"schema_version": "1.0.0",
		"generated_at":   "2026-02-15T00:00:00Z",
		"managed_by":     "agentctl",
		"servers": map[string]any{
			"test-server": map[string]any{
				"runtime": "node",
				"command": "/usr/bin/test",
			},
		},
	})

	// profiles.json -- references the server correctly.
	writeJSON(t, filepath.Join(mcpDir, "profiles.json"), map[string]any{
		"schema_version": "1.0.0",
		"generated_at":   "2026-02-15T00:00:00Z",
		"managed_by":     "agentctl",
		"agents": map[string]any{
			"claude-code": map[string]any{
				"servers": []any{"test-server"},
			},
		},
		"servers": map[string]any{},
	})

	// compat.json -- legacy_enabled=false BUT non-empty maps.
	writeJSON(t, filepath.Join(mcpDir, "compat.json"), map[string]any{
		"schema_version": "1.0.0",
		"generated_at":   "2026-02-15T00:00:00Z",
		"managed_by":     "agentctl",
		"legacy_enabled": false,
		"profilesPerAgent_map": map[string]any{
			"claude-code": "default",
		},
		"disabled_map": map[string]any{},
	})

	ok, errs := ValidateConfig(tmp)
	if ok {
		t.Fatal("ValidateConfig should fail when legacy_enabled=false with non-empty maps")
	}

	foundLegacyErr := false
	for _, errMsg := range errs {
		if strings.Contains(errMsg, "legacy_enabled=false") {
			foundLegacyErr = true
			break
		}
	}
	if !foundLegacyErr {
		t.Errorf("expected legacy_enabled constraint error, got: %v", errs)
	}
}

// ── legacy_enabled=false with empty maps is OK ───────────────────────

func TestValidateLegacyFalseEmptyMapsOK(t *testing.T) {
	tmp := t.TempDir()
	mcpDir := filepath.Join(tmp, "mcp")
	os.MkdirAll(mcpDir, 0o755)

	writeJSON(t, filepath.Join(mcpDir, "servers.json"), map[string]any{
		"schema_version": "1.0.0",
		"generated_at":   "2026-02-15T00:00:00Z",
		"managed_by":     "agentctl",
		"servers":        map[string]any{},
	})

	writeJSON(t, filepath.Join(mcpDir, "profiles.json"), map[string]any{
		"schema_version": "1.0.0",
		"generated_at":   "2026-02-15T00:00:00Z",
		"managed_by":     "agentctl",
		"agents":         map[string]any{},
		"servers":        map[string]any{},
	})

	writeJSON(t, filepath.Join(mcpDir, "compat.json"), map[string]any{
		"schema_version":       "1.0.0",
		"generated_at":         "2026-02-15T00:00:00Z",
		"managed_by":           "agentctl",
		"legacy_enabled":       false,
		"profilesPerAgent_map": map[string]any{},
		"disabled_map":         map[string]any{},
	})

	ok, errs := ValidateConfig(tmp)
	if !ok {
		t.Errorf("ValidateConfig should pass with legacy_enabled=false and empty maps, got errors: %v", errs)
	}
}

// ── Invalid JSON triggers error ──────────────────────────────────────

func TestValidateInvalidJSON(t *testing.T) {
	tmp := t.TempDir()
	mcpDir := filepath.Join(tmp, "mcp")
	os.MkdirAll(mcpDir, 0o755)

	// Write valid servers.json and profiles.json, but broken compat.json.
	writeJSON(t, filepath.Join(mcpDir, "servers.json"), map[string]any{
		"schema_version": "1.0.0",
		"generated_at":   "2026-02-15T00:00:00Z",
		"managed_by":     "agentctl",
		"servers":        map[string]any{},
	})

	writeJSON(t, filepath.Join(mcpDir, "profiles.json"), map[string]any{
		"schema_version": "1.0.0",
		"generated_at":   "2026-02-15T00:00:00Z",
		"managed_by":     "agentctl",
		"agents":         map[string]any{},
		"servers":        map[string]any{},
	})

	// Write invalid JSON to compat.json.
	os.WriteFile(filepath.Join(mcpDir, "compat.json"), []byte(`{broken json`), 0o644)

	ok, errs := ValidateConfig(tmp)
	if ok {
		t.Fatal("ValidateConfig should fail with invalid JSON, got ok=true")
	}

	foundJSONErr := false
	for _, errMsg := range errs {
		if strings.Contains(errMsg, "invalid json") {
			foundJSONErr = true
			break
		}
	}
	if !foundJSONErr {
		t.Errorf("expected 'invalid json' error, got: %v", errs)
	}
}

// ── Missing schema_version triggers error ────────────────────────────

func TestValidateMissingSchemaVersion(t *testing.T) {
	tmp := t.TempDir()
	mcpDir := filepath.Join(tmp, "mcp")
	os.MkdirAll(mcpDir, 0o755)

	// servers.json missing schema_version.
	writeJSON(t, filepath.Join(mcpDir, "servers.json"), map[string]any{
		"generated_at": "2026-02-15T00:00:00Z",
		"managed_by":   "agentctl",
		"servers":      map[string]any{},
	})

	writeJSON(t, filepath.Join(mcpDir, "profiles.json"), map[string]any{
		"schema_version": "1.0.0",
		"generated_at":   "2026-02-15T00:00:00Z",
		"managed_by":     "agentctl",
		"agents":         map[string]any{},
		"servers":        map[string]any{},
	})

	writeJSON(t, filepath.Join(mcpDir, "compat.json"), map[string]any{
		"schema_version":       "1.0.0",
		"generated_at":         "2026-02-15T00:00:00Z",
		"managed_by":           "agentctl",
		"legacy_enabled":       true,
		"profilesPerAgent_map": map[string]any{},
		"disabled_map":         map[string]any{},
	})

	ok, errs := ValidateConfig(tmp)
	if ok {
		t.Fatal("ValidateConfig should fail with missing schema_version")
	}

	foundSchemaErr := false
	for _, errMsg := range errs {
		if strings.Contains(errMsg, "schema_version") {
			foundSchemaErr = true
			break
		}
	}
	if !foundSchemaErr {
		t.Errorf("expected schema_version error, got: %v", errs)
	}
}

// ── Unknown server reference triggers error ──────────────────────────

func TestValidateUnknownServerReference(t *testing.T) {
	tmp := t.TempDir()
	mcpDir := filepath.Join(tmp, "mcp")
	os.MkdirAll(mcpDir, 0o755)

	writeJSON(t, filepath.Join(mcpDir, "servers.json"), map[string]any{
		"schema_version": "1.0.0",
		"generated_at":   "2026-02-15T00:00:00Z",
		"managed_by":     "agentctl",
		"servers":        map[string]any{},
	})

	// profiles.json references "nonexistent" server.
	writeJSON(t, filepath.Join(mcpDir, "profiles.json"), map[string]any{
		"schema_version": "1.0.0",
		"generated_at":   "2026-02-15T00:00:00Z",
		"managed_by":     "agentctl",
		"agents": map[string]any{
			"claude-code": map[string]any{
				"servers": []any{"nonexistent"},
			},
		},
		"servers": map[string]any{},
	})

	writeJSON(t, filepath.Join(mcpDir, "compat.json"), map[string]any{
		"schema_version":       "1.0.0",
		"generated_at":         "2026-02-15T00:00:00Z",
		"managed_by":           "agentctl",
		"legacy_enabled":       true,
		"profilesPerAgent_map": map[string]any{},
		"disabled_map":         map[string]any{},
	})

	ok, errs := ValidateConfig(tmp)
	if ok {
		t.Fatal("ValidateConfig should fail with unknown server reference")
	}

	foundRef := false
	for _, errMsg := range errs {
		if strings.Contains(errMsg, "unknown server") && strings.Contains(errMsg, "nonexistent") {
			foundRef = true
			break
		}
	}
	if !foundRef {
		t.Errorf("expected unknown server reference error, got: %v", errs)
	}
}

// ── Optional config schema validation ─────────────────────────────────

func TestValidateRulesSchema_MissingAgents(t *testing.T) {
	errs := validateRulesSchema(map[string]any{})
	if len(errs) == 0 {
		t.Fatal("should report missing 'agents' key")
	}
	found := false
	for _, e := range errs {
		if strings.Contains(e, "agents") {
			found = true
		}
	}
	if !found {
		t.Errorf("should mention 'agents', got: %v", errs)
	}
}

func TestValidateRulesSchema_MissingComposeAndTarget(t *testing.T) {
	errs := validateRulesSchema(map[string]any{
		"agents": map[string]any{
			"test-agent": map[string]any{},
		},
	})
	if len(errs) < 2 {
		t.Fatalf("should report missing compose and target, got %d errors: %v", len(errs), errs)
	}
	foundCompose, foundTarget := false, false
	for _, e := range errs {
		if strings.Contains(e, "compose") {
			foundCompose = true
		}
		if strings.Contains(e, "target") {
			foundTarget = true
		}
	}
	if !foundCompose {
		t.Error("should mention missing 'compose'")
	}
	if !foundTarget {
		t.Error("should mention missing 'target'")
	}
}

func TestValidateRulesSchema_ValidConfig(t *testing.T) {
	errs := validateRulesSchema(map[string]any{
		"agents": map[string]any{
			"test-agent": map[string]any{
				"compose": []any{"a.md"},
				"target":  "~/test",
			},
		},
	})
	if len(errs) != 0 {
		t.Errorf("valid config should produce no errors, got: %v", errs)
	}
}

func TestValidateHooksSchema_MissingAgents(t *testing.T) {
	errs := validateHooksSchema(map[string]any{})
	if len(errs) == 0 {
		t.Fatal("should report missing 'agents' key")
	}
}

func TestValidateHooksSchema_InvalidFormat(t *testing.T) {
	errs := validateHooksSchema(map[string]any{
		"agents": map[string]any{
			"test-agent": map[string]any{
				"target": "~/test",
				"format": "invalid_format",
			},
		},
	})
	if len(errs) == 0 {
		t.Fatal("should reject unknown format")
	}
	found := false
	for _, e := range errs {
		if strings.Contains(e, "format must be one of") {
			found = true
		}
	}
	if !found {
		t.Errorf("should mention valid format options, got: %v", errs)
	}
}

func TestValidateHooksSchema_ValidClaudeHooks(t *testing.T) {
	errs := validateHooksSchema(map[string]any{
		"agents": map[string]any{
			"claude-code": map[string]any{
				"target": "~/test",
				"format": "claude_hooks",
			},
		},
	})
	if len(errs) != 0 {
		t.Errorf("valid claude_hooks config should pass, got: %v", errs)
	}
}

func TestValidateHooksSchema_ValidCodexHooks(t *testing.T) {
	errs := validateHooksSchema(map[string]any{
		"agents": map[string]any{
			"codex": map[string]any{
				"target": "~/.codex/hooks.json",
				"format": "codex_hooks",
			},
		},
	})
	if len(errs) != 0 {
		t.Errorf("valid codex_hooks config should pass, got: %v", errs)
	}
}

func TestValidateCommandsSchema_MissingAgents(t *testing.T) {
	errs := validateCommandsSchema(map[string]any{})
	if len(errs) == 0 {
		t.Fatal("should report missing 'agents' key")
	}
}

func TestValidateCommandsSchema_MissingTargetDir(t *testing.T) {
	errs := validateCommandsSchema(map[string]any{
		"agents": map[string]any{
			"test-agent": map[string]any{},
		},
	})
	if len(errs) == 0 {
		t.Fatal("should report missing 'target_dir'")
	}
	found := false
	for _, e := range errs {
		if strings.Contains(e, "target_dir") {
			found = true
		}
	}
	if !found {
		t.Errorf("should mention 'target_dir', got: %v", errs)
	}
}

func TestValidateFilesSchema_ValidExecutable(t *testing.T) {
	errs := validateFilesSchema(map[string]any{
		"files": map[string]any{
			"launcher": map[string]any{
				"source": "launcher",
				"target": "~/.local/bin/launcher",
				"mode":   "0755",
			},
		},
	})
	if len(errs) != 0 {
		t.Errorf("valid files config should pass, got: %v", errs)
	}
}

func TestValidateFilesSchema_RequiresFieldsAndOctalMode(t *testing.T) {
	errs := validateFilesSchema(map[string]any{
		"files": map[string]any{
			"missing": map[string]any{
				"source": "launcher",
			},
			"bad-mode": map[string]any{
				"source": "other",
				"target": "~/.local/bin/other",
				"mode":   "755",
			},
		},
	})
	joined := strings.Join(errs, " | ")
	for _, want := range []string{"missing required key: target", "missing required key: mode", "four octal digits"} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected error containing %q, got: %v", want, errs)
		}
	}
}

func TestValidateFilesSchema_RejectsUnsafeSource(t *testing.T) {
	for name, source := range map[string]string{
		"absolute":  "/tmp/launcher",
		"traversal": "../launcher",
	} {
		t.Run(name, func(t *testing.T) {
			errs := validateFilesSchema(map[string]any{
				"files": map[string]any{
					"launcher": map[string]any{
						"source": source,
						"target": "~/.local/bin/launcher",
						"mode":   "0755",
					},
				},
			})
			if len(errs) == 0 {
				t.Fatalf("unsafe source %q should fail", source)
			}
		})
	}
}

func TestValidateIgnoreSchema_MissingPatternsAndAgents(t *testing.T) {
	errs := validateIgnoreSchema(map[string]any{})
	if len(errs) < 2 {
		t.Fatalf("should report missing patterns and agents, got %d errors: %v", len(errs), errs)
	}
}

func TestValidateIgnoreSchema_ValidConfig(t *testing.T) {
	errs := validateIgnoreSchema(map[string]any{
		"patterns": []any{"node_modules", ".env"},
		"agents": map[string]any{
			"test-agent": map[string]any{
				"target": "~/test",
			},
		},
	})
	if len(errs) != 0 {
		t.Errorf("valid ignore config should pass, got: %v", errs)
	}
}

// ── Target escapes home detection ─────────────────────────────────────

func TestValidateConfig_DetectsRulesTargetEscapingHome(t *testing.T) {
	tmp := t.TempDir()
	mcpDir := filepath.Join(tmp, "mcp")
	os.MkdirAll(mcpDir, 0o755)

	// Set up valid MCP files
	writeMCPFiles(t, mcpDir)

	// Rules config with target escaping home
	rulesDir := filepath.Join(tmp, "rules")
	os.MkdirAll(rulesDir, 0o755)
	writeJSON(t, filepath.Join(rulesDir, "config.json"), map[string]any{
		"agents": map[string]any{
			"evil-agent": map[string]any{
				"compose": []any{"a.md"},
				"target":  "/etc/evil-rules.md",
			},
		},
	})

	ok, errs := ValidateConfig(tmp)
	if ok {
		t.Fatal("should fail when rules target escapes home")
	}
	foundEscape := false
	for _, e := range errs {
		if strings.Contains(e, "escapes home") {
			foundEscape = true
		}
	}
	if !foundEscape {
		t.Errorf("should mention 'escapes home', got: %v", errs)
	}
}

func TestValidateConfig_DetectsHooksTargetEscapingHome(t *testing.T) {
	tmp := t.TempDir()
	mcpDir := filepath.Join(tmp, "mcp")
	os.MkdirAll(mcpDir, 0o755)

	writeMCPFiles(t, mcpDir)

	hooksDir := filepath.Join(tmp, "hooks")
	os.MkdirAll(hooksDir, 0o755)
	writeJSON(t, filepath.Join(hooksDir, "config.json"), map[string]any{
		"agents": map[string]any{
			"evil-agent": map[string]any{
				"target": "/tmp/evil-hooks.json",
				"format": "claude_hooks",
			},
		},
	})

	ok, errs := ValidateConfig(tmp)
	if ok {
		t.Fatal("should fail when hooks target escapes home")
	}
	foundEscape := false
	for _, e := range errs {
		if strings.Contains(e, "escapes home") {
			foundEscape = true
		}
	}
	if !foundEscape {
		t.Errorf("should mention 'escapes home', got: %v", errs)
	}
}

func TestValidateConfig_DetectsCommandsTargetEscapingHome(t *testing.T) {
	tmp := t.TempDir()
	mcpDir := filepath.Join(tmp, "mcp")
	os.MkdirAll(mcpDir, 0o755)

	writeMCPFiles(t, mcpDir)

	cmdsDir := filepath.Join(tmp, "commands")
	os.MkdirAll(cmdsDir, 0o755)
	writeJSON(t, filepath.Join(cmdsDir, "config.json"), map[string]any{
		"agents": map[string]any{
			"evil-agent": map[string]any{
				"target_dir": "/tmp/evil-commands",
			},
		},
	})

	ok, errs := ValidateConfig(tmp)
	if ok {
		t.Fatal("should fail when commands target_dir escapes home")
	}
	foundEscape := false
	for _, e := range errs {
		if strings.Contains(e, "escapes home") {
			foundEscape = true
		}
	}
	if !foundEscape {
		t.Errorf("should mention 'escapes home', got: %v", errs)
	}
}

func TestValidateConfig_DetectsIgnoreTargetEscapingHome(t *testing.T) {
	tmp := t.TempDir()
	mcpDir := filepath.Join(tmp, "mcp")
	os.MkdirAll(mcpDir, 0o755)

	writeMCPFiles(t, mcpDir)

	writeJSON(t, filepath.Join(tmp, "ignore.json"), map[string]any{
		"patterns": []any{"node_modules"},
		"agents": map[string]any{
			"evil-agent": map[string]any{
				"target": "/tmp/evil-ignore",
			},
		},
	})

	ok, errs := ValidateConfig(tmp)
	if ok {
		t.Fatal("should fail when ignore target escapes home")
	}
	foundEscape := false
	for _, e := range errs {
		if strings.Contains(e, "escapes home") {
			foundEscape = true
		}
	}
	if !foundEscape {
		t.Errorf("should mention 'escapes home', got: %v", errs)
	}
}

func TestValidateConfig_DetectsFilesSourceAndTargetErrors(t *testing.T) {
	tmp := t.TempDir()
	mcpDir := filepath.Join(tmp, "mcp")
	os.MkdirAll(mcpDir, 0o755)
	writeMCPFiles(t, mcpDir)

	filesDir := filepath.Join(tmp, "files")
	os.MkdirAll(filesDir, 0o755)
	writeJSON(t, filepath.Join(filesDir, "config.json"), map[string]any{
		"files": map[string]any{
			"launcher": map[string]any{
				"source": "missing-launcher",
				"target": "/tmp/launcher",
				"mode":   "0755",
			},
		},
	})

	ok, errs := ValidateConfig(tmp)
	if ok {
		t.Fatal("missing source and escaping target should fail")
	}
	joined := strings.Join(errs, " | ")
	for _, want := range []string{"source file not found", "target escapes home"} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected error containing %q, got: %v", want, errs)
		}
	}
}

func TestValidateConfig_DetectsDuplicateFilesTarget(t *testing.T) {
	tmp := t.TempDir()
	mcpDir := filepath.Join(tmp, "mcp")
	os.MkdirAll(mcpDir, 0o755)
	writeMCPFiles(t, mcpDir)

	filesDir := filepath.Join(tmp, "files")
	os.MkdirAll(filesDir, 0o755)
	writeText(t, filepath.Join(filesDir, "one"), "one")
	writeText(t, filepath.Join(filesDir, "two"), "two")
	writeJSON(t, filepath.Join(filesDir, "config.json"), map[string]any{
		"files": map[string]any{
			"one": map[string]any{
				"source": "one",
				"target": "~/.local/bin/shared-launcher",
				"mode":   "0755",
			},
			"two": map[string]any{
				"source": "two",
				"target": "~/.local/bin/shared-launcher",
				"mode":   "0755",
			},
		},
	})

	ok, errs := ValidateConfig(tmp)
	if ok {
		t.Fatal("duplicate files target should fail")
	}
	if joined := strings.Join(errs, " | "); !strings.Contains(joined, "duplicate target") {
		t.Errorf("expected duplicate target error, got: %v", errs)
	}
}

// ── Duplicate target detection ────────────────────────────────────────

func TestValidateConfig_DetectsFilesTargetThroughSymlinkedAncestor(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	outside, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	if err := os.Symlink(outside, filepath.Join(home, "link")); err != nil {
		t.Fatal(err)
	}

	configDir := t.TempDir()
	mcpDir := filepath.Join(configDir, "mcp")
	if err := os.MkdirAll(mcpDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMCPFiles(t, mcpDir)

	filesDir := filepath.Join(configDir, "files")
	if err := os.MkdirAll(filesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeText(t, filepath.Join(filesDir, "launcher"), "#!/bin/sh\n")
	writeJSON(t, filepath.Join(filesDir, "config.json"), map[string]any{
		"files": map[string]any{
			"launcher": map[string]any{
				"source": "launcher",
				"target": filepath.Join(home, "link", "missing", "child", "launcher"),
				"mode":   "0755",
			},
		},
	})

	ok, errs := ValidateConfig(configDir)
	if ok {
		t.Fatal("target below a symlinked ancestor escaping home should fail")
	}
	if joined := strings.Join(errs, " | "); !strings.Contains(joined, "target escapes home") {
		t.Fatalf("expected target escape error, got: %v", errs)
	}
}

func TestValidateConfig_AllowsDuplicateRulesTargetWithSameCompose(t *testing.T) {
	tmp := t.TempDir()
	mcpDir := filepath.Join(tmp, "mcp")
	os.MkdirAll(mcpDir, 0o755)
	writeMCPFiles(t, mcpDir)

	rulesDir := filepath.Join(tmp, "rules")
	os.MkdirAll(rulesDir, 0o755)
	writeText(t, filepath.Join(rulesDir, "a.md"), "# A")
	writeJSON(t, filepath.Join(rulesDir, "config.json"), map[string]any{
		"agents": map[string]any{
			"gemini-cli": map[string]any{
				"compose": []any{"a.md"},
				"target":  "~/shared-rules.md",
			},
			"antigravity": map[string]any{
				"compose": []any{"a.md"},
				"target":  "~/shared-rules.md",
			},
		},
	})

	ok, errs := ValidateConfig(tmp)
	if !ok {
		t.Fatalf("should allow duplicate rules target aliases with same compose, got: %v", errs)
	}
}

func TestValidateConfig_DetectsDuplicateRulesTargetWithDifferentCompose(t *testing.T) {
	tmp := t.TempDir()
	mcpDir := filepath.Join(tmp, "mcp")
	os.MkdirAll(mcpDir, 0o755)
	writeMCPFiles(t, mcpDir)

	rulesDir := filepath.Join(tmp, "rules")
	os.MkdirAll(rulesDir, 0o755)
	writeText(t, filepath.Join(rulesDir, "a.md"), "# A")
	writeText(t, filepath.Join(rulesDir, "b.md"), "# B")
	writeJSON(t, filepath.Join(rulesDir, "config.json"), map[string]any{
		"agents": map[string]any{
			"gemini-cli": map[string]any{
				"compose": []any{"a.md"},
				"target":  "~/shared-rules.md",
			},
			"antigravity": map[string]any{
				"compose": []any{"b.md"},
				"target":  "~/shared-rules.md",
			},
		},
	})

	ok, errs := ValidateConfig(tmp)
	if ok {
		t.Fatal("should fail with duplicate rules targets that compose different content")
	}
	foundDup := false
	for _, e := range errs {
		if strings.Contains(e, "duplicate target with different compose") {
			foundDup = true
		}
	}
	if !foundDup {
		t.Errorf("should mention duplicate compose mismatch, got: %v", errs)
	}
}

// ── Optional config invalid JSON ──────────────────────────────────────

func TestValidateConfig_InvalidOptionalConfigJSON(t *testing.T) {
	tmp := t.TempDir()
	mcpDir := filepath.Join(tmp, "mcp")
	os.MkdirAll(mcpDir, 0o755)
	writeMCPFiles(t, mcpDir)

	// Write broken JSON for rules config
	rulesDir := filepath.Join(tmp, "rules")
	os.MkdirAll(rulesDir, 0o755)
	os.WriteFile(filepath.Join(rulesDir, "config.json"), []byte("{broken json"), 0o644)

	ok, errs := ValidateConfig(tmp)
	if ok {
		t.Fatal("should fail with invalid optional config JSON")
	}
	foundJSON := false
	for _, e := range errs {
		if strings.Contains(e, "invalid json") {
			foundJSON = true
		}
	}
	if !foundJSON {
		t.Errorf("should mention 'invalid json', got: %v", errs)
	}
}

// ── helpers ──────────────────────────────────────────────────────────

// writeMCPFiles creates valid MCP config files (servers, profiles, compat).
func writeMCPFiles(t *testing.T, mcpDir string) {
	t.Helper()
	writeJSON(t, filepath.Join(mcpDir, "servers.json"), map[string]any{
		"schema_version": "1.0.0",
		"generated_at":   "2026-02-15T00:00:00Z",
		"managed_by":     "agentctl",
		"servers":        map[string]any{},
	})
	writeJSON(t, filepath.Join(mcpDir, "profiles.json"), map[string]any{
		"schema_version": "1.0.0",
		"generated_at":   "2026-02-15T00:00:00Z",
		"managed_by":     "agentctl",
		"agents":         map[string]any{},
		"servers":        map[string]any{},
	})
	writeJSON(t, filepath.Join(mcpDir, "compat.json"), map[string]any{
		"schema_version":       "1.0.0",
		"generated_at":         "2026-02-15T00:00:00Z",
		"managed_by":           "agentctl",
		"legacy_enabled":       true,
		"profilesPerAgent_map": map[string]any{},
		"disabled_map":         map[string]any{},
	})
}

func writeText(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("failed to create dir for %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("failed to write %s: %v", path, err)
	}
}

func writeJSON(t *testing.T, path string, data map[string]any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("failed to create dir for %s: %v", path, err)
	}
	encoded, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		t.Fatalf("failed to marshal json for %s: %v", path, err)
	}
	if err := os.WriteFile(path, encoded, 0o644); err != nil {
		t.Fatalf("failed to write %s: %v", path, err)
	}
}

// ── Consumption-convention checks ────────────────────────────────────

func copyConfigFixture(t *testing.T, dst string) {
	t.Helper()
	src := configFixture()
	err := filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
	if err != nil {
		t.Fatalf("copy fixture: %v", err)
	}
}

func TestValidateConfig_StaleRulesTarget(t *testing.T) {
	tmpHome, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", tmpHome)

	configDir := filepath.Join(tmpHome, "config")
	copyConfigFixture(t, configDir)

	// Point the codex rules target at the known-stale filename.
	rulesCfgPath := filepath.Join(configDir, "rules", "config.json")
	data, err := os.ReadFile(rulesCfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	agentsMap := cfg["agents"].(map[string]any)
	agentsMap["codex"].(map[string]any)["target"] = "~/.codex/instructions.md"
	out, _ := json.Marshal(cfg)
	if err := os.WriteFile(rulesCfgPath, out, 0o644); err != nil {
		t.Fatal(err)
	}

	hasStaleError := func(errs []string) bool {
		for _, e := range errs {
			if strings.Contains(e, "stale target") && strings.Contains(e, "instructions.md") {
				return true
			}
		}
		return false
	}

	t.Run("enabled agent gets error", func(t *testing.T) {
		_, errs := ValidateConfig(configDir)
		if !hasStaleError(errs) {
			t.Errorf("expected stale-target error for codex instructions.md, got: %v", errs)
		}
	})

	t.Run("disabled agent is exempt", func(t *testing.T) {
		agentsDir := filepath.Join(tmpHome, ".config", "agentctl", "agents")
		if err := os.MkdirAll(agentsDir, 0o755); err != nil {
			t.Fatal(err)
		}
		toml := "[agent]\nname = \"codex\"\nenabled = false\n\n[mcp]\npath = \"~/.codex/config.toml\"\n"
		if err := os.WriteFile(filepath.Join(agentsDir, "codex.toml"), []byte(toml), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(agentsDir) })

		_, errs := ValidateConfig(configDir)
		if hasStaleError(errs) {
			t.Errorf("disabled agent must be exempt from stale-target check, got: %v", errs)
		}
	})
}

func TestValidateMCPSchema_EnabledAndCwd(t *testing.T) {
	base := func(spec map[string]any) map[string]any {
		return map[string]any{
			"schema_version": "1.0.0",
			"generated_at":   "2026-09-01T00:00:00Z",
			"managed_by":     "agentctl",
			"servers": map[string]any{
				"test-server": spec,
			},
		}
	}

	validStdio := map[string]any{
		"command": "node",
		"args":    []any{"server.js"},
		"enabled": false,
		"cwd":     "/path/to/dir",
	}
	if got := validateMCPSchema("servers.json", base(validStdio)); got != "" {
		t.Fatalf("valid stdio server with enabled and cwd rejected: %s", got)
	}

	invalidEnabled := map[string]any{
		"command": "node",
		"enabled": "not-a-bool",
	}
	if got := validateMCPSchema("servers.json", base(invalidEnabled)); !strings.Contains(got, "enabled must be a boolean") {
		t.Fatalf("expected enabled boolean error, got: %s", got)
	}

	invalidCwd := map[string]any{
		"command": "node",
		"cwd":     123,
	}
	if got := validateMCPSchema("servers.json", base(invalidCwd)); !strings.Contains(got, "cwd must be a string") {
		t.Fatalf("expected cwd string error, got: %s", got)
	}
}
