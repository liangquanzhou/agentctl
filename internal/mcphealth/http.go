package mcphealth

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	headerMCPSessionID       = "Mcp-Session-Id"
	headerMCPProtocolVersion = "MCP-Protocol-Version"
	sessionCleanupTimeout    = 500 * time.Millisecond
)

// HTTPConfig describes one Streamable HTTP MCP endpoint. URL, Headers, and
// BearerToken are deliberately excluded from every returned error because all
// three may contain credentials.
type HTTPConfig struct {
	URL         string
	Headers     map[string]string
	BearerToken string
	Timeout     time.Duration
}

// CheckHTTP performs the Streamable HTTP sequence: initialize,
// notifications/initialized, then tools/list. If initialize establishes an
// MCP session, subsequent requests carry that opaque session ID.
func CheckHTTP(parent context.Context, cfg HTTPConfig) (result Result, err error) {
	startedAt := time.Now()
	defer func() {
		result.Duration = time.Since(startedAt)
	}()
	if cfg.BearerToken != "" && !bearerTransportAllowed(cfg.URL) {
		return result, ErrInsecureBearerTransport
	}

	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	client := &http.Client{
		// Following a redirect could forward authentication to a different
		// origin. Health checks fail closed instead.
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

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
	response, requestErr := postMCP(ctx, client, cfg, initialize, "", "")
	if requestErr != nil {
		return result, requestErr
	}
	sessionID := response.Header.Get(headerMCPSessionID)
	sessionProtocolVersion := mcpProtocolVersion
	if sessionID != "" {
		defer func() {
			closeHTTPSession(client, cfg, sessionID, sessionProtocolVersion)
		}()
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		_ = response.Body.Close()
		return result, ErrInitialize
	}
	initializeResult, readErr := readHTTPResponse(ctx, response, "1", ErrInitialize)
	if readErr != nil {
		return result, readErr
	}
	protocolVersion, valid := initializeProtocolVersion(initializeResult)
	if !valid {
		return result, ErrProtocol
	}
	sessionProtocolVersion = protocolVersion

	initialized := map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/initialized",
		"params":  map[string]any{},
	}
	response, requestErr = postMCP(ctx, client, cfg, initialized, sessionID, protocolVersion)
	if requestErr != nil {
		return result, requestErr
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		_ = response.Body.Close()
		return result, ErrInitialize
	}
	_ = response.Body.Close()

	toolsList := map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/list",
		"params":  map[string]any{},
	}
	response, requestErr = postMCP(ctx, client, cfg, toolsList, sessionID, protocolVersion)
	if requestErr != nil {
		return result, requestErr
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		_ = response.Body.Close()
		return result, ErrToolsList
	}
	toolsResult, readErr := readHTTPResponse(ctx, response, "2", ErrToolsList)
	if readErr != nil {
		return result, readErr
	}
	toolCount, valid := toolsResultCount(toolsResult)
	if !valid {
		return result, ErrProtocol
	}
	result.ToolCount = toolCount
	return result, nil
}

func postMCP(
	ctx context.Context,
	client *http.Client,
	cfg HTTPConfig,
	payload map[string]any,
	sessionID string,
	protocolVersion string,
) (*http.Response, error) {
	body, marshalErr := json.Marshal(payload)
	if marshalErr != nil {
		return nil, ErrProtocol
	}
	request, requestErr := newMCPRequest(ctx, http.MethodPost, cfg, bytes.NewReader(body), sessionID, protocolVersion)
	if requestErr != nil {
		return nil, classifyContextError(ctx, ErrHTTPTransport)
	}

	response, doErr := client.Do(request)
	if doErr != nil {
		return nil, classifyContextError(ctx, ErrHTTPTransport)
	}
	return response, nil
}

