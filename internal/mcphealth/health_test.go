package mcphealth

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestCheckCompletesLegacyHandshake(t *testing.T) {
	result, err := Check(context.Background(), helperConfig("success", time.Second))
	if err != nil {
		t.Fatalf("Check() error = %v", err)
	}
	if result.ToolCount != 2 {
		t.Fatalf("ToolCount = %d, want 2", result.ToolCount)
	}
	if result.Duration <= 0 {
		t.Fatalf("Duration = %s, want positive", result.Duration)
	}
}

func TestCheckTimesOutAndReapsProcess(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "helper.pid")
	cfg := helperConfig("timeout", 500*time.Millisecond)
	cfg.Env["MCPHEALTH_HELPER_PID_FILE"] = pidFile
	started := time.Now()
	_, err := Check(context.Background(), cfg)
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("Check() error = %v, want ErrTimeout", err)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("timed out check returned after %s", elapsed)
	}
	payload, readErr := os.ReadFile(pidFile)
	if readErr != nil {
		t.Fatalf("read helper pid: %v", readErr)
	}
	pid, parseErr := strconv.Atoi(string(payload))
	if parseErr != nil {
		t.Fatalf("parse helper pid: %v", parseErr)
	}
	assertProcessGone(t, pid)
}

func TestCheckTimesOutAndKillsDescendantProcessGroup(t *testing.T) {
	descendantPIDFile := filepath.Join(t.TempDir(), "descendant.pid")
	cfg := helperConfig("descendant-timeout", 500*time.Millisecond)
	cfg.Env["MCPHEALTH_DESCENDANT_PID_FILE"] = descendantPIDFile

	_, err := Check(context.Background(), cfg)
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("Check() error = %v, want ErrTimeout", err)
	}
	payload, readErr := os.ReadFile(descendantPIDFile)
	if readErr != nil {
		t.Fatalf("read descendant pid: %v", readErr)
	}
	pid, parseErr := strconv.Atoi(string(payload))
	if parseErr != nil {
		t.Fatalf("parse descendant pid: %v", parseErr)
	}
	assertProcessGone(t, pid)
}

func TestCheckCancellationKillsDescendantProcessGroup(t *testing.T) {
	descendantPIDFile := filepath.Join(t.TempDir(), "descendant.pid")
	cfg := helperConfig("descendant-timeout", 10*time.Second)
	cfg.Env["MCPHEALTH_DESCENDANT_PID_FILE"] = descendantPIDFile
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, err := Check(ctx, cfg)
		result <- err
	}()

	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(descendantPIDFile); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("descendant PID file was not created")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()

	select {
	case err := <-result:
		if !errors.Is(err, ErrCanceled) {
			t.Fatalf("Check() error = %v, want ErrCanceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("canceled health check did not return")
	}
	payload, readErr := os.ReadFile(descendantPIDFile)
	if readErr != nil {
		t.Fatalf("read descendant pid: %v", readErr)
	}
	pid, parseErr := strconv.Atoi(string(payload))
	if parseErr != nil {
		t.Fatalf("parse descendant pid: %v", parseErr)
	}
	assertProcessGone(t, pid)
}

func TestCheckDoesNotExposeServerErrorOrProcessSecrets(t *testing.T) {
	cfg := helperConfig("rpc-error", time.Second)
	cfg.Args = append(cfg.Args, "--", "argument-secret-value")
	cfg.Env["HEALTH_ENV_SECRET"] = "environment-secret-value"

	_, err := Check(context.Background(), cfg)
	if !errors.Is(err, ErrInitialize) {
		t.Fatalf("Check() error = %v, want ErrInitialize", err)
	}
	for _, secret := range []string{
		"server-secret-value",
		"argument-secret-value",
		"environment-secret-value",
	} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error exposed secret %q", secret)
		}
	}
}

func TestCheckRejectsMalformedToolsList(t *testing.T) {
	_, err := Check(context.Background(), helperConfig("malformed-tools", time.Second))
	if !errors.Is(err, ErrProtocol) {
		t.Fatalf("Check() error = %v, want ErrProtocol", err)
	}
}

