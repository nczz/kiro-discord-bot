package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

type lockedBuffer struct {
	mu sync.Mutex
	bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Buffer.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Buffer.String()
}

func TestKiroProfileLaunchArgsIncludesFlags(t *testing.T) {
	args := kiroProfile().launchArgs("claude-sonnet-4.6", AgentOptions{TrustAllTools: true, Agent: "confident"})
	want := []string{"acp", "--agent-engine", "v2", "--trust-all-tools", "--model", "claude-sonnet-4.6", "--agent", "confident"}
	if !equalStringSlices(args, want) {
		t.Fatalf("kiro launchArgs = %v, want %v", args, want)
	}
}

func TestKiroV3ProfileUsesSessionInputsWithoutV2Flags(t *testing.T) {
	profile := kiroV3Profile()
	args := profile.launchArgs("claude-sonnet", AgentOptions{
		Agent:         "vibe",
		TrustAllTools: true,
		TrustTools:    "read",
	})
	want := []string{"acp", "--agent-engine", "v3", "--auth-method", "cli"}
	if !equalStringSlices(args, want) {
		t.Fatalf("Kiro V3 launchArgs = %v, want %v", args, want)
	}

	params := sessionParams("/workspace", "", nil)
	profile.prepareNewSession(params, "claude-sonnet", AgentOptions{Agent: "vibe"})
	raw, err := json.Marshal(params["_meta"])
	if err != nil {
		t.Fatalf("marshal session meta: %v", err)
	}
	if string(raw) != `{"kiro":{"modeId":"vibe","modelId":"claude-sonnet"}}` {
		t.Fatalf("session meta = %s", raw)
	}
}

func TestParseKiroAgentEngine(t *testing.T) {
	if got, err := ParseKiroAgentEngine(""); err != nil || got != KiroAgentEngineV2 {
		t.Fatalf("empty engine = %q, %v", got, err)
	}
	if got, err := ParseKiroAgentEngine(" V3 "); err != nil || got != KiroAgentEngineV3 {
		t.Fatalf("v3 engine = %q, %v", got, err)
	}
	if _, err := ParseKiroAgentEngine("auto"); err == nil {
		t.Fatal("unknown Kiro agent engine should fail")
	}
}

func TestKiroProfileLaunchArgsPinsV2WithoutLegacyFlags(t *testing.T) {
	args := kiroProfile().launchArgs("", AgentOptions{})
	want := []string{"acp", "--agent-engine", "v2"}
	if !equalStringSlices(args, want) {
		t.Fatalf("kiro launchArgs = %v, want %v", args, want)
	}
}

func TestKiroCancelUsesNotification(t *testing.T) {
	var out lockedBuffer
	tr := NewTransport(strings.NewReader(""), &out, 0)
	a := &Agent{SessionID: "sid-1", transport: tr, profile: kiroProfile()}

	a.activeProfile().cancel(a)

	deadline := time.Now().Add(time.Second)
	for !strings.Contains(out.String(), `"method":"session/cancel"`) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	got := out.String()
	if !strings.Contains(got, `"method":"session/cancel"`) {
		t.Fatalf("cancel notification not written: %s", got)
	}
	if strings.Contains(got, `"id"`) {
		t.Fatalf("cancel must be a notification without id: %s", got)
	}
}

func TestOmpProfileLaunchArgsUsesOnlyOmpRuntimeFlags(t *testing.T) {
	// omp acp does not take Kiro-style trust/model/agent flags; model is
	// selected through session/set_config_option after the handshake.
	args := ompProfile().launchArgs("openai-codex/gpt-5.5", AgentOptions{TrustAllTools: true, Agent: "x", TrustTools: "y"})
	if len(args) != 1 || args[0] != "acp" {
		t.Fatalf("omp launchArgs must be exactly [acp], got %v", args)
	}

	args = ompProfile().launchArgs("", AgentOptions{SessionDir: "/tmp/omp-sessions"})
	want := []string{"--session-dir", "/tmp/omp-sessions", "acp"}
	if !equalStringSlices(args, want) {
		t.Fatalf("omp launchArgs = %v, want %v", args, want)
	}
}

