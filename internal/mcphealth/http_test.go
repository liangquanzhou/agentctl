package mcphealth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type httpRequestRecord struct {
	httpMethod      string
	method          string
	authorization   string
	tenant          string
	sessionID       string
	protocolVersion string
}

func TestCheckHTTPCompletesJSONHandshakeWithSessionAndAuthentication(t *testing.T) {
	const (
		token     = "http-token-secret-value"
		tenant    = "http-header-secret-value"
		sessionID = "http-session-secret-value"
	)

	var (
		mu      sync.Mutex
		records []httpRequestRecord
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			record := httpRequestRecord{
				httpMethod:      r.Method,
				method:          "DELETE",
				authorization:   r.Header.Get("Authorization"),
				tenant:          r.Header.Get("X-Tenant"),
				sessionID:       r.Header.Get("Mcp-Session-Id"),
				protocolVersion: r.Header.Get("MCP-Protocol-Version"),
			}
			mu.Lock()
			records = append(records, record)
			mu.Unlock()
			// Session cleanup is best-effort: even a server-side rejection must
			// not turn an otherwise successful health check into a failure.
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		var request map[string]any
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		record := httpRequestRecord{
			httpMethod:      r.Method,
			method:          stringValue(request["method"]),
			authorization:   r.Header.Get("Authorization"),
			tenant:          r.Header.Get("X-Tenant"),
			sessionID:       r.Header.Get("Mcp-Session-Id"),
			protocolVersion: r.Header.Get("MCP-Protocol-Version"),
		}
		mu.Lock()
		records = append(records, record)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		switch record.method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", sessionID)
			writeHTTPJSON(w, map[string]any{
				"jsonrpc": "2.0",
				"id":      1,
				"result": map[string]any{
					"protocolVersion": mcpProtocolVersion,
					"capabilities":    map[string]any{},
					"serverInfo":      map[string]any{"name": "http-test", "version": "1"},
				},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			writeHTTPJSON(w, map[string]any{
				"jsonrpc": "2.0",
				"id":      2,
				"result": map[string]any{
					"tools": []any{map[string]any{"name": "one"}, map[string]any{"name": "two"}},
				},
			})
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()

	result, err := CheckHTTP(context.Background(), HTTPConfig{
		URL:         server.URL,
		Headers:     map[string]string{"X-Tenant": tenant},
		BearerToken: token,
		Timeout:     time.Second,
	})
	if err != nil {
		t.Fatalf("CheckHTTP() error = %v", err)
	}
	if result.ToolCount != 2 || result.Duration <= 0 {
		t.Fatalf("CheckHTTP() result = %#v, want two tools and positive duration", result)
	}

	mu.Lock()
	got := append([]httpRequestRecord(nil), records...)
	mu.Unlock()
	if len(got) != 4 {
		t.Fatalf("request count = %d, want 4", len(got))
	}
	wantMethods := []string{"initialize", "notifications/initialized", "tools/list", "DELETE"}
	for i, record := range got {
		if record.method != wantMethods[i] {
			t.Fatalf("request %d method = %q, want %q", i, record.method, wantMethods[i])
		}
		if record.authorization != "Bearer "+token {
			t.Fatalf("request %d did not receive bearer authentication", i)
		}
		if record.tenant != tenant {
			t.Fatalf("request %d did not receive custom header", i)
		}
		wantHTTPMethod := http.MethodPost
		if i == len(got)-1 {
			wantHTTPMethod = http.MethodDelete
		}
		if record.httpMethod != wantHTTPMethod {
			t.Fatalf("request %d used the wrong HTTP method", i)
		}
		if i == 0 {
			if record.sessionID != "" {
				t.Fatal("initialize unexpectedly sent a session id")
			}
			continue
		}
		if record.sessionID != sessionID {
			t.Fatalf("request %d did not reuse the server session id", i)
		}
		if record.protocolVersion != mcpProtocolVersion {
			t.Fatalf("request %d did not send the negotiated protocol header", i)
		}
	}
}

func TestCheckHTTPRejectsBearerOverNonLoopbackPlaintext(t *testing.T) {
	const (
		endpointSecret = "http://example.invalid/plaintext-path-secret"
		tokenSecret    = "plaintext-token-secret"
	)
	_, err := CheckHTTP(context.Background(), HTTPConfig{
		URL:         endpointSecret,
		BearerToken: tokenSecret,
		Timeout:     time.Second,
	})
	if !errors.Is(err, ErrInsecureBearerTransport) {
		t.Fatalf("CheckHTTP() error = %v, want insecure bearer transport error", err)
	}
	if strings.Contains(err.Error(), endpointSecret) || strings.Contains(err.Error(), tokenSecret) {
		t.Fatal("insecure transport error exposed URL or token")
	}
}

func TestBearerTransportAllowsLoopbackFQDN(t *testing.T) {
	if !bearerTransportAllowed("http://localhost.:28582/mcp") {
		t.Fatal("localhost FQDN must be treated as loopback")
	}
}

func TestCheckHTTPAcceptsServerSentEvents(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request map[string]any
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch stringValue(request["method"]) {
		case "initialize":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}\n\n"))
			_, _ = w.Write([]byte("event: message\n"))
			_, _ = w.Write([]byte("data: {\"jsonrpc\":\"2.0\",\n"))
			_, _ = w.Write([]byte("data: \"id\":1,\"result\":{\"protocolVersion\":\"2025-06-18\"}}\n\n"))
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			_, _ = w.Write([]byte("data: {\"jsonrpc\":\"2.0\",\"id\":2,\"result\":{\"tools\":[{\"name\":\"one\"}]}}\n\n"))
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()

	result, err := CheckHTTP(context.Background(), HTTPConfig{URL: server.URL, Timeout: time.Second})
	if err != nil {
		t.Fatalf("CheckHTTP() error = %v", err)
	}
	if result.ToolCount != 1 {
		t.Fatalf("ToolCount = %d, want 1", result.ToolCount)
	}
}

func TestCheckHTTPTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(200 * time.Millisecond):
		}
	}))
	defer server.Close()

	started := time.Now()
	_, err := CheckHTTP(context.Background(), HTTPConfig{URL: server.URL, Timeout: 50 * time.Millisecond})
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("CheckHTTP() error = %v, want ErrTimeout", err)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("timed out HTTP check returned after %s", elapsed)
	}
}

func TestCheckHTTPDoesNotExposeTransportOrServerSecrets(t *testing.T) {
	const (
		pathSecret   = "http-path-secret-value"
		headerSecret = "http-header-secret-value"
		tokenSecret  = "http-token-secret-value"
		bodySecret   = "http-body-secret-value"
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Server-Secret", bodySecret)
		http.Error(w, bodySecret, http.StatusUnauthorized)
	}))
	defer server.Close()

	_, err := CheckHTTP(context.Background(), HTTPConfig{
		URL:         server.URL + "/" + pathSecret,
		Headers:     map[string]string{"X-Secret": headerSecret},
		BearerToken: tokenSecret,
		Timeout:     time.Second,
	})
	if !errors.Is(err, ErrInitialize) {
		t.Fatalf("CheckHTTP() error = %v, want ErrInitialize", err)
	}
	for _, secret := range []string{server.URL, pathSecret, headerSecret, tokenSecret, bodySecret} {
		if strings.Contains(err.Error(), secret) {
			t.Fatal("HTTP health error exposed a URL, header, or token")
		}
	}
}

func writeHTTPJSON(w http.ResponseWriter, value any) {
	_ = json.NewEncoder(w).Encode(value)
}

func stringValue(value any) string {
	text, _ := value.(string)
	return text
}
