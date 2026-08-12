package cli

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestSummarizeMCPRuntimeHealthFiltersStaticAndDisabledFailures(t *testing.T) {
	data := map[string]any{
		"servers": []any{
			map[string]any{
				"name": "healthy", "enabled": true,
				"healthcheck_type": "mcp_stdio", "healthcheck_status": "passed",
				"healthcheck_duration_ms": int64(12), "healthcheck_tool_count": 3,
			},
			map[string]any{
				"name": "broken", "enabled": true,
				"healthcheck_type": "mcp_stdio", "healthcheck_status": "failed",
				"healthcheck_duration_ms": int64(20),
				"healthcheck_error":       "mcp health check timed out",
			},
			map[string]any{
				"name": "node_repl", "enabled": true, "command_ok": false,
				"healthcheck_type": "skip", "healthcheck_status": "skipped",
			},
			map[string]any{
				"name": "disabled", "enabled": false,
				"healthcheck_type": "mcp_stdio", "healthcheck_status": "failed",
				"healthcheck_error": "mcp health check timed out",
			},
		},
	}

	summary := summarizeMCPRuntimeHealth(data, nil)
	if summary.Checked != 2 || summary.Failed != 1 {
		t.Fatalf("summary = %+v, want checked=2 failed=1", summary)
	}
	if !mcpRuntimeUnhealthy(summary) {
		t.Fatal("failed enabled mcp_stdio check must be unhealthy")
	}
	if got := []string{
		strings.TrimSpace(summary.Servers[0]["name"].(string)),
		strings.TrimSpace(summary.Servers[1]["name"].(string)),
	}; !reflect.DeepEqual(got, []string{"healthy", "broken"}) {
		t.Fatalf("runtime servers = %v", got)
	}
	messages := mcpRuntimeFailureMessages(summary)
	if !reflect.DeepEqual(messages, []string{
		"mcp runtime broken: mcp health check timed out",
	}) {
		t.Fatalf("failure messages = %v", messages)
	}
}

func TestSummarizeMCPRuntimeHealthTreatsCheckErrorAsUnhealthy(t *testing.T) {
	summary := summarizeMCPRuntimeHealth(nil, errors.New("registry invalid"))
	if !mcpRuntimeUnhealthy(summary) {
		t.Fatal("MCPCheck error must be unhealthy")
	}
	if got := mcpRuntimeFailureMessages(summary); !reflect.DeepEqual(got, []string{
		"mcp runtime: registry invalid",
	}) {
		t.Fatalf("failure messages = %v", got)
	}
	healthMap := summary.toMap()
	if servers, ok := healthMap["servers"].([]map[string]any); !ok || len(servers) != 0 {
		t.Fatalf("empty servers = %#v, want non-nil empty slice", healthMap["servers"])
	}
}

func TestSummarizeMCPRuntimeHealthIncludesHTTPChecks(t *testing.T) {
	data := map[string]any{
		"servers": []any{
			map[string]any{
				"name": "remote", "enabled": true,
				"healthcheck_type": "mcp_http", "healthcheck_status": "passed",
				"healthcheck_duration_ms": int64(8), "healthcheck_tool_count": 7,
			},
			map[string]any{
				"name": "disabled-remote", "enabled": false,
				"healthcheck_type": "mcp_http", "healthcheck_status": "failed",
				"healthcheck_error": "mcp health check timed out",
			},
		},
	}

	summary := summarizeMCPRuntimeHealth(data, nil)
	if summary.Checked != 1 || summary.Failed != 0 || len(summary.Servers) != 1 {
		t.Fatalf("summary = %+v, want one healthy HTTP check", summary)
	}
	if summary.Servers[0]["name"] != "remote" || summary.Servers[0]["tool_count"] != 7 {
		t.Fatalf("HTTP summary server = %#v", summary.Servers[0])
	}
}

func TestSummarizeMCPRuntimeHealthDoesNotIgnoreInvalidEnabledHealthcheck(t *testing.T) {
	data := map[string]any{
		"servers": []any{
			map[string]any{
				"name": "invalid", "enabled": true,
				"healthcheck_type": "invalid", "healthcheck_status": "failed",
				"healthcheck_error": "invalid healthcheck configuration",
			},
			map[string]any{
				"name": "disabled-invalid", "enabled": false,
				"healthcheck_type": "invalid", "healthcheck_status": "failed",
				"healthcheck_error": "invalid healthcheck configuration",
			},
		},
	}

	summary := summarizeMCPRuntimeHealth(data, nil)
	if summary.Checked != 1 || summary.Failed != 1 || !mcpRuntimeUnhealthy(summary) {
		t.Fatalf("summary = %+v, want one unhealthy enabled schema failure", summary)
	}
	if got := mcpRuntimeFailureMessages(summary); !reflect.DeepEqual(got, []string{
		"mcp runtime invalid: invalid healthcheck configuration",
	}) {
		t.Fatalf("failure messages = %v", got)
	}
}