func TestProfileForSelectsDialectAndKiroHarness(t *testing.T) {
	v2, err := profileFor(DialectKiro, KiroAgentEngineV2)
	if err != nil {
		t.Fatalf("Kiro V2 profile: %v", err)
	}
	v3, err := profileFor(DialectKiro, KiroAgentEngineV3)
	if err != nil {
		t.Fatalf("Kiro V3 profile: %v", err)
	}
	omp, err := profileFor(DialectOmp, "")
	if err != nil {
		t.Fatalf("OMP profile: %v", err)
	}
	if len(v2.launchArgs("m", AgentOptions{TrustAllTools: true})) <= len(omp.launchArgs("m", AgentOptions{})) {
		t.Fatal("Kiro V2 profile should include explicit V2 launch inputs")
	}
	if got := v3.launchArgs("", AgentOptions{}); len(got) != 5 || got[2] != "v3" || got[4] != "cli" {
		t.Fatalf("Kiro V3 args = %v", got)
	}
}

func TestKiroProfileSetModeUsesSessionSetMode(t *testing.T) {
	req := captureSetModeRequest(t, kiroProfile(), "plan")

	if req.Method != MethodSetMode {
		t.Fatalf("kiro SetMode method = %q, want %q", req.Method, MethodSetMode)
	}
	if req.Params["sessionId"] != "sid-1" || req.Params["modeId"] != "plan" {
		t.Fatalf("kiro SetMode params = %#v", req.Params)
	}
	if _, ok := req.Params["configId"]; ok {
		t.Fatalf("kiro SetMode must not use configId params: %#v", req.Params)
	}
}

func TestOmpProfileSetModeUsesConfigOption(t *testing.T) {
	req := captureSetModeRequest(t, ompProfile(), "plan")

	if req.Method != MethodSetConfigOption {
		t.Fatalf("omp SetMode method = %q, want %q", req.Method, MethodSetConfigOption)
	}
	if req.Params["sessionId"] != "sid-1" || req.Params["configId"] != "mode" || req.Params["value"] != "plan" {
		t.Fatalf("omp SetMode params = %#v", req.Params)
	}
	if _, ok := req.Params["modeId"]; ok {
		t.Fatalf("omp SetMode must not send Kiro modeId param: %#v", req.Params)
	}
}

func TestSetModeDoesNotUpdateCurrentModeOnRPCError(t *testing.T) {
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()
	out := newRequestBuffer()
	tr := NewTransport(pr, out, 0)
	go func() { _ = tr.ReadLoop() }()

	a := &Agent{
		SessionID: "sid-1",
		transport: tr,
		profile:   kiroProfile(),
		sessResult: &SessionNewResult{Modes: &ModeState{
			CurrentModeID:  "default",
			AvailableModes: []ModeEntry{{ID: "default"}, {ID: "plan"}},
		}},
	}
	done := make(chan error, 1)
	go func() { done <- a.SetMode("plan") }()
	waitForWrittenRequest(t, out)
	if _, err := pw.Write([]byte(`{"jsonrpc":"2.0","id":1,"error":{"code":-32601,"message":"Method not found"}}` + "\n")); err != nil {
		t.Fatalf("write rpc error: %v", err)
	}

	err := waitSetModeResult(t, done)
	if err == nil {
		t.Fatal("SetMode should return RPC error")
	}
	if got := a.CurrentModeID(); got != "default" {
		t.Fatalf("current mode updated on failure: got %q", got)
	}
}

type capturedRPCRequest struct {
	Method string                 `json:"method"`
	Params map[string]interface{} `json:"params"`
}

