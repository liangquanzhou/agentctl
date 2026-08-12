package mcpreg

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentctl/internal/agents"
)

func TestParseHealthcheck(t *testing.T) {
	tests := []struct {
		name         string
		healthcheck  any
		serverFields map[string]any
		present      bool
		wantType     string
		wantTimeout  time.Duration
		wantURL      string
		wantTokenRef string
		wantHeaders  map[string]string
		wantError    bool
	}{
		{name: "absent defaults to skip", wantType: "skip", wantTimeout: defaultMCPHealthTimeout},
		{name: "explicit skip", present: true, healthcheck: map[string]any{"type": "skip"}, wantType: "skip", wantTimeout: defaultMCPHealthTimeout},
		{name: "stdio with timeout", present: true, healthcheck: map[string]any{"type": "mcp_stdio", "timeout_sec": float64(3)}, wantType: "mcp_stdio", wantTimeout: 3 * time.Second},
		{
			name: "http with authentication and headers", present: true,
			healthcheck: map[string]any{"type": "mcp_http", "timeout_sec": float64(4)},
			serverFields: map[string]any{
				"transport":         "streamable_http",
				"url":               "https://mcp.invalid/stream",
				"bearerTokenEnvRef": "DIDI_MCP_TOKEN",
				"headers":           map[string]any{"X-Tenant": "tenant"},
			},
			wantType: "mcp_http", wantTimeout: 4 * time.Second,
			wantURL: "https://mcp.invalid/stream", wantTokenRef: "DIDI_MCP_TOKEN",
			wantHeaders: map[string]string{"X-Tenant": "tenant"},
		},
		{name: "http requires streamable transport", present: true, healthcheck: map[string]any{"type": "mcp_http"}, serverFields: map[string]any{"url": "https://mcp.invalid"}, wantType: "mcp_http", wantTimeout: defaultMCPHealthTimeout, wantError: true},
		{name: "http requires url", present: true, healthcheck: map[string]any{"type": "mcp_http"}, serverFields: map[string]any{"transport": "streamable_http"}, wantType: "mcp_http", wantTimeout: defaultMCPHealthTimeout, wantError: true},
		{name: "http requires absolute http url", present: true, healthcheck: map[string]any{"type": "mcp_http"}, serverFields: map[string]any{"transport": "streamable_http", "url": "relative-secret-url"}, wantType: "mcp_http", wantTimeout: defaultMCPHealthTimeout, wantError: true},
		{name: "http bearer ref must be env key", present: true, healthcheck: map[string]any{"type": "mcp_http"}, serverFields: map[string]any{"transport": "streamable_http", "url": "https://mcp.invalid", "bearerTokenEnvRef": "not an env key"}, wantType: "mcp_http", wantTimeout: defaultMCPHealthTimeout, wantURL: "https://mcp.invalid", wantError: true},
		{name: "http headers must contain strings", present: true, healthcheck: map[string]any{"type": "mcp_http"}, serverFields: map[string]any{"transport": "streamable_http", "url": "https://mcp.invalid", "headers": map[string]any{"X-Secret": 42}}, wantType: "mcp_http", wantTimeout: defaultMCPHealthTimeout, wantURL: "https://mcp.invalid", wantError: true},
		{name: "bearer requires tls off loopback", present: true, healthcheck: map[string]any{"type": "mcp_http"}, serverFields: map[string]any{"transport": "streamable_http", "url": "http://example.invalid/plaintext-secret", "bearerTokenEnvRef": "DIDI_MCP_TOKEN"}, wantType: "mcp_http", wantTimeout: defaultMCPHealthTimeout, wantURL: "http://example.invalid/plaintext-secret", wantTokenRef: "DIDI_MCP_TOKEN", wantError: true},
		{name: "bearer allows localhost fqdn", present: true, healthcheck: map[string]any{"type": "mcp_http"}, serverFields: map[string]any{"transport": "streamable_http", "url": "http://localhost.:28582/mcp", "bearerTokenEnvRef": "DIDI_MCP_TOKEN"}, wantType: "mcp_http", wantTimeout: defaultMCPHealthTimeout, wantURL: "http://localhost.:28582/mcp", wantTokenRef: "DIDI_MCP_TOKEN"},
		{name: "http endpoint is not embedded in healthcheck", present: true, healthcheck: map[string]any{"type": "mcp_http", "url": "https://secret.invalid"}, serverFields: map[string]any{"transport": "streamable_http", "url": "https://mcp.invalid"}, wantType: "skip", wantTimeout: defaultMCPHealthTimeout, wantError: true},
		{name: "unknown type", present: true, healthcheck: map[string]any{"type": "secret-type-value"}, wantType: "skip", wantTimeout: defaultMCPHealthTimeout, wantError: true},
		{name: "non object", present: true, healthcheck: "mcp_stdio", wantType: "skip", wantTimeout: defaultMCPHealthTimeout, wantError: true},
		{name: "missing type", present: true, healthcheck: map[string]any{}, wantType: "skip", wantTimeout: defaultMCPHealthTimeout, wantError: true},
		{name: "zero timeout", present: true, healthcheck: map[string]any{"type": "mcp_stdio", "timeout_sec": float64(0)}, wantType: "mcp_stdio", wantTimeout: defaultMCPHealthTimeout, wantError: true},
		{name: "fractional timeout", present: true, healthcheck: map[string]any{"type": "mcp_stdio", "timeout_sec": 1.5}, wantType: "mcp_stdio", wantTimeout: defaultMCPHealthTimeout, wantError: true},
		{name: "overflowing timeout", present: true, healthcheck: map[string]any{"type": "mcp_stdio", "timeout_sec": float64(10_000_000_000)}, wantType: "mcp_stdio", wantTimeout: defaultMCPHealthTimeout, wantError: true},
		{name: "unknown field", present: true, healthcheck: map[string]any{"type": "mcp_stdio", "command": "secret-command-value"}, wantType: "skip", wantTimeout: defaultMCPHealthTimeout, wantError: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := map[string]any{}
			for key, value := range tt.serverFields {
				server[key] = value
			}
			if tt.present {
				server["healthcheck"] = tt.healthcheck
			}
			got, err := parseHealthcheck(server)
			if (err != nil) != tt.wantError {
				t.Fatalf("parseHealthcheck() error = %v, wantError %v", err, tt.wantError)
			}
			if got.Type != tt.wantType || got.Timeout != tt.wantTimeout || got.URL != tt.wantURL || got.BearerTokenEnvRef != tt.wantTokenRef {
				t.Fatalf("parsed non-secret fields did not match type=%q timeout=%s", tt.wantType, tt.wantTimeout)
			}
			if len(got.Headers) != len(tt.wantHeaders) {
				t.Fatalf("header count = %d, want %d", len(got.Headers), len(tt.wantHeaders))
			}
			for key, value := range tt.wantHeaders {
				if got.Headers[key] != value {
					t.Fatalf("header %q was not parsed", key)
				}
			}
			if err != nil {
				for _, secret := range []string{"secret-type-value", "secret-command-value", "relative-secret-url", "https://secret.invalid", "http://example.invalid/plaintext-secret"} {
					if strings.Contains(err.Error(), secret) {
						t.Fatal("schema error exposed a configured value")
					}
				}
			}
		})
	}
}

