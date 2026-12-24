package acp

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// Gated omp ACP smoke test. Run with:
//
//	RUN_OMP_SMOKE=1 OMP_PATH=$(which omp) go test ./acp/ -run TestOmpSmoke -v
//
// Exercises the real ompProfile through StartAgent: handshake (configOptions
// parsing), a prompt turn (streaming + stopReason), and per-turn USD usage.
// Set OMP_SMOKE_MODEL to also exercise a known-safe model override.
func TestOmpSmoke(t *testing.T) {
	if !isTruthyEnv(os.Getenv("RUN_OMP_SMOKE")) {
		t.Skip("set RUN_OMP_SMOKE=1 (and OMP_PATH) to run")
	}
	omp := os.Getenv("OMP_PATH")
	if omp == "" {
		omp = "omp"
	}
	opts := AgentOptions{
		Dialect:       DialectOmp,
		TrustAllTools: true,
		SessionDir:    os.Getenv("OMP_SESSION_DIR"),
	}
	agent, err := StartAgent("omp-smoke", omp, os.TempDir(), "", opts)
	if err != nil {
		t.Fatalf("StartAgent(omp): %v", err)
	}
	defer agent.Stop()
	if agent.ProtocolVersion() != ProtocolVersionV1 {
		t.Fatalf("omp protocol version = %d, want v1", agent.ProtocolVersion())
	}

	// configOptions parsed into models/modes.
	if len(agent.AvailableModels()) == 0 {
		t.Errorf("omp: expected configOptions models to populate AvailableModels")
	}
	if len(agent.AvailableModes()) == 0 {
		t.Errorf("omp: expected configOptions modes to populate AvailableModes")
	}
	t.Logf("omp version=%s currentModel=%s modes=%d models=%d",
		agent.AgentVersion(), agent.CurrentModelID(), len(agent.AvailableModes()), len(agent.AvailableModels()))
	for _, capability := range []struct {
		name      string
		supported bool
	}{
		{name: "list", supported: agent.SupportsListSessions()},
		{name: "resume", supported: agent.SupportsResumeSession()},
		{name: "close", supported: agent.SupportsCloseSession()},
		{name: "fork", supported: agent.SupportsForkSession()},
	} {
		if !capability.supported {
			t.Errorf("omp: expected advertised session capability %q", capability.name)
		}
	}
	if current, levels, ok := agent.ThinkingLevels(); !ok || len(levels) == 0 {
		t.Errorf("omp: expected thought_level config option, got current=%q levels=%+v supported=%v", current, levels, ok)
	} else if target := alternateThinkingLevel(levels, current); target != "" {
		if err := agent.SetThinkingLevel(target); err != nil {
			t.Fatalf("omp SetThinkingLevel(%s): %v", target, err)
		}
		if got, _, _ := agent.ThinkingLevels(); got != target {
			t.Fatalf("omp current thinking level after switch = %q, want %q", got, target)
		}
		if current != "" && current != target {
			if err := agent.SetThinkingLevel(current); err != nil {
				t.Fatalf("omp restore thinking level %s: %v", current, err)
			}
		}
	} else {
		t.Log("omp thinking switch skipped; fewer than two available levels")
	}
	if targetMode := alternateMode(agent.AvailableModes(), agent.CurrentModeID()); targetMode != "" {
		originalMode := agent.CurrentModeID()
		if err := agent.SetMode(targetMode); err != nil {
			t.Fatalf("omp SetMode(%s): %v", targetMode, err)
		}
		if got := agent.CurrentModeID(); got != targetMode {
			t.Fatalf("omp current mode after SetMode = %q, want %q", got, targetMode)
		}
		t.Logf("omp mode switch currentMode=%s", agent.CurrentModeID())
		if originalMode != "" && originalMode != targetMode {
			if err := agent.SetMode(originalMode); err != nil {
				t.Fatalf("omp SetMode restore %s: %v", originalMode, err)
			}
		}
	} else {
		t.Log("omp mode switch skipped; fewer than two available modes")
	}

	if wanted := strings.TrimSpace(os.Getenv("OMP_SMOKE_MODEL")); wanted != "" {
		if wanted == agent.CurrentModelID() {
			t.Logf("omp model override skipped; currentModel already %s", wanted)
		} else {
			agent.Stop()
			agent, err = StartAgent("omp-smoke", omp, os.TempDir(), wanted, opts)
			if err != nil {
				t.Fatalf("StartAgent(omp, model=%s): %v", wanted, err)
			}
			defer agent.Stop()
			if got := agent.CurrentModelID(); got != wanted {
				t.Fatalf("omp current model after StartAgent model override = %q, want %q", got, wanted)
			}
			t.Logf("omp model override currentModel=%s", agent.CurrentModelID())
		}
	} else {
		t.Log("omp model override skipped; set OMP_SMOKE_MODEL to a known-safe model id")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	resp, err := agent.Ask(ctx, "Reply with exactly: OK_OMP", nil)
	if err != nil {
		t.Fatalf("omp Ask: %v", err)
	}
	if !strings.Contains(resp, "OK_OMP") {
		t.Errorf("omp response missing OK_OMP: %.120q", resp)
	}
	if sr := agent.StopReason(); sr == "" {
		t.Errorf("omp: expected a stopReason after prompt")
	} else {
		t.Logf("omp stopReason=%s", sr)
	}
	// Per-turn USD usage from usage_update.
	m := agent.TurnMetrics()
	t.Logf("omp turn metrics: ctx=%.2f%% metering=%+v", m.ContextUsage, m.MeteringUsage)
	hasUSD := false
	for _, item := range m.MeteringUsage {
		if strings.EqualFold(item.Unit, "USD") && item.Value > 0 {
			hasUSD = true
		}
	}
	if !hasUSD {
		t.Logf("omp: no USD metering captured this turn (may be 0 if cached); ctx=%.2f", m.ContextUsage)
	}
}

func alternateMode(modes []ModeEntry, current string) string {
	for _, mode := range modes {
		if mode.ID != "" && mode.ID != current {
			return mode.ID
		}
	}
	return ""
}

func alternateThinkingLevel(levels []SessionConfigSelectOption, current string) string {
	for _, level := range levels {
		if level.Value != "" && level.Value != current {
			return level.Value
		}
	}
	return ""
}

func isTruthyEnv(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}