func captureSetModeRequest(t *testing.T, profile dialectProfile, modeID string) capturedRPCRequest {
	t.Helper()
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()
	out := newRequestBuffer()
	tr := NewTransport(pr, out, 0)
	go func() { _ = tr.ReadLoop() }()

	a := &Agent{
		SessionID: "sid-1",
		transport: tr,
		profile:   profile,
		sessResult: &SessionNewResult{Modes: &ModeState{
			CurrentModeID:  "default",
			AvailableModes: []ModeEntry{{ID: "default"}, {ID: modeID}},
		}},
	}
	done := make(chan error, 1)
	go func() { done <- a.SetMode(modeID) }()
	waitForWrittenRequest(t, out)
	if _, err := pw.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}` + "\n")); err != nil {
		t.Fatalf("write rpc response: %v", err)
	}
	if err := waitSetModeResult(t, done); err != nil {
		t.Fatalf("SetMode: %v", err)
	}
	if got := a.CurrentModeID(); got != modeID {
		t.Fatalf("current mode = %q, want %q", got, modeID)
	}

	var req capturedRPCRequest
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &req); err != nil {
		t.Fatalf("request json %q: %v", string(out.Bytes()), err)
	}
	return req
}

func TestSetConfigOptionSupportsBooleanAndRefreshesState(t *testing.T) {
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()
	out := newRequestBuffer()
	tr := NewTransport(pr, out, 0)
	go func() { _ = tr.ReadLoop() }()

	a := &Agent{
		SessionID: "sid-1",
		transport: tr,
		sessResult: &SessionNewResult{ConfigOptions: []SessionConfigOption{{
			ID: "thinking", Name: "Thinking", Type: "boolean", CurrentValue: false,
		}}},
	}
	done := make(chan error, 1)
	go func() { done <- a.SetConfigOption("thinking", true) }()
	waitForWrittenRequest(t, out)

	var req capturedRPCRequest
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &req); err != nil {
		t.Fatalf("request json %q: %v", string(out.Bytes()), err)
	}
	if req.Method != MethodSetConfigOption || req.Params["type"] != "boolean" || req.Params["value"] != true {
		t.Fatalf("unexpected config request: %+v", req)
	}

	if _, err := pw.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"configOptions":[{"id":"thinking","name":"Thinking","type":"boolean","currentValue":true}]}}` + "\n")); err != nil {
		t.Fatalf("write rpc response: %v", err)
	}
	if err := waitSetModeResult(t, done); err != nil {
		t.Fatalf("SetConfigOption: %v", err)
	}
	options := a.ConfigOptions()
	if len(options) != 1 || options[0].CurrentValue != true {
		t.Fatalf("config options = %+v", options)
	}
}

func TestSetThinkingLevelUsesAdvertisedCategoryAndValidatesChoices(t *testing.T) {
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()
	out := newRequestBuffer()
	tr := NewTransport(pr, out, 0)
	go func() { _ = tr.ReadLoop() }()

	a := &Agent{
		SessionID: "sid-thinking",
		transport: tr,
		sessResult: &SessionNewResult{ConfigOptions: []SessionConfigOption{{
			ID:           "reasoning_effort",
			Name:         "Thinking",
			Category:     "thought_level",
			Type:         "select",
			CurrentValue: "low",
			Options:      json.RawMessage(`[{"value":"low","name":"Low"},{"value":"high","name":"High"}]`),
		}}},
	}
	if current, levels, ok := a.ThinkingLevels(); !ok || current != "low" || len(levels) != 2 {
		t.Fatalf("ThinkingLevels = %q, %+v, %v", current, levels, ok)
	}
	unsupported := &Agent{sessResult: &SessionNewResult{ConfigOptions: []SessionConfigOption{{
		ID: "thinking", Category: "thought_level", Type: "select",
	}}}}
	if _, _, ok := unsupported.ThinkingLevels(); ok {
		t.Fatal("empty thinking choices must fail closed")
	}
	if err := unsupported.SetThinkingLevel("high"); !errors.Is(err, ErrThinkingLevelUnavailable) {
		t.Fatalf("empty thinking choices error = %v, want ErrThinkingLevelUnavailable", err)
	}
	if err := a.SetThinkingLevel("invalid"); err == nil {
		t.Fatal("SetThinkingLevel should reject an unadvertised choice")
	}

	done := make(chan error, 1)
	go func() { done <- a.SetThinkingLevel("high") }()
	waitForWrittenRequest(t, out)
	var req capturedRPCRequest
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &req); err != nil {
		t.Fatalf("request json %q: %v", string(out.Bytes()), err)
	}
	if req.Method != MethodSetConfigOption || req.Params["configId"] != "reasoning_effort" || req.Params["value"] != "high" {
		t.Fatalf("unexpected thinking request: %+v", req)
	}
	if _, err := pw.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"configOptions":[{"id":"reasoning_effort","name":"Thinking","category":"thought_level","type":"select","currentValue":"high","options":[{"value":"low","name":"Low"},{"value":"high","name":"High"}]}]}}` + "\n")); err != nil {
		t.Fatalf("write rpc response: %v", err)
	}
	if err := waitSetModeResult(t, done); err != nil {
		t.Fatalf("SetThinkingLevel: %v", err)
	}
	if current, _, _ := a.ThinkingLevels(); current != "high" {
		t.Fatalf("current thinking level = %q, want high", current)
	}
}

func TestQuerySessionOptionsUsesCapabilityGatedStandardMethod(t *testing.T) {
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()
	out := newRequestBuffer()
	tr := NewTransport(pr, out, 0)
	go func() { _ = tr.ReadLoop() }()

	a := &Agent{
		transport: tr,
		profile:   ompProfile(),
		initResult: &InitializeResult{AgentCapabilities: &AgentCapabilities{
			SessionCapabilities: map[string]interface{}{"options": map[string]interface{}{}},
		}},
	}
	done := make(chan struct {
		result *SessionNewResult
		err    error
	}, 1)
	go func() {
		result, err := a.QuerySessionOptions("/tmp/project", "")
		done <- struct {
			result *SessionNewResult
			err    error
		}{result: result, err: err}
	}()
	waitForWrittenRequest(t, out)
	var req capturedRPCRequest
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &req); err != nil {
		t.Fatalf("request json: %v", err)
	}
	if req.Method != MethodSessionOptions || req.Params["cwd"] != "/tmp/project" {
		t.Fatalf("session options request = %+v", req)
	}
	if _, err := pw.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"configOptions":[{"id":"runtime-model","category":"model","type":"select","currentValue":"model-a","options":[{"value":"model-a","name":"A"}]}]}}` + "\n")); err != nil {
		t.Fatalf("write rpc response: %v", err)
	}
	select {
	case got := <-done:
		if got.err != nil {
			t.Fatalf("QuerySessionOptions: %v", got.err)
		}
		if got.result == nil || got.result.Models == nil || got.result.Models.CurrentModelID != "model-a" {
			t.Fatalf("session options result = %+v", got.result)
		}
	case <-time.After(time.Second):
		t.Fatal("QuerySessionOptions did not finish")
	}
}