func TestRunMCPChecksRunsEnabledHTTPChecksConcurrentlyWithoutExposingSecrets(t *testing.T) {
	const (
		tokenSecret  = "registry-http-token-secret"
		headerSecret = "registry-http-header-secret"
	)
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	go func() {
		<-started
		<-started
		close(release)
	}()

	newServer := func() *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var request map[string]any
			if json.NewDecoder(r.Body).Decode(&request) != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if r.Header.Get("Authorization") != "Bearer "+tokenSecret || r.Header.Get("X-Tenant") != headerSecret {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			switch fmt.Sprint(request["method"]) {
			case "initialize":
				started <- struct{}{}
				<-release
				w.Header().Set("Mcp-Session-Id", "registry-session")
				writeRegistryHTTPJSON(w, map[string]any{
					"jsonrpc": "2.0", "id": 1,
					"result": map[string]any{"protocolVersion": "2025-06-18"},
				})
			case "notifications/initialized":
				if r.Header.Get("Mcp-Session-Id") != "registry-session" {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.WriteHeader(http.StatusAccepted)
			case "tools/list":
				writeRegistryHTTPJSON(w, map[string]any{
					"jsonrpc": "2.0", "id": 2,
					"result": map[string]any{"tools": []any{map[string]any{"name": "one"}}},
				})
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		}))
	}
	serverA := newServer()
	defer serverA.Close()
	serverB := newServer()
	defer serverB.Close()

	httpSpec := func(endpoint string) map[string]any {
		return map[string]any{
			"transport":         "streamable_http",
			"url":               endpoint,
			"bearerTokenEnvRef": "DIDI_HTTP_TOKEN",
			"headers":           map[string]any{"X-Tenant": headerSecret},
			"healthcheck": map[string]any{
				"type": "mcp_http", "timeout_sec": float64(2),
			},
		}
	}
	servers := map[string]any{"servers": map[string]any{
		"http-a": httpSpec(serverA.URL),
		"http-b": httpSpec(serverB.URL),
	}}
	profiles := map[string]any{
		"agents":  map[string]any{"codex": map[string]any{"servers": []any{"http-a", "http-b"}}},
		"servers": map[string]any{},
	}
	registry := map[string]agents.AgentDefinition{"codex": {Name: "codex"}}

	result := runMCPChecks(servers, profiles, map[string]any{"legacy_enabled": false}, map[string]string{
		"DIDI_HTTP_TOKEN": tokenSecret,
	}, registry)
	if result["all_ok"] != true {
		t.Fatalf("all_ok = %#v, want true", result["all_ok"])
	}
	for _, name := range []string{"http-a", "http-b"} {
		row := checkRowByName(t, result, name)
		if row["healthcheck_status"] != "passed" || row["healthcheck_tool_count"] != 1 || row["ok"] != true {
			t.Fatalf("%s did not pass HTTP runtime health: %#v", name, row)
		}
		if row["command_ok"] != false {
			t.Fatalf("%s unexpectedly required a local command", name)
		}
	}
	serialized := fmt.Sprint(result)
	for _, secret := range []string{serverA.URL, serverB.URL, tokenSecret, headerSecret} {
		if strings.Contains(serialized, secret) {
			t.Fatal("MCP check result exposed an HTTP URL, header, or token")
		}
	}
}

