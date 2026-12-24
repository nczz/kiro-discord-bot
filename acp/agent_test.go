package acp_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nczz/kiro-discord-bot/acp"
	"github.com/nczz/kiro-discord-bot/internal/kirosettings"
)

func kiroCLI(t *testing.T) string {
	cli := os.Getenv("KIRO_CLI")
	if cli == "" {
		t.Skip("set KIRO_CLI to run integration tests")
	}
	return cli
}

func TestResolveKiroCLIAbsolute(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("Executable: %v", err)
	}
	resolved, err := acp.ResolveKiroCLI(exe)
	if err != nil {
		t.Fatalf("ResolveKiroCLI: %v", err)
	}
	if resolved != exe {
		t.Fatalf("expected %q, got %q", exe, resolved)
	}
}

func TestResolveKiroCLIMissing(t *testing.T) {
	_, err := acp.ResolveKiroCLI("definitely-not-kiro-cli")
	if err == nil {
		t.Fatal("expected missing binary error")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected not found error, got %v", err)
	}
}

func TestStartAndAsk(t *testing.T) {
	cli := kiroCLI(t)
	agent, err := acp.StartAgent("test-ask", cli, os.TempDir(), "", acp.AgentOptions{TrustAllTools: true})
	if err != nil {
		t.Fatalf("StartAgent: %v", err)
	}
	defer agent.Stop()

	if agent.Pid() == 0 {
		t.Fatal("expected non-zero PID")
	}
	if agent.SessionID == "" {
		t.Fatal("expected non-empty session ID")
	}
	if agent.ProtocolVersion() != acp.ProtocolVersionV1 {
		t.Fatalf("protocol version = %d, want v1", agent.ProtocolVersion())
	}
	if !agent.IsAlive() {
		t.Fatal("expected agent to be alive")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	resp, err := agent.Ask(ctx, "Reply with exactly: PONG", nil)
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	if !strings.Contains(resp, "PONG") {
		t.Errorf("expected PONG, got: %s", resp)
	}
}

func TestKiroV3StartAndAsk(t *testing.T) {
	cli := kiroCLI(t)
	agent, err := acp.StartAgent("test-v3-ask", cli, os.TempDir(), "", acp.AgentOptions{
		KiroAgentEngine: acp.KiroAgentEngineV3,
		TrustAllTools:   true,
	})
	if err != nil {
		t.Fatalf("StartAgent V3: %v", err)
	}
	defer agent.Stop()
	if agent.ProtocolVersion() != acp.ProtocolVersionV1 {
		t.Fatalf("V3 protocol version = %d, want v1", agent.ProtocolVersion())
	}

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	resp, err := agent.Ask(ctx, "Reply with exactly: PONG_V3", nil)
	if err != nil {
		t.Fatalf("Ask V3: %v", err)
	}
	if !strings.Contains(resp, "PONG_V3") {
		t.Fatalf("V3 response = %q, want PONG_V3", resp)
	}
}

func TestKiroV3CompactIntegration(t *testing.T) {
	cli := kiroCLI(t)
	agent, err := acp.StartAgent("test-v3-compact", cli, os.TempDir(), "", acp.AgentOptions{
		KiroAgentEngine: acp.KiroAgentEngineV3,
		TrustAllTools:   true,
	})
	if err != nil {
		t.Fatalf("StartAgent V3: %v", err)
	}
	defer agent.Stop()
	if !agent.SupportsKiroExtension(acp.MethodKiroCompact) {
		t.Skipf("%s is not advertised", acp.MethodKiroCompact)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	if _, err := agent.Ask(ctx, "Reply with exactly: BEFORE_COMPACT", nil); err != nil {
		cancel()
		t.Fatalf("pre-compact Ask: %v", err)
	}
	cancel()

	ctx, cancel = context.WithTimeout(context.Background(), 180*time.Second)
	if _, err := agent.Compact(ctx, nil); err != nil {
		cancel()
		t.Fatalf("Compact V3: %v", err)
	}
	cancel()

	ctx, cancel = context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	resp, err := agent.Ask(ctx, "Reply with exactly: AFTER_COMPACT", nil)
	if err != nil {
		t.Fatalf("post-compact Ask: %v", err)
	}
	if !strings.Contains(resp, "AFTER_COMPACT") {
		t.Fatalf("post-compact response = %q, want AFTER_COMPACT", resp)
	}
}

func TestStreaming(t *testing.T) {
	cli := kiroCLI(t)
	agent, err := acp.StartAgent("test-stream", cli, os.TempDir(), "", acp.AgentOptions{TrustAllTools: true})
	if err != nil {
		t.Fatalf("StartAgent: %v", err)
	}
	defer agent.Stop()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	var chunks int
	resp, err := agent.Ask(ctx, "Count from 1 to 3, one number per line.", func(chunk string) {
		chunks++
	})
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	if chunks == 0 {
		t.Error("expected at least one chunk")
	}
	if resp == "" {
		t.Error("expected non-empty response")
	}
	t.Logf("chunks=%d response=%q", chunks, resp[:min(len(resp), 100)])
}

func TestCancel(t *testing.T) {
	cli := kiroCLI(t)
	agent, err := acp.StartAgent("test-cancel", cli, os.TempDir(), "", acp.AgentOptions{TrustAllTools: true})
	if err != nil {
		t.Fatalf("StartAgent: %v", err)
	}
	defer agent.Stop()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	_, err = agent.Ask(ctx, "Write a 10000 word essay about the history of computing.", nil)
	if err == nil {
		t.Log("WARN: completed before timeout")
		return
	}
	if !strings.Contains(err.Error(), "context deadline exceeded") {
		t.Errorf("expected deadline exceeded, got: %v", err)
	}
}

func TestStop(t *testing.T) {
	cli := kiroCLI(t)
	agent, err := acp.StartAgent("test-stop", cli, os.TempDir(), "", acp.AgentOptions{TrustAllTools: true})
	if err != nil {
		t.Fatalf("StartAgent: %v", err)
	}

	pid := agent.Pid()
	if pid == 0 {
		t.Fatal("expected non-zero PID")
	}

	agent.Stop()

	time.Sleep(500 * time.Millisecond)
	// Verify process is gone
	proc, err := os.FindProcess(pid)
	if err == nil {
		err = proc.Signal(nil)
	}
	if err == nil {
		t.Errorf("process %d still alive after Stop", pid)
	}
}

func TestContextMemory(t *testing.T) {
	cli := kiroCLI(t)
	agent, err := acp.StartAgent("test-memory", cli, os.TempDir(), "", acp.AgentOptions{TrustAllTools: true})
	if err != nil {
		t.Fatalf("StartAgent: %v", err)
	}
	defer agent.Stop()

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	_, err = agent.Ask(ctx, "Remember this code: ZETA-9001", nil)
	if err != nil {
		t.Fatalf("Ask 1: %v", err)
	}

	resp, err := agent.Ask(ctx, "What code did I just give you?", nil)
	if err != nil {
		t.Fatalf("Ask 2: %v", err)
	}
	if !strings.Contains(resp, "ZETA-9001") {
		t.Errorf("expected ZETA-9001, got: %s", resp)
	}
}

func TestStartAgentClientInfoDefaultVersion(t *testing.T) {
	cli := kiroCLI(t)
	agent, err := acp.StartAgent("test-client-info", cli, os.TempDir(), "", acp.AgentOptions{
		TrustAllTools: true,
		BotName:       "kiro-discord-bot-test",
	})
	if err != nil {
		t.Fatalf("StartAgent with clientInfo name only: %v", err)
	}
	defer agent.Stop()

	if agent.SessionID == "" {
		t.Fatal("expected session to start with defaulted clientInfo.version")
	}
}

func TestLoadSessionRestoresContext(t *testing.T) {
	cli := kiroCLI(t)
	seed, err := acp.StartAgent("test-load-seed", cli, os.TempDir(), "", acp.AgentOptions{TrustAllTools: true})
	if err != nil {
		t.Fatalf("StartAgent seed: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	_, err = seed.Ask(ctx, "Remember this exact token for session/load: SESSION_LOAD_FIXTURE_TOKEN. Reply with exactly SAVED.", nil)
	if err != nil {
		seed.Stop()
		t.Fatalf("seed Ask: %v", err)
	}
	sessionID := seed.SessionID
	seed.Stop()

	loaded, err := acp.StartAgent("test-load-restore", cli, os.TempDir(), "", acp.AgentOptions{
		TrustAllTools: true,
		LoadSessionID: sessionID,
	})
	if err != nil {
		t.Fatalf("StartAgent load: %v", err)
	}
	defer loaded.Stop()
	if !loaded.LoadedSession() {
		t.Fatalf("expected session/load to be used for %s, got new session %s", sessionID, loaded.SessionID)
	}
	if loaded.SessionID != sessionID {
		t.Fatalf("loaded session = %s, want %s", loaded.SessionID, sessionID)
	}

	resp, err := loaded.Ask(ctx, "What exact session/load token did I ask you to remember? Reply with only the token.", nil)
	if err != nil {
		t.Fatalf("load recall Ask: %v", err)
	}
	if !strings.Contains(resp, "SESSION_LOAD_FIXTURE_TOKEN") {
		t.Fatalf("expected restored context token, got: %s", resp)
	}
}

func TestKiroCompactWaitsForAsyncCompletion(t *testing.T) {
	if os.Getenv("RUN_KIRO_COMPACT_SMOKE") == "" {
		t.Skip("set RUN_KIRO_COMPACT_SMOKE=1 and KIRO_CLI to run Kiro compact smoke")
	}
	cli := kiroCLI(t)
	sessionDir := t.TempDir()
	runtimeHome := filepath.Join(t.TempDir(), "kiro-home")
	runtimeMCP, err := kirosettings.EnsureRuntimeSettings(runtimeHome)
	if err != nil {
		t.Fatalf("prepare runtime settings: %v", err)
	}
	agent, err := acp.StartAgent("test-compact-wait", cli, t.TempDir(), "", acp.AgentOptions{
		TrustAllTools: true,
		Env: []string{
			"KIRO_HOME=" + runtimeHome,
			"KIRO_MCP_CONFIG=" + runtimeMCP,
			"KIRO_SESSION_DIR=" + sessionDir,
		},
	})
	if err != nil {
		t.Fatalf("StartAgent: %v", err)
	}
	defer agent.Stop()

	for i := 1; i <= 3; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
		payload := strings.Repeat(fmt.Sprintf("compact-smoke-%02d-", i), 320)
		resp, err := agent.Ask(ctx, fmt.Sprintf("Do not use tools. Read this payload silently and reply exactly ACK_%d.\n%s", i, payload), nil)
		cancel()
		if err != nil {
			t.Fatalf("seed turn %d: %v", i, err)
		}
		if !strings.Contains(resp, fmt.Sprintf("ACK_%d", i)) {
			t.Fatalf("seed turn %d response = %q, want ACK_%d", i, resp, i)
		}
	}
	before := agent.ContextUsage()
	if before <= 0 {
		t.Fatalf("context usage before compact = %.2f, want positive", before)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 240*time.Second)
	resp, err := agent.Compact(ctx, nil)
	cancel()
	if err != nil {
		t.Fatalf("Compact response %q error: %v", resp, err)
	}
	after := agent.ContextUsage()
	if after <= 0 || after >= before {
		t.Fatalf("context usage after compact = %.2f, want lower than %.2f", after, before)
	}

	ctx, cancel = context.WithTimeout(context.Background(), 180*time.Second)
	resp, err = agent.Ask(ctx, "Reply exactly OK_AFTER_COMPACT.", nil)
	cancel()
	if err != nil {
		t.Fatalf("post-compact Ask: %v", err)
	}
	if !strings.Contains(resp, "OK_AFTER_COMPACT") {
		t.Fatalf("post-compact response = %q, want OK_AFTER_COMPACT", resp)
	}
}

func TestPreflightCheck(t *testing.T) {
	cli := kiroCLI(t)
	engine, err := acp.ParseKiroAgentEngine(os.Getenv("KIRO_AGENT_ENGINE"))
	if err != nil {
		t.Fatalf("KIRO_AGENT_ENGINE: %v", err)
	}
	if err := acp.PreflightCheckWithOptions(cli, acp.AgentOptions{
		KiroAgentEngine: engine,
		TrustAllTools:   true,
	}); err != nil {
		t.Fatalf("PreflightCheck(%s): %v", engine, err)
	}
}