func TestSetSessionTitleUsesNormalizedResponse(t *testing.T) {
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()
	out := newRequestBuffer()
	tr := NewTransport(pr, out, 0)
	go func() { _ = tr.ReadLoop() }()

	a := &Agent{
		SessionID: "sid-title",
		transport: tr,
		initResult: &InitializeResult{AgentCapabilities: &AgentCapabilities{
			SessionCapabilities: map[string]interface{}{"title": map[string]interface{}{}},
		}},
	}
	done := make(chan struct {
		title string
		err   error
	}, 1)
	go func() {
		title, err := a.SetSessionTitle("sid-title", "  New title  ")
		done <- struct {
			title string
			err   error
		}{title: title, err: err}
	}()
	waitForWrittenRequest(t, out)
	var req capturedRPCRequest
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &req); err != nil {
		t.Fatalf("request json: %v", err)
	}
	if req.Method != MethodSetSessionTitle || req.Params["sessionId"] != "sid-title" {
		t.Fatalf("set title request = %+v", req)
	}
	if _, err := pw.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"title":"New title"}}` + "\n")); err != nil {
		t.Fatalf("write rpc response: %v", err)
	}
	select {
	case got := <-done:
		if got.err != nil || got.title != "New title" {
			t.Fatalf("SetSessionTitle = %q, %v", got.title, got.err)
		}
		if a.SessionTitle() != "New title" {
			t.Fatalf("cached title = %q", a.SessionTitle())
		}
	case <-time.After(time.Second):
		t.Fatal("SetSessionTitle did not finish")
	}
}

func TestDeleteSessionTreatsResourceNotFoundAsSuccess(t *testing.T) {
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()
	out := newRequestBuffer()
	tr := NewTransport(pr, out, 0)
	go func() { _ = tr.ReadLoop() }()

	a := &Agent{
		transport: tr,
		initResult: &InitializeResult{AgentCapabilities: &AgentCapabilities{
			SessionCapabilities: map[string]interface{}{"delete": map[string]interface{}{}},
		}},
	}
	done := make(chan error, 1)
	go func() { done <- a.DeleteSession("sid-deleted") }()
	waitForWrittenRequest(t, out)
	var req capturedRPCRequest
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &req); err != nil {
		t.Fatalf("request json: %v", err)
	}
	if req.Method != MethodDeleteSession || req.Params["sessionId"] != "sid-deleted" {
		t.Fatalf("delete request = %+v", req)
	}
	if _, err := pw.Write([]byte(`{"jsonrpc":"2.0","id":1,"error":{"code":-32002,"message":"Resource not found"}}` + "\n")); err != nil {
		t.Fatalf("write rpc response: %v", err)
	}
	if err := waitSetModeResult(t, done); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
}

func TestKiroV3CompactRequiresAdvertisedExtensionAndWaitsForMetrics(t *testing.T) {
	unsupported := &Agent{profile: kiroV3Profile()}
	if _, err := unsupported.Compact(context.Background(), nil); !errors.Is(err, ErrKiroExtensionNotAdvertised) {
		t.Fatalf("unsupported Compact error = %v", err)
	}

	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()
	out := newRequestBuffer()
	tr := NewTransport(pr, out, 0)
	go func() { _ = tr.ReadLoop() }()

	a := &Agent{
		SessionID: "sid-v3",
		transport: tr,
		profile:   kiroV3Profile(),
		initResult: &InitializeResult{AgentCapabilities: &AgentCapabilities{
			Meta: &AgentCapabilitiesMeta{Kiro: &KiroAgentCapabilities{
				ExtensionMethods: []string{MethodKiroCompact},
			}},
		}},
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := a.Compact(ctx, nil)
		done <- err
	}()
	waitForWrittenRequest(t, out)

	var req capturedRPCRequest
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &req); err != nil {
		t.Fatalf("request json: %v", err)
	}
	if req.Method != MethodKiroCompact || req.Params["sessionId"] != "sid-v3" {
		t.Fatalf("compact request = %+v", req)
	}
	if _, err := pw.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"success":true}}` + "\n")); err != nil {
		t.Fatalf("write rpc response: %v", err)
	}
	a.handleNotification(NotifUpdate, json.RawMessage(`{"update":{"sessionUpdate":"session_info_update","_meta":{"kiro":{"kind":"summarization_started","summarization":{"status":"running"}}}}}`))
	a.handleNotification(NotifUpdate, json.RawMessage(`{"update":{"sessionUpdate":"session_info_update","_meta":{"kiro":{"kind":"summarization_completed","summarization":{"status":"success"}}}}}`))
	a.handleNotification(NotifUpdate, json.RawMessage(`{"update":{"sessionUpdate":"session_info_update","_meta":{"kiro":{"kind":"context_usage","usagePercentage":17.5}}}}`))

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Compact: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Compact did not finish")
	}
	if got := a.ContextUsage(); got != 17.5 {
		t.Fatalf("context usage = %v, want 17.5", got)
	}
}