func TestRunMCPChecksHTTPBearerSecretIsResolvedOnlyForEnabledChecks(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	servers := map[string]any{"servers": map[string]any{
		"enabled": map[string]any{
			"transport": "streamable_http", "url": server.URL + "/enabled-secret-path", "bearerTokenEnvRef": "MISSING_HTTP_TOKEN",
			"healthcheck": map[string]any{"type": "mcp_http"},
		},
		"disabled": map[string]any{
			"transport": "streamable_http", "url": server.URL + "/disabled-secret-path", "bearerTokenEnvRef": "MISSING_HTTP_TOKEN",
			"healthcheck": map[string]any{"type": "mcp_http"},
		},
	}}
	profiles := map[string]any{
		"agents": map[string]any{
			"codex": map[string]any{"servers": []any{"enabled"}},
			"off":   map[string]any{"servers": []any{"disabled"}},
		},
		"servers": map[string]any{},
	}
	registry := map[string]agents.AgentDefinition{
		"codex": {Name: "codex"},
		"off":   {Name: "off", Disabled: true},
	}

	result := runMCPChecks(servers, profiles, map[string]any{"legacy_enabled": false}, nil, registry)
	if calls.Load() != 0 {
		t.Fatal("HTTP server was called without its bearer secret")
	}
	enabled := checkRowByName(t, result, "enabled")
	if enabled["healthcheck_status"] != "failed" || enabled["healthcheck_error"] != errHealthcheckPreflight.Error() {
		t.Fatalf("enabled missing-secret row = %#v", enabled)
	}
	missing, _ := enabled["envRef_missing"].([]any)
	if len(missing) != 1 || missing[0] != "MISSING_HTTP_TOKEN" {
		t.Fatalf("enabled missing env refs = %#v", missing)
	}
	disabled := checkRowByName(t, result, "disabled")
	if disabled["healthcheck_status"] != "not_enabled" || disabled["ok"] != true {
		t.Fatalf("disabled HTTP row = %#v", disabled)
	}
	if strings.Contains(fmt.Sprint(result), "secret-path") || strings.Contains(fmt.Sprint(result), server.URL) {
		t.Fatal("MCP check result exposed an HTTP URL")
	}
}

func writeRegistryHTTPJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

