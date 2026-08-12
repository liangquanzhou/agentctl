package mcpreg

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"agentctl/internal/agents"
	"agentctl/internal/mcphealth"
	"agentctl/internal/tx"
)

const defaultMCPHealthTimeout = 10 * time.Second

var (
	envPlaceholderPattern   = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)
	envKeyPattern           = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	headerNamePattern       = regexp.MustCompile("^[!#$%&'*+\\-.^_`|~0-9A-Za-z]+$")
	errHealthcheckShape     = errors.New("invalid healthcheck configuration")
	errHealthcheckType      = errors.New("invalid healthcheck configuration: unsupported type")
	errHealthcheckTimeout   = errors.New("invalid healthcheck configuration: timeout_sec must be a positive integer")
	errHealthcheckField     = errors.New("invalid healthcheck configuration: unsupported field")
	errHealthcheckHTTPURL   = errors.New("invalid healthcheck configuration: mcp_http requires an absolute HTTP URL")
	errHealthcheckTransport = errors.New("invalid healthcheck configuration: mcp_http requires streamable_http transport")
	errHealthcheckTokenRef  = errors.New("invalid healthcheck configuration: bearerTokenEnvRef must be an environment key")
	errHealthcheckBearerTLS = errors.New("invalid healthcheck configuration: bearer authentication requires HTTPS or loopback HTTP")
	errHealthcheckHeaders   = errors.New("invalid healthcheck configuration: headers must contain valid string entries")
	errHealthcheckArgs      = errors.New("healthcheck arguments are invalid")
	errHealthcheckPreflight = errors.New("healthcheck prerequisites failed")
)

type healthcheckSpec struct {
	Type              string
	Timeout           time.Duration
	URL               string
	BearerTokenEnvRef string
	Headers           map[string]string
}

type runtimeCheckJob struct {
	index       int
	typeName    string
	stdioConfig mcphealth.Config
	httpConfig  mcphealth.HTTPConfig
}

type runtimeCheckResult struct {
	index  int
	result mcphealth.Result
	err    error
}

func runMCPChecks(
	serversFile, profiles, compat map[string]any,
	envValues map[string]string,
	agentRegistry map[string]agents.AgentDefinition,
) map[string]any {
	return runMCPChecksContext(context.Background(), serversFile, profiles, compat, envValues, agentRegistry)
}