func TestSetConfigOptionRejectsInvalidValue(t *testing.T) {
	a := &Agent{}
	if err := a.SetConfigOption("thinking", 3); err == nil {
		t.Fatal("SetConfigOption should reject non-string/non-boolean values")
	}
	if err := a.SetConfigOption("", "high"); err == nil {
		t.Fatal("SetConfigOption should reject an empty id")
	}
}

func waitSetModeResult(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for SetMode")
		return nil
	}
}

type requestBuffer struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	written chan struct{}
	once    sync.Once
}

func newRequestBuffer() *requestBuffer {
	return &requestBuffer{written: make(chan struct{})}
}

func (b *requestBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	n, err := b.buf.Write(p)
	b.mu.Unlock()
	b.once.Do(func() { close(b.written) })
	return n, err
}

func (b *requestBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]byte(nil), b.buf.Bytes()...)
}

func waitForWrittenRequest(t *testing.T, out *requestBuffer) {
	t.Helper()
	select {
	case <-out.written:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for RPC request")
	}
}

func TestParseOmpSessionMapsConfigOptions(t *testing.T) {
	raw := json.RawMessage(`{
		"sessionId":"sid-1",
		"configOptions":[
			{"id":"mode","category":"mode","type":"select","currentValue":"default",
			 "options":[{"value":"default","name":"Default","description":"d"},{"value":"plan","name":"Plan","description":"p"}]},
			{"id":"model","category":"model","type":"select","currentValue":"openai-codex/gpt-5.5",
			 "options":[{"value":"openai-codex/gpt-5","name":"GPT-5","description":"g5"},{"value":"openai-codex/gpt-5.5","name":"GPT-5.5","description":"g55"}]}
		]
	}`)
	r := parseSessionResult(raw)
	if r.SessionID != "sid-1" {
		t.Fatalf("sessionId = %q", r.SessionID)
	}
	if r.Models == nil || r.Models.CurrentModelID != "openai-codex/gpt-5.5" || len(r.Models.AvailableModels) != 2 {
		t.Fatalf("models not mapped: %+v", r.Models)
	}
	if r.Models.AvailableModels[0].ModelID != "openai-codex/gpt-5" || r.Models.AvailableModels[0].Name != "GPT-5" {
		t.Fatalf("model entry not mapped: %+v", r.Models.AvailableModels[0])
	}
	if r.Modes == nil || r.Modes.CurrentModeID != "default" || len(r.Modes.AvailableModes) != 2 {
		t.Fatalf("modes not mapped: %+v", r.Modes)
	}
	if r.Modes.AvailableModes[1].ID != "plan" {
		t.Fatalf("mode entry not mapped: %+v", r.Modes.AvailableModes[1])
	}
}