func TestRunMCPChecksRunsOnlyExplicitEnabledHealthchecksConcurrently(t *testing.T) {
	workDir := t.TempDir()
	barrierDir := filepath.Join(workDir, "barrier")
	if err := os.Mkdir(barrierDir, 0o700); err != nil {
		t.Fatal(err)
	}
	skipMarker := filepath.Join(workDir, "skip-started")
	disabledMarker := filepath.Join(workDir, "disabled-started")
	secret := "registry-secret-value"

	checkedServer := func(marker string) map[string]any {
		return map[string]any{
			"command": os.Args[0],
			"args": []any{
				"-test.run=^TestMCPRegHelperProcess$",
				"--",
				"${TEST_SECRET}",
			},
			"env": map[string]any{
				"GO_WANT_MCPREG_HELPER":   "1",
				"MCPREG_BARRIER_DIR":      barrierDir,
				"MCPREG_BARRIER_EXPECTED": "2",
				"MCPREG_LAUNCH_MARKER":    marker,
			},
			"envRef": []any{"TEST_SECRET"},
			"healthcheck": map[string]any{
				"type":        "mcp_stdio",
				"timeout_sec": float64(3),
			},
		}
	}

	servers := map[string]any{
		"servers": map[string]any{
			"checked-a": checkedServer(filepath.Join(workDir, "checked-a-started")),
			"checked-b": checkedServer(filepath.Join(workDir, "checked-b-started")),
			"disabled": map[string]any{
				"command": os.Args[0],
				"args":    []any{"-test.run=^TestMCPRegHelperProcess$"},
				"env": map[string]any{
					"GO_WANT_MCPREG_HELPER": "1",
					"MCPREG_LAUNCH_MARKER":  disabledMarker,
				},
				"healthcheck": map[string]any{"type": "mcp_stdio"},
			},
			"implicit-skip": map[string]any{
				"command": os.Args[0],
				"args":    []any{"-test.run=^TestMCPRegHelperProcess$"},
				"env": map[string]any{
					"GO_WANT_MCPREG_HELPER": "1",
					"MCPREG_LAUNCH_MARKER":  skipMarker,
				},
			},
		},
	}
	profiles := map[string]any{
		"agents": map[string]any{
			"codex": map[string]any{
				"servers": []any{"checked-a", "checked-b", "implicit-skip"},
			},
			"disabled-agent": map[string]any{
				"servers": []any{"disabled"},
			},
		},
		"servers": map[string]any{},
	}
	compat := map[string]any{"legacy_enabled": false}
	registry := map[string]agents.AgentDefinition{
		"codex":          {Name: "codex"},
		"disabled-agent": {Name: "disabled-agent", Disabled: true},
	}

	result := runMCPChecks(servers, profiles, compat, map[string]string{"TEST_SECRET": secret}, registry)
	if result["all_ok"] != true {
		t.Fatalf("all_ok = %#v, want true; rows=%#v", result["all_ok"], result["servers"])
	}

	for _, name := range []string{"checked-a", "checked-b"} {
		row := checkRowByName(t, result, name)
		if row["healthcheck_status"] != "passed" {
			t.Fatalf("%s status = %#v, error = %#v", name, row["healthcheck_status"], row["healthcheck_error"])
		}
		if row["healthcheck_tool_count"] != 1 {
			t.Fatalf("%s tool count = %#v, want 1", name, row["healthcheck_tool_count"])
		}
	}

	implicitSkip := checkRowByName(t, result, "implicit-skip")
	if implicitSkip["healthcheck_type"] != "skip" || implicitSkip["healthcheck_status"] != "skipped" {
		t.Fatalf("implicit skip row = %#v", implicitSkip)
	}
	disabled := checkRowByName(t, result, "disabled")
	if disabled["enabled"] != false || disabled["healthcheck_status"] != "not_enabled" {
		t.Fatalf("disabled row = %#v", disabled)
	}

	for _, marker := range []string{skipMarker, disabledMarker} {
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatalf("server that should not run created marker %s", filepath.Base(marker))
		}
	}
}

func TestRunMCPChecksReportsSchemaErrorWithoutLaunching(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "started")
	servers := map[string]any{
		"servers": map[string]any{
			"invalid": map[string]any{
				"command": os.Args[0],
				"args":    []any{"-test.run=^TestMCPRegHelperProcess$"},
				"env": map[string]any{
					"GO_WANT_MCPREG_HELPER": "1",
					"MCPREG_LAUNCH_MARKER":  marker,
				},
				"healthcheck": map[string]any{"type": "do-not-expose-this-value"},
			},
		},
	}
	profiles := map[string]any{
		"agents":  map[string]any{"codex": map[string]any{"servers": []any{"invalid"}}},
		"servers": map[string]any{},
	}
	registry := map[string]agents.AgentDefinition{"codex": {Name: "codex"}}

	result := runMCPChecks(servers, profiles, map[string]any{"legacy_enabled": false}, nil, registry)
	row := checkRowByName(t, result, "invalid")
	if result["all_ok"] != false || row["healthcheck_status"] != "failed" {
		t.Fatalf("unexpected result: %#v", result)
	}
	errorText := fmt.Sprint(row["healthcheck_error"])
	if strings.Contains(errorText, "do-not-expose-this-value") {
		t.Fatalf("healthcheck error exposed config value")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("invalid healthcheck was launched")
	}
}