func runMCPChecksContext(
	ctx context.Context,
	serversFile, profiles, compat map[string]any,
	envValues map[string]string,
	agentRegistry map[string]agents.AgentDefinition,
) map[string]any {
	serverSpecs := getMapOrEmpty(serversFile, "servers")
	names := sortedKeys(serverSpecs)
	enabledServers := enabledServerNames(profiles, compat, agentRegistry)

	rows := make([]any, 0, len(names))
	jobs := make([]runtimeCheckJob, 0)

	for _, name := range names {
		spec, _ := serverSpecs[name].(map[string]any)
		if spec == nil {
			spec = make(map[string]any)
		}

		command := tx.GetString(spec, "command", "")
		commandOK := commandIsExecutable(command)
		missingStrings := missingEnvironment(spec, envValues)
		missing := make([]any, len(missingStrings))
		for i, key := range missingStrings {
			missing[i] = key
		}

		enabled := enabledServers[name]
		parsed, schemaErr := parseHealthcheck(spec)
		row := map[string]any{
			"name":                    name,
			"command":                 command,
			"command_ok":              commandOK,
			"envRef_missing":          missing,
			"enabled":                 enabled,
			"healthcheck_type":        parsed.Type,
			"healthcheck_status":      "skipped",
			"healthcheck_duration_ms": int64(0),
			"healthcheck_tool_count":  0,
			"healthcheck_error":       "",
			"ok":                      false,
		}
		rows = append(rows, row)

		if schemaErr != nil {
			row["healthcheck_type"] = "invalid"
			row["healthcheck_status"] = "failed"
			row["healthcheck_error"] = schemaErr.Error()
			continue
		}
		if parsed.Type == "skip" {
			continue
		}
		if !enabled {
			row["healthcheck_status"] = "not_enabled"
			continue
		}

		switch parsed.Type {
		case "mcp_stdio":
			if !commandOK || len(missingStrings) > 0 {
				row["healthcheck_status"] = "failed"
				row["healthcheck_error"] = errHealthcheckPreflight.Error()
				continue
			}
			environment := resolvedServerEnvironment(spec, envValues)
			args, argsOK := resolvedServerArgs(spec, environment)
			if !argsOK {
				row["healthcheck_status"] = "failed"
				row["healthcheck_error"] = errHealthcheckArgs.Error()
				continue
			}
			row["healthcheck_status"] = "pending"
			jobs = append(jobs, runtimeCheckJob{
				index:    len(rows) - 1,
				typeName: parsed.Type,
				stdioConfig: mcphealth.Config{
					Command: command,
					Args:    args,
					Env:     environment,
					Timeout: parsed.Timeout,
				},
			})
		case "mcp_http":
			bearerToken := ""
			if parsed.BearerTokenEnvRef != "" {
				var tokenOK bool
				bearerToken, tokenOK = envValues[parsed.BearerTokenEnvRef]
				if !tokenOK {
					missingStrings = append(missingStrings, parsed.BearerTokenEnvRef)
					row["envRef_missing"] = stringsToAny(missingStrings)
					row["healthcheck_status"] = "failed"
					row["healthcheck_error"] = errHealthcheckPreflight.Error()
					continue
				}
			}
			row["healthcheck_status"] = "pending"
			jobs = append(jobs, runtimeCheckJob{
				index:    len(rows) - 1,
				typeName: parsed.Type,
				httpConfig: mcphealth.HTTPConfig{
					URL:         parsed.URL,
					Headers:     parsed.Headers,
					BearerToken: bearerToken,
					Timeout:     parsed.Timeout,
				},
			})
		}
	}

	results := make(chan runtimeCheckResult, len(jobs))
	for _, job := range jobs {
		job := job
		go func() {
			var (
				result mcphealth.Result
				err    error
			)
			switch job.typeName {
			case "mcp_http":
				result, err = mcphealth.CheckHTTP(ctx, job.httpConfig)
			default:
				result, err = mcphealth.Check(ctx, job.stdioConfig)
			}
			results <- runtimeCheckResult{index: job.index, result: result, err: err}
		}()
	}
	for range jobs {
		checked := <-results
		row := rows[checked.index].(map[string]any)
		row["healthcheck_duration_ms"] = checked.result.Duration.Milliseconds()
		if checked.err != nil {
			row["healthcheck_status"] = "failed"
			row["healthcheck_error"] = checked.err.Error()
			continue
		}
		row["healthcheck_status"] = "passed"
		row["healthcheck_tool_count"] = checked.result.ToolCount
	}

	allOK := true
	for _, raw := range rows {
		row := raw.(map[string]any)
		preflightOK := row["command_ok"] == true && len(row["envRef_missing"].([]any)) == 0
		typeName := tx.GetString(row, "healthcheck_type", "invalid")
		status := tx.GetString(row, "healthcheck_status", "failed")
		enabled, _ := row["enabled"].(bool)
		rowOK := false
		switch {
		case typeName == "invalid":
			rowOK = false
		case !enabled:
			rowOK = true
		case typeName == "mcp_http":
			rowOK = status == "passed"
		default:
			rowOK = preflightOK && status != "failed"
		}
		row["ok"] = rowOK
		if !rowOK {
			allOK = false
		}
	}

	return map[string]any{
		"servers": rows,
		"all_ok":  allOK,
	}
}