func newMCPRequest(
	ctx context.Context,
	method string,
	cfg HTTPConfig,
	body io.Reader,
	sessionID string,
	protocolVersion string,
) (*http.Request, error) {
	request, requestErr := http.NewRequestWithContext(ctx, method, cfg.URL, body)
	if requestErr != nil {
		return nil, requestErr
	}
	for key, value := range cfg.Headers {
		request.Header.Set(key, value)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	request.Header.Set("Accept", "application/json, text/event-stream")
	if cfg.BearerToken != "" {
		request.Header.Set("Authorization", "Bearer "+cfg.BearerToken)
	}
	if sessionID != "" {
		request.Header.Set(headerMCPSessionID, sessionID)
	}
	if protocolVersion != "" {
		request.Header.Set(headerMCPProtocolVersion, protocolVersion)
	}

	return request, nil
}

func closeHTTPSession(client *http.Client, cfg HTTPConfig, sessionID, protocolVersion string) {
	ctx, cancel := context.WithTimeout(context.Background(), sessionCleanupTimeout)
	defer cancel()
	request, requestErr := newMCPRequest(ctx, http.MethodDelete, cfg, nil, sessionID, protocolVersion)
	if requestErr != nil {
		return
	}
	response, doErr := client.Do(request)
	if doErr != nil {
		return
	}
	_ = response.Body.Close()
}

func bearerTransportAllowed(rawURL string) bool {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	if strings.EqualFold(parsed.Scheme, "https") {
		return parsed.Host != ""
	}
	if !strings.EqualFold(parsed.Scheme, "http") || parsed.Host == "" {
		return false
	}
	hostname := strings.TrimSuffix(strings.ToLower(parsed.Hostname()), ".")
	if hostname == "localhost" {
		return true
	}
	ip := net.ParseIP(hostname)
	return ip != nil && ip.IsLoopback()
}

func readHTTPResponse(ctx context.Context, response *http.Response, expectedID string, rpcError error) (json.RawMessage, error) {
	defer response.Body.Close()
	mediaType, _, parseErr := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if parseErr != nil {
		return nil, ErrProtocol
	}

	switch {
	case mediaType == "text/event-stream":
		return readSSEResponse(ctx, response.Body, expectedID, rpcError)
	case mediaType == "application/json" || strings.HasSuffix(mediaType, "+json"):
		decoder := json.NewDecoder(io.LimitReader(response.Body, maxMessageSize+1))
		var message rpcMessage
		if decoder.Decode(&message) != nil {
			return nil, classifyContextError(ctx, ErrProtocol)
		}
		return responseResult(message, expectedID, rpcError)
	default:
		return nil, ErrProtocol
	}
}

func readSSEResponse(ctx context.Context, body io.Reader, expectedID string, rpcError error) (json.RawMessage, error) {
	scanner := bufio.NewScanner(io.LimitReader(body, maxMessageSize+1))
	scanner.Buffer(make([]byte, 64*1024), maxMessageSize)
	var eventData strings.Builder

	consumeEvent := func() (json.RawMessage, error, bool) {
		if eventData.Len() == 0 {
			return nil, nil, false
		}
		data := eventData.String()
		eventData.Reset()
		if strings.TrimSpace(data) == "[DONE]" {
			return nil, nil, false
		}
		var message rpcMessage
		if json.Unmarshal([]byte(data), &message) != nil {
			return nil, ErrProtocol, true
		}
		if len(message.ID) == 0 || string(message.ID) != expectedID {
			return nil, nil, false
		}
		result, resultErr := responseResult(message, expectedID, rpcError)
		return result, resultErr, true
	}

	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if line == "" {
			if result, eventErr, done := consumeEvent(); done {
				return result, eventErr
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, found := strings.Cut(line, ":")
		if !found || field != "data" {
			continue
		}
		value = strings.TrimPrefix(value, " ")
		if eventData.Len() > 0 {
			eventData.WriteByte('\n')
		}
		eventData.WriteString(value)
	}
	if result, eventErr, done := consumeEvent(); done {
		return result, eventErr
	}
	return nil, classifyContextError(ctx, ErrProtocol)
}

func responseResult(message rpcMessage, expectedID string, rpcError error) (json.RawMessage, error) {
	if len(message.ID) == 0 || string(message.ID) != expectedID {
		return nil, ErrProtocol
	}
	if hasJSONValue(message.Error) {
		return nil, rpcError
	}
	if !hasJSONValue(message.Result) {
		return nil, ErrProtocol
	}
	return message.Result, nil
}

func initializeProtocolVersion(result json.RawMessage) (string, bool) {
	var object map[string]json.RawMessage
	if json.Unmarshal(result, &object) != nil || object == nil {
		return "", false
	}
	var protocolVersion string
	if json.Unmarshal(object["protocolVersion"], &protocolVersion) != nil || strings.TrimSpace(protocolVersion) == "" {
		return "", false
	}
	return protocolVersion, true
}

func toolsResultCount(result json.RawMessage) (int, bool) {
	var object map[string]json.RawMessage
	if json.Unmarshal(result, &object) != nil || object == nil {
		return 0, false
	}
	toolsRaw, exists := object["tools"]
	if !exists {
		return 0, false
	}
	var tools []json.RawMessage
	if json.Unmarshal(toolsRaw, &tools) != nil {
		return 0, false
	}
	return len(tools), true
}
