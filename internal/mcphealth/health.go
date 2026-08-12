// Package mcphealth performs runtime health checks for stdio and Streamable
// HTTP MCP servers.
package mcphealth

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"sort"
	"strings"
	"syscall"
	"time"
)

const (
	defaultTimeout     = 10 * time.Second
	cleanupGrace       = 200 * time.Millisecond
	maxMessageSize     = 16 * 1024 * 1024
	mcpProtocolVersion = "2025-06-18"
)

var (
	// ErrTimeout reports that the complete MCP handshake exceeded its deadline.
	ErrTimeout = errors.New("mcp health check timed out")
	// ErrCanceled reports caller cancellation, such as CLI SIGINT/SIGTERM.
	ErrCanceled = errors.New("mcp health check canceled")
	// ErrStart reports that the MCP child process could not be started.
	ErrStart = errors.New("mcp health check could not start the server")
	// ErrProtocol reports malformed or incomplete MCP JSON-RPC traffic.
	ErrProtocol = errors.New("mcp health check received an invalid protocol response")
	// ErrInitialize reports a JSON-RPC error response to initialize.
	ErrInitialize = errors.New("mcp health check initialize failed")
	// ErrToolsList reports a JSON-RPC error response to tools/list.
	ErrToolsList = errors.New("mcp health check tools/list failed")
	// ErrHTTPTransport reports an HTTP request failure without exposing its URL
	// or request headers.
	ErrHTTPTransport = errors.New("mcp health check HTTP transport failed")
	// ErrInsecureBearerTransport prevents credentials from being sent over
	// plaintext HTTP except to a loopback endpoint.
	ErrInsecureBearerTransport = errors.New("mcp health check refused insecure bearer transport")
)

// Config describes one stdio MCP process. Args and Env are never included in
// returned errors because either may contain credentials.
type Config struct {
	Command string
	Args    []string
	Env     map[string]string
	Timeout time.Duration
}

// Result contains non-sensitive facts established by a successful check.
type Result struct {
	Duration  time.Duration
	ToolCount int
}