func parseHealthcheck(serverSpec map[string]any) (healthcheckSpec, error) {
	defaultSpec := healthcheckSpec{Type: "skip", Timeout: defaultMCPHealthTimeout}
	raw, exists := serverSpec["healthcheck"]
	if !exists {
		return defaultSpec, nil
	}
	healthcheck, ok := raw.(map[string]any)
	if !ok {
		return defaultSpec, errHealthcheckShape
	}
	for key := range healthcheck {
		if key != "type" && key != "timeout_sec" {
			return defaultSpec, errHealthcheckField
		}
	}
	typeName, ok := healthcheck["type"].(string)
	if !ok {
		return defaultSpec, errHealthcheckShape
	}
	switch typeName {
	case "skip":
		defaultSpec.Type = "skip"
	case "mcp_stdio":
		defaultSpec.Type = "mcp_stdio"
	case "mcp_http":
		defaultSpec.Type = "mcp_http"
	default:
		return defaultSpec, errHealthcheckType
	}

	if rawTimeout, exists := healthcheck["timeout_sec"]; exists {
		seconds, ok := positiveInteger(rawTimeout)
		if !ok {
			return defaultSpec, errHealthcheckTimeout
		}
		defaultSpec.Timeout = time.Duration(seconds) * time.Second
	}

	if typeName != "mcp_http" {
		return defaultSpec, nil
	}

	if tx.GetString(serverSpec, "transport", "stdio") != "streamable_http" {
		return defaultSpec, errHealthcheckTransport
	}
	endpoint, ok := serverSpec["url"].(string)
	if !ok || !validHTTPHealthURL(endpoint) {
		return defaultSpec, errHealthcheckHTTPURL
	}
	defaultSpec.URL = endpoint

	if rawTokenRef, exists := serverSpec["bearerTokenEnvRef"]; exists {
		tokenRef, ok := rawTokenRef.(string)
		if !ok || !envKeyPattern.MatchString(tokenRef) {
			return defaultSpec, errHealthcheckTokenRef
		}
		defaultSpec.BearerTokenEnvRef = tokenRef
	}
	if rawHeaders, exists := serverSpec["headers"]; exists {
		headers, ok := stringHeaders(rawHeaders)
		if !ok {
			return defaultSpec, errHealthcheckHeaders
		}
		defaultSpec.Headers = headers
	}
	if defaultSpec.BearerTokenEnvRef != "" && !bearerHealthURLAllowed(defaultSpec.URL) {
		return defaultSpec, errHealthcheckBearerTLS
	}
	return defaultSpec, nil
}

func validHTTPHealthURL(raw string) bool {
	if raw == "" || strings.TrimSpace(raw) != raw {
		return false
	}
	parsed, err := url.Parse(raw)
	return err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host != "" && parsed.User == nil
}

func bearerHealthURLAllowed(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil {
		return false
	}
	if parsed.Scheme == "https" {
		return true
	}
	if parsed.Scheme != "http" {
		return false
	}
	hostname := strings.TrimSuffix(strings.ToLower(parsed.Hostname()), ".")
	if hostname == "localhost" {
		return true
	}
	ip := net.ParseIP(hostname)
	return ip != nil && ip.IsLoopback()
}

func stringHeaders(raw any) (map[string]string, bool) {
	headers := make(map[string]string)
	switch values := raw.(type) {
	case map[string]any:
		for key, rawValue := range values {
			value, ok := rawValue.(string)
			if !ok || !validHeader(key, value) {
				return nil, false
			}
			headers[key] = value
		}
	case map[string]string:
		for key, value := range values {
			if !validHeader(key, value) {
				return nil, false
			}
			headers[key] = value
		}
	default:
		return nil, false
	}
	return headers, true
}

func validHeader(key, value string) bool {
	return headerNamePattern.MatchString(key) && !strings.ContainsAny(value, "\r\n\x00")
}

func stringsToAny(values []string) []any {
	items := make([]any, len(values))
	for i, value := range values {
		items[i] = value
	}
	return items
}

func positiveInteger(value any) (int64, bool) {
	var number int64
	switch typed := value.(type) {
	case int:
		number = int64(typed)
	case int64:
		number = typed
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) || math.Trunc(typed) != typed || typed > math.MaxInt64 {
			return 0, false
		}
		number = int64(typed)
	case json.Number:
		parsed, err := strconv.ParseInt(string(typed), 10, 64)
		if err != nil {
			return 0, false
		}
		number = parsed
	default:
		return 0, false
	}
	maxTimeoutSeconds := int64(math.MaxInt64) / int64(time.Second)
	return number, number > 0 && number <= maxTimeoutSeconds
}