func helperConfig(mode string, timeout time.Duration) Config {
	return Config{
		Command: os.Args[0],
		Args:    []string{"-test.run=^TestMCPHealthHelperProcess$"},
		Env: map[string]string{
			"GO_WANT_MCPHEALTH_HELPER": "1",
			"MCPHEALTH_HELPER_MODE":    mode,
		},
		Timeout: timeout,
	}
}

func TestMCPHealthHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_MCPHEALTH_HELPER") != "1" {
		return
	}
	if pidFile := os.Getenv("MCPHEALTH_HELPER_PID_FILE"); pidFile != "" {
		if err := os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	mode := os.Getenv("MCPHEALTH_HELPER_MODE")
	scanner := bufio.NewScanner(os.Stdin)
	encoder := json.NewEncoder(os.Stdout)

	initialize := helperReadMessage(t, scanner)
	if initialize["method"] != "initialize" || fmt.Sprint(initialize["id"]) != "1" {
		t.Fatalf("first message was not initialize")
	}
	if mode == "timeout" {
		time.Sleep(10 * time.Second)
		return
	}
	if mode == "descendant-timeout" {
		descendant := exec.Command(os.Args[0], "-test.run=^TestMCPHealthDescendantProcess$")
		descendant.Env = append(os.Environ(), "GO_WANT_MCPHEALTH_DESCENDANT=1")
		if err := descendant.Start(); err != nil {
			t.Fatal(err)
		}
		pidFile := os.Getenv("MCPHEALTH_DESCENDANT_PID_FILE")
		if err := os.WriteFile(pidFile, []byte(strconv.Itoa(descendant.Process.Pid)), 0o600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Second)
		return
	}
	if mode == "rpc-error" {
		helperWriteMessage(t, encoder, map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"error": map[string]any{
				"code":    -32000,
				"message": "server-secret-value",
			},
		})
		return
	}

	// Ensure the client ignores an interleaved notification while waiting for
	// its initialize response.
	helperWriteMessage(t, encoder, map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/progress",
		"params":  map[string]any{},
	})
	helperWriteMessage(t, encoder, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"result": map[string]any{
			"protocolVersion": "2025-06-18",
			"capabilities":    map[string]any{},
			"serverInfo": map[string]any{
				"name":    "test-server",
				"version": "1",
			},
		},
	})

	initialized := helperReadMessage(t, scanner)
	if initialized["method"] != "notifications/initialized" {
		t.Fatalf("second message was not notifications/initialized")
	}
	toolsList := helperReadMessage(t, scanner)
	if toolsList["method"] != "tools/list" || fmt.Sprint(toolsList["id"]) != "2" {
		t.Fatalf("third message was not tools/list")
	}

	toolsResult := map[string]any{}
	if mode != "malformed-tools" {
		toolsResult["tools"] = []any{
			map[string]any{"name": "first"},
			map[string]any{"name": "second"},
		}
	}
	helperWriteMessage(t, encoder, map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"result":  toolsResult,
	})
}

func TestMCPHealthDescendantProcess(t *testing.T) {
	if os.Getenv("GO_WANT_MCPHEALTH_DESCENDANT") != "1" {
		return
	}
	// The group cleanup must escalate to SIGKILL for descendants that ignore
	// the graceful signal.
	signal.Ignore(syscall.SIGTERM)
	time.Sleep(10 * time.Second)
}

func assertProcessGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		process, findErr := os.FindProcess(pid)
		if findErr != nil {
			return
		}
		if signalErr := process.Signal(syscall.Signal(0)); signalErr != nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("process %d is still alive", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func helperReadMessage(t *testing.T, scanner *bufio.Scanner) map[string]any {
	t.Helper()
	if !scanner.Scan() {
		t.Fatalf("stdin closed before expected message")
	}
	var message map[string]any
	if err := json.Unmarshal(scanner.Bytes(), &message); err != nil {
		t.Fatalf("invalid JSON request")
	}
	return message
}

func helperWriteMessage(t *testing.T, encoder *json.Encoder, message map[string]any) {
	t.Helper()
	if err := encoder.Encode(message); err != nil {
		t.Fatalf("write response failed")
	}
}