func TestEnabledServerNamesHonorsAliasesAndDisabledFor(t *testing.T) {
	profiles := map[string]any{
		"agents": map[string]any{
			"claude": map[string]any{"servers": []any{"active", "disabled-for-agent"}},
			"off":    map[string]any{"servers": []any{"disabled-agent-only"}},
		},
		"servers": map[string]any{
			"disabled-for-agent": map[string]any{"disabled_for": []any{"claude-code"}},
		},
	}
	registry := map[string]agents.AgentDefinition{
		"claude-code": {Name: "claude-code", Aliases: []string{"claude"}},
		"off":         {Name: "off", Disabled: true},
	}

	got := enabledServerNames(profiles, map[string]any{"legacy_enabled": false}, registry)
	if !got["active"] {
		t.Fatalf("alias-assigned server was not enabled: %#v", got)
	}
	for _, name := range []string{"disabled-for-agent", "disabled-agent-only"} {
		if got[name] {
			t.Fatalf("%s unexpectedly enabled: %#v", name, got)
		}
	}
}

func checkRowByName(t *testing.T, result map[string]any, name string) map[string]any {
	t.Helper()
	rows, ok := result["servers"].([]any)
	if !ok {
		t.Fatalf("servers has type %T", result["servers"])
	}
	for _, raw := range rows {
		row, _ := raw.(map[string]any)
		if row["name"] == name {
			return row
		}
	}
	t.Fatalf("row %q not found", name)
	return nil
}

func TestMCPRegHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_MCPREG_HELPER") != "1" {
		return
	}
	if marker := os.Getenv("MCPREG_LAUNCH_MARKER"); marker != "" {
		if err := os.WriteFile(marker, []byte("started"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if expected := os.Getenv("TEST_SECRET"); expected != "" {
		separator := -1
		for i, arg := range os.Args {
			if arg == "--" {
				separator = i
				break
			}
		}
		if separator < 0 || separator+1 >= len(os.Args) || os.Args[separator+1] != expected {
			t.Fatalf("secret argument was not expanded")
		}
	}

	scanner := bufio.NewScanner(os.Stdin)
	encoder := json.NewEncoder(os.Stdout)
	initialize := mcpregHelperRead(t, scanner)
	if initialize["method"] != "initialize" {
		t.Fatalf("first message was not initialize")
	}

	if barrierDir := os.Getenv("MCPREG_BARRIER_DIR"); barrierDir != "" {
		marker := filepath.Join(barrierDir, strconv.Itoa(os.Getpid()))
		if err := os.WriteFile(marker, []byte("ready"), 0o600); err != nil {
			t.Fatal(err)
		}
		expected, err := strconv.Atoi(os.Getenv("MCPREG_BARRIER_EXPECTED"))
		if err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(2 * time.Second)
		for {
			entries, readErr := os.ReadDir(barrierDir)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if len(entries) >= expected {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("healthchecks did not start concurrently")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	mcpregHelperWrite(t, encoder, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"result": map[string]any{
			"protocolVersion": "2025-06-18",
			"capabilities":    map[string]any{},
			"serverInfo":      map[string]any{"name": "registry-helper", "version": "1"},
		},
	})
	initialized := mcpregHelperRead(t, scanner)
	if initialized["method"] != "notifications/initialized" {
		t.Fatalf("second message was not notifications/initialized")
	}
	toolsList := mcpregHelperRead(t, scanner)
	if toolsList["method"] != "tools/list" {
		t.Fatalf("third message was not tools/list")
	}
	mcpregHelperWrite(t, encoder, map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"result":  map[string]any{"tools": []any{map[string]any{"name": "one"}}},
	})
}

func mcpregHelperRead(t *testing.T, scanner *bufio.Scanner) map[string]any {
	t.Helper()
	if !scanner.Scan() {
		t.Fatalf("stdin closed before expected message")
	}
	var message map[string]any
	if err := json.Unmarshal(scanner.Bytes(), &message); err != nil {
		t.Fatalf("invalid request JSON")
	}
	return message
}

func mcpregHelperWrite(t *testing.T, encoder *json.Encoder, message map[string]any) {
	t.Helper()
	if err := encoder.Encode(message); err != nil {
		t.Fatalf("write response failed")
	}
}