type rpcMessage struct {
	ID     json.RawMessage `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

// Check starts the configured server and performs the legacy stdio sequence:
// initialize, notifications/initialized, then tools/list.
func Check(parent context.Context, cfg Config) (result Result, err error) {
	startedAt := time.Now()
	defer func() {
		result.Duration = time.Since(startedAt)
	}()

	if strings.TrimSpace(cfg.Command) == "" {
		return result, ErrStart
	}

	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, cfg.Command, cfg.Args...)
	cmd.Env = mergedEnvironment(cfg.Env)
	// Give the server and any wrappers/descendants their own process group so
	// cleanup cannot leave background MCP processes behind or signal our group.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, pipeErr := cmd.StdinPipe()
	if pipeErr != nil {
		return result, ErrStart
	}
	stdout, pipeErr := cmd.StdoutPipe()
	if pipeErr != nil {
		return result, ErrStart
	}
	// Deliberately leave stderr unset. os/exec connects it to the null device,
	// preventing a server from reflecting credentials into health output.
	if startErr := cmd.Start(); startErr != nil {
		return result, ErrStart
	}
	defer stopProcess(cmd, stdin)
	// A wrapper may leave a descendant holding the stdout file descriptor even
	// after CommandContext kills the direct child. Close our read end at the
	// deadline so Scanner cannot outlive the configured timeout.
	stopWatching := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = stdout.Close()
		case <-stopWatching:
		}
	}()
	defer close(stopWatching)

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), maxMessageSize)
	encoder := json.NewEncoder(stdin)

	initialize := map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": mcpProtocolVersion,
			"capabilities":    map[string]any{},
			"clientInfo": map[string]any{
				"name":    "agentctl-health",
				"version": "1",
			},
		},
	}
	if writeErr := encoder.Encode(initialize); writeErr != nil {
		return result, classifyContextError(ctx, ErrProtocol)
	}
	initializeResult, readErr := readResponse(ctx, scanner, "1", ErrInitialize)
	if readErr != nil {
		return result, readErr
	}
	var initializeObject map[string]json.RawMessage
	if json.Unmarshal(initializeResult, &initializeObject) != nil || initializeObject == nil {
		return result, ErrProtocol
	}

	initialized := map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/initialized",
		"params":  map[string]any{},
	}
	if writeErr := encoder.Encode(initialized); writeErr != nil {
		return result, classifyContextError(ctx, ErrProtocol)
	}

	toolsList := map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/list",
		"params":  map[string]any{},
	}
	if writeErr := encoder.Encode(toolsList); writeErr != nil {
		return result, classifyContextError(ctx, ErrProtocol)
	}
	toolsResult, readErr := readResponse(ctx, scanner, "2", ErrToolsList)
	if readErr != nil {
		return result, readErr
	}
	var toolsObject map[string]json.RawMessage
	if json.Unmarshal(toolsResult, &toolsObject) != nil || toolsObject == nil {
		return result, ErrProtocol
	}
	toolsRaw, ok := toolsObject["tools"]
	if !ok {
		return result, ErrProtocol
	}
	var tools []json.RawMessage
	if json.Unmarshal(toolsRaw, &tools) != nil {
		return result, ErrProtocol
	}

	result.ToolCount = len(tools)
	return result, nil
}

func readResponse(ctx context.Context, scanner *bufio.Scanner, expectedID string, rpcError error) (json.RawMessage, error) {
	for scanner.Scan() {
		var message rpcMessage
		if json.Unmarshal(scanner.Bytes(), &message) != nil {
			return nil, ErrProtocol
		}
		if len(message.ID) == 0 || string(message.ID) != expectedID {
			// Notifications and unrelated responses may be interleaved.
			continue
		}
		if hasJSONValue(message.Error) {
			return nil, rpcError
		}
		if !hasJSONValue(message.Result) {
			return nil, ErrProtocol
		}
		return message.Result, nil
	}
	return nil, classifyContextError(ctx, ErrProtocol)
}

func hasJSONValue(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed != "" && trimmed != "null"
}

func classifyContextError(ctx context.Context, fallback error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return ErrTimeout
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return ErrCanceled
	}
	return fallback
}

func mergedEnvironment(overrides map[string]string) []string {
	values := make(map[string]string)
	for _, entry := range os.Environ() {
		if idx := strings.IndexByte(entry, '='); idx >= 0 {
			values[entry[:idx]] = entry[idx+1:]
		}
	}
	for key, value := range overrides {
		values[key] = value
	}

	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	environment := make([]string, 0, len(keys))
	for _, key := range keys {
		environment = append(environment, key+"="+values[key])
	}
	return environment
}

func stopProcess(cmd *exec.Cmd, stdin interface{ Close() error }) {
	_ = stdin.Close()
	if cmd.Process == nil || cmd.Process.Pid <= 0 {
		return
	}

	// Setpgid makes the child PID the process-group ID. The strictly positive
	// check above is important: Kill(0, ...) would signal agentctl's own group.
	processGroupID := cmd.Process.Pid
	_ = syscall.Kill(-processGroupID, syscall.SIGTERM)

	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()

	if waitForProcessGroupExit(processGroupID, done, cleanupGrace) {
		return
	}

	_ = syscall.Kill(-processGroupID, syscall.SIGKILL)
	<-done
	_ = waitForProcessGroupExit(processGroupID, done, cleanupGrace)
}

func waitForProcessGroupExit(processGroupID int, directDone <-chan struct{}, timeout time.Duration) bool {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()

	directExited := false
	done := directDone
	for {
		if directExited && !processGroupExists(processGroupID) {
			return true
		}
		select {
		case <-done:
			directExited = true
			done = nil
		case <-ticker.C:
		case <-timer.C:
			return false
		}
	}
}

func processGroupExists(processGroupID int) bool {
	if processGroupID <= 0 {
		return false
	}
	err := syscall.Kill(-processGroupID, syscall.Signal(0))
	return err == nil || errors.Is(err, syscall.EPERM)
}
