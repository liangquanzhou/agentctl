package cli

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"

	"agentctl/internal/mcpreg"
)

type mcpRuntimeHealthSummary struct {
	Checked int
	Failed  int
	Servers []map[string]any
	Error   string
}

type mcpPreflightRow struct {
	Name              string
	OK                bool
	HealthcheckStatus string
	FailureDetail     string
}

func runMCPCheck(configDir, secretsDir string) (map[string]any, error) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return mcpreg.MCPCheckContext(ctx, configDir, secretsDir)
}

func summarizeMCPRuntimeHealth(checkResult map[string]any, checkErr error) mcpRuntimeHealthSummary {
	summary := mcpRuntimeHealthSummary{Error: errStr(checkErr)}
	if checkErr != nil {
		return summary
	}

	for _, row := range mcpCheckRows(checkResult) {
		if row["enabled"] != true {
			continue
		}
		typeName := fmt.Sprint(row["healthcheck_type"])
		status := fmt.Sprint(row["healthcheck_status"])
		isRuntimeCheck := typeName == "mcp_stdio" || typeName == "mcp_http"
		if !isRuntimeCheck && !(typeName != "skip" && status == "failed") {
			continue
		}
		server := map[string]any{
			"name":        fmt.Sprint(row["name"]),
			"status":      status,
			"duration_ms": row["healthcheck_duration_ms"],
			"tool_count":  row["healthcheck_tool_count"],
			"error":       "",
		}
		if status == "failed" {
			summary.Failed++
			server["error"] = fmt.Sprint(row["healthcheck_error"])
		}
		summary.Checked++
		summary.Servers = append(summary.Servers, server)
	}
	return summary
}

func (summary mcpRuntimeHealthSummary) toMap() map[string]any {
	servers := summary.Servers
	if servers == nil {
		servers = []map[string]any{}
	}
	return map[string]any{
		"checked": summary.Checked,
		"failed":  summary.Failed,
		"servers": servers,
		"error":   summary.Error,
	}
}

func mcpRuntimeUnhealthy(summary mcpRuntimeHealthSummary) bool {
	return summary.Error != "" || summary.Failed > 0
}

func mcpRuntimeFailureMessages(summary mcpRuntimeHealthSummary) []string {
	var messages []string
	if summary.Error != "" {
		messages = append(messages, "mcp runtime: "+summary.Error)
	}
	for _, server := range summary.Servers {
		if fmt.Sprint(server["status"]) != "failed" {
			continue
		}
		detail := fmt.Sprint(server["error"])
		if detail == "" {
			detail = "healthcheck failed"
		}
		messages = append(messages,
			"mcp runtime "+fmt.Sprint(server["name"])+": "+detail)
	}
	return messages
}

func mcpCheckRows(checkResult map[string]any) []map[string]any {
	if checkResult == nil {
		return nil
	}
	switch rawRows := checkResult["servers"].(type) {
	case []any:
		rows := make([]map[string]any, 0, len(rawRows))
		for _, raw := range rawRows {
			if row, ok := raw.(map[string]any); ok {
				rows = append(rows, row)
			}
		}
		return rows
	case []map[string]any:
		return rawRows
	default:
		return nil
	}
}

func summarizeMCPPreflight(checkResult map[string]any) (rows []mcpPreflightRow, passed, failed int) {
	for _, raw := range mcpCheckRows(checkResult) {
		row := mcpPreflightRow{
			Name:              fmt.Sprint(raw["name"]),
			OK:                raw["ok"] == true,
			HealthcheckStatus: fmt.Sprint(raw["healthcheck_status"]),
		}
		if row.OK {
			passed++
		} else {
			failed++
			row.FailureDetail = mcpPreflightFailureDetail(raw)
		}
		rows = append(rows, row)
	}
	return rows, passed, failed
}

func mcpPreflightFailureDetail(row map[string]any) string {
	missing := missingEnvKeys(row)
	if len(missing) > 0 {
		return "missing env: " + strings.Join(missing, ",")
	}
	if fmt.Sprint(row["healthcheck_status"]) == "failed" {
		if detail := fmt.Sprint(row["healthcheck_error"]); detail != "" {
			return detail
		}
		return "healthcheck failed"
	}
	if row["command_ok"] != true {
		return "command unavailable"
	}
	return "preflight failed"
}

func missingEnvKeys(row map[string]any) []string {
	var keys []string
	switch values := row["envRef_missing"].(type) {
	case []any:
		for _, value := range values {
			if key, ok := value.(string); ok {
				keys = append(keys, key)
			}
		}
	case []string:
		keys = append(keys, values...)
	}
	sort.Strings(keys)
	return keys
}

func printMCPRuntimeHealth(summary mcpRuntimeHealthSummary) {
	fmt.Println(bold("\n── MCP runtime health ──"))
	if summary.Error != "" {
		fmt.Println(red("FAIL") + " runtime health unavailable: " + summary.Error)
		return
	}
	if summary.Checked == 0 {
		fmt.Println("  -- no enabled MCP runtime checks")
		return
	}
	for _, server := range summary.Servers {
		name := fmt.Sprint(server["name"])
		status := fmt.Sprint(server["status"])
		if status == "failed" {
			fmt.Printf("  %s %-24s %s\n", red("FAIL"), name, fmt.Sprint(server["error"]))
			continue
		}
		fmt.Printf("  %s %-24s tools=%v duration_ms=%v\n",
			green("OK"), name, server["tool_count"], server["duration_ms"])
	}
	if summary.Failed == 0 {
		fmt.Printf(green("OK")+" all %d runtime checks passed\n", summary.Checked)
	} else {
		fmt.Printf(red("FAIL")+" %d passed, %d failed\n", summary.Checked-summary.Failed, summary.Failed)
	}
}