func commandIsExecutable(command string) bool {
	if command == "" {
		return false
	}
	if filepath.IsAbs(command) {
		info, err := os.Stat(command)
		return err == nil && !info.IsDir() && info.Mode()&0o111 != 0
	}
	_, err := exec.LookPath(command)
	return err == nil
}

func missingEnvironment(serverSpec map[string]any, envValues map[string]string) []string {
	var missing []string
	for _, key := range tx.GetStringSlice(serverSpec, "envRef") {
		if _, ok := envValues[key]; !ok {
			missing = append(missing, key)
		}
	}
	return missing
}

func resolvedServerEnvironment(serverSpec map[string]any, envValues map[string]string) map[string]string {
	environment := make(map[string]string)
	if static := tx.GetMap(serverSpec, "env"); static != nil {
		for key, raw := range static {
			if value, ok := raw.(string); ok {
				environment[key] = value
			}
		}
	}
	for _, key := range tx.GetStringSlice(serverSpec, "envRef") {
		if value, ok := envValues[key]; ok {
			environment[key] = value
		}
	}
	return environment
}

func resolvedServerArgs(serverSpec map[string]any, environment map[string]string) ([]string, bool) {
	raw, exists := serverSpec["args"]
	if !exists {
		return []string{}, true
	}
	items, ok := raw.([]any)
	if !ok {
		if stringItems, stringsOK := raw.([]string); stringsOK {
			items = make([]any, len(stringItems))
			for i, item := range stringItems {
				items[i] = item
			}
		} else {
			return nil, false
		}
	}

	args := make([]string, 0, len(items))
	for _, rawArg := range items {
		arg, ok := rawArg.(string)
		if !ok {
			return nil, false
		}
		args = append(args, expandEnvironment(arg, environment))
	}
	return args, true
}

func expandEnvironment(value string, environment map[string]string) string {
	return envPlaceholderPattern.ReplaceAllStringFunc(value, func(match string) string {
		parts := envPlaceholderPattern.FindStringSubmatch(match)
		if len(parts) == 2 {
			if replacement, ok := environment[parts[1]]; ok {
				return replacement
			}
		}
		return match
	})
}

func enabledServerNames(profiles, compat map[string]any, agentRegistry map[string]agents.AgentDefinition) map[string]bool {
	enabled := make(map[string]bool)
	for _, definition := range agentRegistry {
		if definition.Disabled {
			continue
		}
		identities := append([]string{definition.Name}, definition.Aliases...)
		for _, identity := range identities {
			for _, server := range assignedServers(identity, profiles, compat) {
				if !disabledForAnyIdentity(server, identities, profiles) {
					enabled[server] = true
				}
			}
		}
	}
	return enabled
}

func assignedServers(agent string, profiles, compat map[string]any) []string {
	var servers []string
	if profileAgents := tx.GetMap(profiles, "agents"); profileAgents != nil {
		if profile := tx.GetMap(profileAgents, agent); profile != nil {
			servers = tx.GetStringSlice(profile, "servers")
		}
	}
	if tx.GetBool(compat, "legacy_enabled", true) {
		if legacyProfiles := tx.GetMap(compat, "profilesPerAgent_map"); legacyProfiles != nil {
			if _, exists := legacyProfiles[agent]; exists {
				servers = stringSlice(legacyProfiles[agent])
			}
		}
	}
	return servers
}

func disabledForAnyIdentity(server string, identities []string, profiles map[string]any) bool {
	profileServers := tx.GetMap(profiles, "servers")
	if profileServers == nil {
		return false
	}
	serverProfile := tx.GetMap(profileServers, server)
	if serverProfile == nil {
		return false
	}
	disabledFor := tx.GetStringSlice(serverProfile, "disabled_for")
	for _, identity := range identities {
		if containsStr(disabledFor, identity) {
			return true
		}
	}
	return false
}

func stringSlice(raw any) []string {
	switch items := raw.(type) {
	case []string:
		return append([]string{}, items...)
	case []any:
		out := make([]string, 0, len(items))
		for _, item := range items {
			if value, ok := item.(string); ok {
				out = append(out, value)
			}
		}
		return out
	default:
		return nil
	}
}