func TestSummarizeMCPPreflightReadsSliceWithoutSensitiveFields(t *testing.T) {
	const secret = "must-not-appear"
	data := map[string]any{
		"servers": []any{
			map[string]any{
				"name": "ok", "ok": true, "command_ok": true,
				"healthcheck_status": "passed",
			},
			map[string]any{
				"name": "missing", "ok": false, "command_ok": true,
				"healthcheck_status": "skipped",
				"envRef_missing":     []any{"Z_KEY", "A_KEY"},
				"args":               []any{secret}, "env": map[string]any{"TOKEN": secret},
			},
			map[string]any{
				"name": "runtime", "ok": false, "command_ok": true,
				"healthcheck_status": "failed",
				"healthcheck_error":  "mcp health check tools/list failed",
				"args":               []any{secret}, "env": map[string]any{"TOKEN": secret},
			},
			map[string]any{
				"name": "command", "ok": false, "command_ok": false,
				"healthcheck_status": "skipped",
			},
		},
	}

	rows, passed, failed := summarizeMCPPreflight(data)
	if passed != 1 || failed != 3 || len(rows) != 4 {
		t.Fatalf("passed=%d failed=%d rows=%d", passed, failed, len(rows))
	}
	wantDetails := []string{"", "missing env: A_KEY,Z_KEY", "mcp health check tools/list failed", "command unavailable"}
	for i, want := range wantDetails {
		if rows[i].FailureDetail != want {
			t.Errorf("row %d detail = %q, want %q", i, rows[i].FailureDetail, want)
		}
		if strings.Contains(rows[i].FailureDetail, secret) {
			t.Fatalf("row %d exposed secret", i)
		}
	}
}

func TestMCPCheckTableRowsShowRuntimeWithoutArgsOrEnv(t *testing.T) {
	const secret = "must-not-appear"
	data := map[string]any{
		"servers": []any{
			map[string]any{
				"name": "healthy", "command": "/safe/server", "command_ok": true,
				"enabled": true, "healthcheck_status": "passed",
				"healthcheck_duration_ms": int64(9), "healthcheck_tool_count": 4,
				"args": []any{secret}, "env": map[string]any{"TOKEN": secret},
			},
			map[string]any{
				"name": "broken", "command": "/safe/server", "command_ok": true,
				"enabled": true, "healthcheck_status": "failed",
				"healthcheck_duration_ms": int64(15),
				"healthcheck_error":       "mcp health check initialize failed",
				"args":                    []any{secret}, "env": map[string]any{"TOKEN": secret},
			},
			map[string]any{
				"name": "remote", "command": "", "command_ok": false,
				"healthcheck_type": "mcp_http",
				"enabled":          true, "healthcheck_status": "passed",
				"healthcheck_duration_ms": int64(5), "healthcheck_tool_count": 2,
			},
		},
	}

	rows := mcpCheckTableRows(data)
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3", len(rows))
	}
	if got, want := rows[0][4:], []string{"yes", "passed", "4", "9ms", ""}; !reflect.DeepEqual(got, want) {
		t.Fatalf("healthy runtime columns = %v, want %v", got, want)
	}
	if got, want := rows[1][4:], []string{"yes", "failed", "-", "15ms", "mcp health check initialize failed"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("failed runtime columns = %v, want %v", got, want)
	}
	if rows[2][2] != "-" {
		t.Fatalf("HTTP command status = %q, want not-applicable marker", rows[2][2])
	}
	for _, row := range rows {
		if strings.Contains(strings.Join(row, " "), secret) {
			t.Fatal("MCP check table exposed args/env secret")
		}
	}
}

func TestMCPCheckCommandDescriptionMentionsRuntime(t *testing.T) {
	cmd := newMCPCheckCmd()
	if !strings.Contains(strings.ToLower(cmd.Short), "runtime") {
		t.Fatalf("mcp check short description = %q", cmd.Short)
	}
}