func TestParseOmpSessionMapsGroupedConfigOptions(t *testing.T) {
	raw := json.RawMessage(`{
		"sessionId":"sid-2",
		"configOptions":[
			{"id":"model","category":"model","type":"select","currentValue":"openai-codex/gpt-5.5",
			 "options":[
				{"name":"OpenAI","options":[{"value":"openai-codex/gpt-5","name":"GPT-5","description":"g5"}]},
				{"name":"Hugging Face","options":[{"value":"huggingface/deepseek-ai/DeepSeek-R1","name":"DeepSeek-R1","description":"ds"}]}
			 ]}
		]
	}`)
	r := parseSessionResult(raw)
	if r.Models == nil || len(r.Models.AvailableModels) != 2 {
		t.Fatalf("grouped models not mapped: %+v", r.Models)
	}
	if r.Models.AvailableModels[1].ModelID != "huggingface/deepseek-ai/DeepSeek-R1" {
		t.Fatalf("grouped model entry not mapped: %+v", r.Models.AvailableModels[1])
	}
}

func TestParseOmpSessionMalformed(t *testing.T) {
	r := parseSessionResult(json.RawMessage(`not json`))
	if r == nil || r.SessionID != "" || r.Models != nil || r.Modes != nil {
		t.Fatalf("malformed payload should yield empty result, got %+v", r)
	}
}

// usage_update arrives via method "session/update" with update.sessionUpdate="usage_update".
func usageUpdate(size, used, cost float64) json.RawMessage {
	b, _ := json.Marshal(map[string]any{
		"sessionId": "sid",
		"update": map[string]any{
			"sessionUpdate": "usage_update",
			"size":          size,
			"used":          used,
			"cost":          map[string]any{"amount": cost, "currency": "USD"},
		},
	})
	return b
}

func TestOmpUsageUpdateDeltaCostAndContext(t *testing.T) {
	a := &Agent{}
	// Turn 1 baseline = 0; cumulative cost 0.114 → per-turn delta 0.114; ctx = 22670/272000*100.
	a.turnBaselineCost = a.cumulativeCost // = 0
	a.handleNotification(NotifUpdate, usageUpdate(272000, 22670, 0.114))
	m := a.TurnMetrics()
	if len(m.MeteringUsage) != 1 || m.MeteringUsage[0].Unit != "USD" {
		t.Fatalf("turn1 metering not set: %+v", m.MeteringUsage)
	}
	if !approx(m.MeteringUsage[0].Value, 0.114) {
		t.Fatalf("turn1 delta = %v, want 0.114", m.MeteringUsage[0].Value)
	}
	if !approx(m.ContextUsage, 22670.0/272000.0*100) {
		t.Fatalf("turn1 ctx = %v", m.ContextUsage)
	}
	if !approx(a.cumulativeCost, 0.114) {
		t.Fatalf("cumulative = %v", a.cumulativeCost)
	}

	// Turn 2: snapshot baseline (as Ask/AskAsyncMulti would), cumulative 0.127 → delta 0.013.
	a.turnMetrics = TurnMetrics{}
	a.turnBaselineCost = a.cumulativeCost // = 0.114
	a.handleNotification(NotifUpdate, usageUpdate(272000, 22690, 0.127))
	m = a.TurnMetrics()
	if len(m.MeteringUsage) != 1 || !approx(m.MeteringUsage[0].Value, 0.013) {
		t.Fatalf("turn2 delta = %+v, want ~0.013", m.MeteringUsage)
	}
}

func TestOmpUsageUpdateCompactionResetGuard(t *testing.T) {
	a := &Agent{cumulativeCost: 0.5, turnBaselineCost: 0.5}
	// cumulative drops below baseline (reset) → delta clamped to 0, no metering entry.
	a.handleNotification(NotifUpdate, usageUpdate(272000, 100, 0.02))
	m := a.TurnMetrics()
	if len(m.MeteringUsage) != 0 {
		t.Fatalf("reset should yield no metering entry, got %+v", m.MeteringUsage)
	}
}

func approx(a, b float64) bool {
	d := a - b
	if d < 0 {
		d = -d
	}
	return d < 1e-9
}
func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}
func join(ss []string) string {
	out := ""
	for i, s := range ss {
		if i > 0 {
			out += " "
		}
		out += s
	}
	return out
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
