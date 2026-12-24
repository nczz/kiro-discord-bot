package acp

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

type notifyingWriter chan struct{}

func (w notifyingWriter) Write(p []byte) (int, error) {
	select {
	case w <- struct{}{}:
	default:
	}
	return len(p), nil
}

func TestPermissionTrustToolsDoesNotGrantBlanketApproval(t *testing.T) {
	params := json.RawMessage(`{
		"options":[
			{"optionId":"allow","kind":"allow_once"},
			{"optionId":"reject","kind":"reject_once"}
		]
	}`)
	result := permissionRequestResult(AgentOptions{TrustTools: "read,grep"}, params)
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("marshal permission result: %v", err)
	}
	if !strings.Contains(string(raw), `"optionId":"reject"`) {
		t.Fatalf("TRUST_TOOLS-only request must be denied: %s", raw)
	}
}

func TestAgentProcessExitUnblocksPendingRequest(t *testing.T) {
	wrote := make(notifyingWriter, 1)
	transport := NewTransport(strings.NewReader(""), wrote, 0)
	a := &Agent{
		Name:      "test",
		transport: transport,
		state:     "idle",
		exited:    make(chan struct{}),
	}

	result := make(chan error, 1)
	a.AskAsync("hello", AsyncCallbacks{
		OnComplete: func(_ string, err error) {
			result <- err
		},
	})
	select {
	case <-wrote:
	case <-time.After(time.Second):
		t.Fatal("pending request was not written")
	}

	a.handleProcessExit(errors.New("exit status 1"))

	select {
	case err := <-result:
		if !errors.Is(err, ErrAgentProcessExited) {
			t.Fatalf("pending request error = %v, want ErrAgentProcessExited", err)
		}
	case <-time.After(time.Second):
		t.Fatal("process exit did not unblock pending request")
	}
	select {
	case <-a.exited:
	default:
		t.Fatal("process exit channel was not closed")
	}
	a.mu.Lock()
	state := a.state
	a.mu.Unlock()
	if state != "stopped" {
		t.Fatalf("agent state = %q, want stopped", state)
	}
}

func TestAgentAbortRunsUnexpectedExitCallback(t *testing.T) {
	cmd := exec.Command("sh", "-c", "sleep 30")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	a := &Agent{
		Name:   "abort-test",
		cmd:    cmd,
		state:  "working",
		exited: make(chan struct{}),
	}
	exited := make(chan struct{})
	a.onExit = func() { close(exited) }
	go func() {
		a.handleProcessExit(cmd.Wait())
	}()

	a.Abort()

	select {
	case <-exited:
	case <-time.After(time.Second):
		t.Fatal("Abort did not run unexpected-exit callback")
	}
	if got := a.State(); got != "stopped" {
		t.Fatalf("agent state = %q, want stopped", got)
	}
}

func TestInstallSessionResultPreservesNewerNotifications(t *testing.T) {
	a := &Agent{sessResult: &SessionNewResult{
		Modes: &ModeState{CurrentModeID: "code"},
		AvailableCommands: []AvailableCommand{{
			Name: "compact", Description: "Compact context",
		}},
	}}
	a.installSessionResult(SessionNewResult{
		SessionID: "sid-1",
		Modes: &ModeState{
			CurrentModeID:  "ask",
			AvailableModes: []ModeEntry{{ID: "ask"}, {ID: "code"}},
		},
	})

	if a.SessionID != "sid-1" {
		t.Fatalf("session id = %q, want sid-1", a.SessionID)
	}
	if got := a.CurrentModeID(); got != "code" {
		t.Fatalf("current mode = %q, want code", got)
	}
	if modes := a.AvailableModes(); len(modes) != 2 {
		t.Fatalf("available modes = %+v", modes)
	}
	if commands := a.AvailableCommands(); len(commands) != 1 || commands[0].Name != "compact" {
		t.Fatalf("available commands = %+v", commands)
	}
}

func TestAgentAppliesKiroV3SessionInfo(t *testing.T) {
	a := &Agent{}
	a.handleNotification(NotifUpdate, json.RawMessage(`{
		"update":{
			"sessionUpdate":"session_info_update",
			"_meta":{"kiro":{"kind":"context_usage","usagePercentage":42.5}}
		}
	}`))
	a.handleNotification(NotifUpdate, json.RawMessage(`{
		"update":{
			"sessionUpdate":"session_info_update",
			"_meta":{"kiro":{
				"kind":"turn_completion",
				"elapsedTime":7300,
				"promptTurnSummaries":[{"unit":"credit","usage":0.1767}]
			}}
		}
	}`))

	metrics := a.TurnMetrics()
	if metrics.ContextUsage != 42.5 || metrics.TurnDurationMs != 7300 {
		t.Fatalf("turn metrics = %+v", metrics)
	}
	if len(metrics.MeteringUsage) != 1 || metrics.MeteringUsage[0].Unit != "credit" || metrics.MeteringUsage[0].Value != 0.1767 {
		t.Fatalf("metering usage = %+v", metrics.MeteringUsage)
	}
}

func TestAgentAppliesDynamicSessionState(t *testing.T) {
	a := &Agent{sessResult: &SessionNewResult{}}
	a.handleNotification(NotifUpdate, json.RawMessage(`{
		"update":{
			"sessionUpdate":"config_option_update",
			"configOptions":[
				{"id":"model","name":"Model","category":"model","type":"select","currentValue":"model-b",
				 "options":[{"value":"model-a","name":"A"},{"value":"model-b","name":"B"}]},
				{"id":"mode","name":"Mode","type":"select","currentValue":"ask",
				 "options":[{"value":"ask","name":"Ask"},{"value":"code","name":"Code"}]},
				{"id":"thinking","name":"Thinking","category":"thought_level","type":"select","currentValue":"high",
				 "options":[{"value":"low","name":"Low"},{"value":"high","name":"High"}]}
			]
		}
	}`))

	if got := a.CurrentModelID(); got != "model-b" {
		t.Fatalf("current model = %q, want model-b", got)
	}
	if models := a.AvailableModels(); len(models) != 2 || models[0].ModelID != "model-a" {
		t.Fatalf("available models = %+v", models)
	}
	if got := a.CurrentModeID(); got != "ask" {
		t.Fatalf("current mode = %q, want ask", got)
	}
	if options := a.ConfigOptions(); len(options) != 3 || options[2].ID != "thinking" {
		t.Fatalf("config options = %+v", options)
	}

	a.handleNotification(NotifUpdate, json.RawMessage(`{
		"update":{"sessionUpdate":"current_mode_update","currentModeId":"code"}
	}`))
	if got := a.CurrentModeID(); got != "code" {
		t.Fatalf("current mode after update = %q, want code", got)
	}

	a.handleNotification(NotifUpdate, json.RawMessage(`{
		"update":{
			"sessionUpdate":"available_commands_update",
			"availableCommands":[
				{"name":"plan","description":"Create a plan","input":{"hint":"goal"}},
				{"name":"compact","description":"Compact context"}
			]
		}
	}`))
	commands := a.AvailableCommands()
	if len(commands) != 2 || commands[0].Name != "plan" || commands[0].Input == nil || commands[0].Input.Hint != "goal" {
		t.Fatalf("available commands = %+v", commands)
	}
	commands[0].Input.Hint = "mutated"
	if got := a.AvailableCommands()[0].Input.Hint; got != "goal" {
		t.Fatalf("available commands snapshot leaked mutation: %q", got)
	}
}

func TestAgentModelAndModeHelpers(t *testing.T) {
	a := &Agent{sessResult: &SessionNewResult{
		Models: &ModelState{
			CurrentModelID:  "auto",
			AvailableModels: []ModelEntry{{ModelID: "auto"}, {ModelID: "claude-sonnet-4.6"}},
		},
		Modes: &ModeState{
			CurrentModeID:  "confident",
			AvailableModes: []ModeEntry{{ID: "confident"}, {ID: "kiro_default"}},
		},
	}}

	if !a.HasModel("auto") || a.HasModel("missing") {
		t.Fatalf("model helper mismatch")
	}
	if !a.HasMode("kiro_default") || a.HasMode("default") {
		t.Fatalf("mode helper mismatch")
	}

	a.setCurrentModelID("claude-sonnet-4.6")
	if got := a.CurrentModelID(); got != "claude-sonnet-4.6" {
		t.Fatalf("current model = %q", got)
	}
	a.setCurrentModeID("kiro_default")
	if got := a.CurrentModeID(); got != "kiro_default" {
		t.Fatalf("current mode = %q", got)
	}
}

func TestAgentSessionCapabilityHelpersAcceptObjectShape(t *testing.T) {
	a := &Agent{initResult: &InitializeResult{AgentCapabilities: &AgentCapabilities{
		SessionCapabilities: map[string]interface{}{
			"resume":  map[string]interface{}{},
			"close":   true,
			"fork":    map[string]interface{}{},
			"options": map[string]interface{}{},
			"delete":  map[string]interface{}{},
			"title":   map[string]interface{}{},
			"list":    nil,
		},
	}}}
	if !a.SupportsResumeSession() {
		t.Fatal("resume object capability should be supported")
	}
	if !a.SupportsCloseSession() {
		t.Fatal("close boolean capability should be supported")
	}
	if !a.SupportsForkSession() {
		t.Fatal("fork object capability should be supported")
	}
	if !a.SupportsSessionOptions() || !a.SupportsDeleteSession() || !a.SupportsSessionTitle() {
		t.Fatal("stable lifecycle object capabilities should be supported")
	}
	if a.SupportsListSessions() {
		t.Fatal("nil list capability should not be supported")
	}
}

func TestProtocolVersionParsingAndNegotiation(t *testing.T) {
	tests := []struct {
		name          string
		raw           string
		want          ProtocolVersion
		wantDecodeErr bool
		wantReject    bool
	}{
		{name: "integer v1", raw: `1`, want: ProtocolVersionV1},
		{name: "legacy string v1", raw: `"1"`, want: ProtocolVersionV1},
		{name: "future integer", raw: `2`, want: 2, wantReject: true},
		{name: "future string", raw: `"2"`, want: 2, wantReject: true},
		{name: "missing", raw: ``, wantReject: true},
		{name: "fractional", raw: `1.0`, wantDecodeErr: true},
		{name: "named", raw: `"v1"`, wantDecodeErr: true},
		{name: "noncanonical string", raw: `"01"`, wantDecodeErr: true},
		{name: "null", raw: `null`, wantDecodeErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			payload := `{}`
			if tc.raw != "" {
				payload = `{"protocolVersion":` + tc.raw + `}`
			}
			var result InitializeResult
			err := json.Unmarshal([]byte(payload), &result)
			if tc.wantDecodeErr {
				if err == nil {
					t.Fatal("expected protocol version decode error")
				}
				return
			}
			if err != nil {
				t.Fatalf("decode initialize result: %v", err)
			}
			if result.ProtocolVersion != tc.want {
				t.Fatalf("protocol version = %d, want %d", result.ProtocolVersion, tc.want)
			}
			err = validateNegotiatedProtocolVersion(result.ProtocolVersion)
			if tc.wantReject {
				if !errors.Is(err, ErrUnsupportedProtocolVersion) {
					t.Fatalf("negotiation error = %v", err)
				}
			} else if err != nil {
				t.Fatalf("negotiation rejected supported version: %v", err)
			}
		})
	}
}

func TestInitializeParamsAdvertisesHandledBooleanConfigOptions(t *testing.T) {
	raw, err := json.Marshal(initializeParams(AgentOptions{BotVersion: "test"}))
	if err != nil {
		t.Fatalf("marshal initialize params: %v", err)
	}
	var params struct {
		ProtocolVersion    ProtocolVersion `json:"protocolVersion"`
		ClientCapabilities struct {
			Session struct {
				ConfigOptions struct {
					Boolean map[string]interface{} `json:"boolean"`
				} `json:"configOptions"`
			} `json:"session"`
		} `json:"clientCapabilities"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		t.Fatalf("unmarshal initialize params: %v", err)
	}
	if params.ProtocolVersion != ProtocolVersionV1 {
		t.Fatalf("initialize protocol version = %d", params.ProtocolVersion)
	}
	if params.ClientCapabilities.Session.ConfigOptions.Boolean == nil {
		t.Fatal("boolean config option support was not advertised")
	}
}

func TestInitialSelectConfigOptionUsesCategoryAndAdvertisedValue(t *testing.T) {
	options := []SessionConfigOption{{
		ID:           "runtime-model",
		Category:     "model",
		Type:         "select",
		CurrentValue: "model-a",
		Options:      json.RawMessage(`[{"value":"model-a","name":"A"},{"value":"model-b","name":"B"}]`),
	}}
	got, err := initialSelectConfigOption(options, "model", "model-b")
	if err != nil {
		t.Fatalf("initialSelectConfigOption: %v", err)
	}
	if got.ConfigID != "runtime-model" || got.Value != "model-b" {
		t.Fatalf("initial option = %+v", got)
	}
	if _, err := initialSelectConfigOption(options, "model", "missing"); err == nil {
		t.Fatal("unadvertised initial model should fail")
	}
	if err := verifyInitialConfigOption(options, got); err == nil {
		t.Fatal("ignored initial model should fail")
	}
	options[0].CurrentValue = "model-b"
	if err := verifyInitialConfigOption(options, got); err != nil {
		t.Fatalf("applied initial model: %v", err)
	}
	if err := verifyInitialConfigOption(nil, got); err == nil {
		t.Fatal("omitted initial model result should fail")
	}
}

func TestOptionalSessionMethodsFailBeforeTransportWhenCapabilityIsAbsent(t *testing.T) {
	a := &Agent{SessionID: "sid-test"}
	if _, err := a.QuerySessionOptions("/tmp/project", ""); !errors.Is(err, ErrSessionCapabilityUnavailable) {
		t.Fatalf("QuerySessionOptions error = %v", err)
	}
	a.initResult = &InitializeResult{AgentCapabilities: &AgentCapabilities{
		SessionCapabilities: map[string]interface{}{"options": map[string]interface{}{}},
	}}
	if _, err := a.QuerySessionOptions("/tmp/project", "sid-test"); !errors.Is(err, ErrSessionCapabilityUnavailable) {
		t.Fatalf("QuerySessionOptions existing-session error = %v", err)
	}
	a.initResult = nil
	if _, err := a.SetSessionTitle("sid-test", "Title"); !errors.Is(err, ErrSessionCapabilityUnavailable) {
		t.Fatalf("SetSessionTitle error = %v", err)
	}
	if err := a.DeleteSession("sid-test"); !errors.Is(err, ErrSessionCapabilityUnavailable) {
		t.Fatalf("DeleteSession error = %v", err)
	}
	if err := a.CloseSession(); !errors.Is(err, ErrSessionCapabilityUnavailable) {
		t.Fatalf("CloseSession error = %v", err)
	}
	if _, _, err := a.ListSessions(""); !errors.Is(err, ErrSessionCapabilityUnavailable) {
		t.Fatalf("ListSessions error = %v", err)
	}
}

func TestAgentAppliesStandardSessionInfoUpdateAndClearsNulls(t *testing.T) {
	a := &Agent{}
	a.handleNotification(NotifUpdate, json.RawMessage(`{
		"update":{"sessionUpdate":"session_info_update","title":"Investigate timeout","updatedAt":"2026-12-24T12:00:00Z"}
	}`))
	if got := a.SessionTitle(); got != "Investigate timeout" {
		t.Fatalf("session title = %q", got)
	}
	if got := a.SessionUpdatedAt(); got != "2026-12-24T12:00:00Z" {
		t.Fatalf("session updatedAt = %q", got)
	}
	a.applyStandardSessionInfo(json.RawMessage(" \nnull\t"), json.RawMessage("null"))
	if a.SessionTitle() != "" || a.SessionUpdatedAt() != "" {
		t.Fatalf("null session metadata was not cleared: %q %q", a.SessionTitle(), a.SessionUpdatedAt())
	}
}

func TestSessionParamsIncludesMCPServers(t *testing.T) {
	params := sessionParams("/tmp/project", "session-1", []MCPServerConfig{{
		Name:    "generic-tools",
		Command: "/bin/echo",
		Args:    []string{"ok"},
		Env:     map[string]string{"KIRO_HOME": "/tmp/kiro"},
	}})
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	var got struct {
		CWD        string `json:"cwd"`
		SessionID  string `json:"sessionId"`
		MCPServers []struct {
			Name string `json:"name"`
			Env  []struct {
				Name  string `json:"name"`
				Value string `json:"value"`
			} `json:"env"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal params: %v", err)
	}
	if got.CWD != "/tmp/project" || got.SessionID != "session-1" {
		t.Fatalf("unexpected session params: %+v", got)
	}
	if len(got.MCPServers) != 1 || got.MCPServers[0].Name != "generic-tools" || len(got.MCPServers[0].Env) != 1 || got.MCPServers[0].Env[0].Name != "KIRO_HOME" || got.MCPServers[0].Env[0].Value != "/tmp/kiro" {
		t.Fatalf("mcp server not preserved: %+v", got.MCPServers)
	}
}

func TestMCPServerConfigMarshalJSONURLType(t *testing.T) {
	cfg := MCPServerConfig{Name: "meta-ads", URL: "http://127.0.0.1:18900"}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got map[string]string
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got["name"] != "meta-ads" || got["url"] != "http://127.0.0.1:18900" {
		t.Fatalf("unexpected json: %s", raw)
	}
	if _, hasCommand := got["command"]; hasCommand {
		t.Fatalf("URL type should not emit command field: %s", raw)
	}
}

func TestSessionParamsSerializesEmptyMCPServersArray(t *testing.T) {
	params := sessionParams("/tmp/project", "", nil)
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(raw), `"mcpServers":null`) {
		t.Fatalf("mcpServers must be an empty array, got %s", raw)
	}
	var got struct {
		MCPServers []json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.MCPServers == nil || len(got.MCPServers) != 0 {
		t.Fatalf("expected empty mcpServers array, got %#v from %s", got.MCPServers, raw)
	}
}

func TestParsePromptStopReason(t *testing.T) {
	tests := []struct {
		name string
		raw  json.RawMessage
		want string
	}{
		{name: "empty", raw: nil, want: ""},
		{name: "normal", raw: json.RawMessage(`{"stopReason":"end_turn"}`), want: StopEndTurn},
		{name: "abnormal", raw: json.RawMessage(`{"stopReason":"max_tokens"}`), want: StopMaxTokens},
		{name: "trim", raw: json.RawMessage(`{"stopReason":" refusal "}`), want: StopRefusal},
		{name: "missing", raw: json.RawMessage(`{"sessionId":"s1"}`), want: ""},
		{name: "malformed", raw: json.RawMessage(`not json`), want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := parsePromptStopReason(tt.raw); got != tt.want {
				t.Fatalf("parsePromptStopReason() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestParseCompactionStatusType(t *testing.T) {
	tests := []struct {
		name string
		raw  json.RawMessage
		want string
	}{
		{name: "started", raw: json.RawMessage(`{"status":{"type":"started"}}`), want: "started"},
		{name: "completed", raw: json.RawMessage(`{"status":{"type":" completed "}}`), want: "completed"},
		{name: "missing", raw: json.RawMessage(`{"status":{}}`), want: ""},
		{name: "malformed", raw: json.RawMessage(`not json`), want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := parseCompactionStatusType(tt.raw); got != tt.want {
				t.Fatalf("parseCompactionStatusType() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestWaitForAsyncCompactionRequiresCompletionAndMetadata(t *testing.T) {
	a := &Agent{}
	snap := a.compactionSnapshot()
	go func() {
		time.Sleep(10 * time.Millisecond)
		a.handleNotification(NotifCompactionStatus, json.RawMessage(`{"status":{"type":"started"}}`))
		time.Sleep(10 * time.Millisecond)
		a.handleNotification(NotifCompactionStatus, json.RawMessage(`{"status":{"type":"completed"}}`))
		time.Sleep(10 * time.Millisecond)
		a.handleNotification(NotifMetadata, json.RawMessage(`{"contextUsagePercentage":8.5}`))
	}()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := a.waitForAsyncCompaction(ctx, snap); err != nil {
		t.Fatalf("waitForAsyncCompaction() error: %v", err)
	}
	if got := a.ContextUsage(); got != 8.5 {
		t.Fatalf("context usage = %v, want 8.5", got)
	}
}

func TestWaitForAsyncCompactionIgnoresMetadataBeforeCompletion(t *testing.T) {
	a := &Agent{}
	snap := a.compactionSnapshot()
	a.handleNotification(NotifMetadata, json.RawMessage(`{"contextUsagePercentage":12.0}`))
	a.handleNotification(NotifCompactionStatus, json.RawMessage(`{"status":{"type":"completed"}}`))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	err := a.waitForAsyncCompaction(ctx, snap)
	if !errors.Is(err, ErrCompactionMissingMetrics) {
		t.Fatalf("waitForAsyncCompaction() error = %v, want missing metrics", err)
	}
}

func TestWaitForAsyncCompactionErrorsWithoutMetadata(t *testing.T) {
	a := &Agent{}
	snap := a.compactionSnapshot()
	a.handleNotification(NotifCompactionStatus, json.RawMessage(`{"status":{"type":"completed"}}`))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	err := a.waitForAsyncCompaction(ctx, snap)
	if !errors.Is(err, ErrCompactionMissingMetrics) {
		t.Fatalf("waitForAsyncCompaction() error = %v, want missing metrics", err)
	}
}

func TestRecordStopReasonAccessor(t *testing.T) {
	a := &Agent{}
	if a.StopReason() != "" {
		t.Fatalf("initial stop reason should be empty, got %q", a.StopReason())
	}
	a.recordStopReason(json.RawMessage(`{"stopReason":"max_tokens"}`))
	if a.StopReason() != StopMaxTokens {
		t.Fatalf("stop reason = %q, want %q", a.StopReason(), StopMaxTokens)
	}
	a.lastStopReason = ""
	if a.StopReason() != "" {
		t.Fatalf("reset stop reason should be empty, got %q", a.StopReason())
	}
}

func TestParseSubagentStateEmpty(t *testing.T) {
	// Verified shape from kiro-cli 2.10.0: empty arrays.
	state := parseSubagentState(json.RawMessage(`{"subagents":[],"pendingStages":[]}`))
	if state.HasActivity() {
		t.Fatalf("empty payload should report no activity: %+v", state)
	}
	if len(state.Subagents) != 0 || len(state.PendingStages) != 0 {
		t.Fatalf("expected empty entries, got %+v", state)
	}
}

func TestParseSubagentStatePopulatedBestEffort(t *testing.T) {
	// Element fields are unverified; the parser extracts best-effort from common
	// key names and tolerates missing fields.
	payload := json.RawMessage(`{
		"subagents":[
			{"name":"research-a","status":"running","description":"summarize goroutines"},
			{"title":"research-b"}
		],
		"pendingStages":[{"name":"combine"}]
	}`)
	state := parseSubagentState(payload)
	if !state.HasActivity() {
		t.Fatal("populated payload should report activity")
	}
	if len(state.Subagents) != 2 || len(state.PendingStages) != 1 {
		t.Fatalf("unexpected counts: %+v", state)
	}
	if state.Subagents[0].Name != "research-a" || state.Subagents[0].Status != "running" {
		t.Fatalf("entry 0 not parsed: %+v", state.Subagents[0])
	}
	// "title" should fall back into Name.
	if state.Subagents[1].Name != "research-b" {
		t.Fatalf("title fallback failed: %+v", state.Subagents[1])
	}
}

func TestParseSubagentStateMalformed(t *testing.T) {
	// Must not panic or report activity on garbage.
	state := parseSubagentState(json.RawMessage(`not json`))
	if state.HasActivity() {
		t.Fatal("malformed payload should report no activity")
	}
}

func TestParsePlanStateEmpty(t *testing.T) {
	state := parsePlanState(json.RawMessage(`{}`))
	if state.HasEntries() {
		t.Fatalf("empty payload should report no entries: %+v", state)
	}
}

func TestParsePlanStateWrapped(t *testing.T) {
	payload := json.RawMessage(`{
		"update": {
			"sessionUpdate": "plan",
			"entries": [
				{"text": "Research API", "done": true, "active": false},
				{"text": "Implement handler", "done": false, "active": true},
				{"text": "Write tests", "done": false, "active": false}
			]
		}
	}`)
	state := parsePlanState(payload)
	if !state.HasEntries() {
		t.Fatal("populated payload should report entries")
	}
	if len(state.Entries) != 3 {
		t.Fatalf("expected 3 entries, got %d", len(state.Entries))
	}
	if state.Entries[0].Text != "Research API" || !state.Entries[0].Done {
		t.Fatalf("entry 0 not parsed: %+v", state.Entries[0])
	}
	if state.Entries[1].Text != "Implement handler" || !state.Entries[1].Active {
		t.Fatalf("entry 1 not parsed: %+v", state.Entries[1])
	}
	if state.Entries[2].Text != "Write tests" || state.Entries[2].Done || state.Entries[2].Active {
		t.Fatalf("entry 2 not parsed: %+v", state.Entries[2])
	}
}

func TestParsePlanStateFlatEntries(t *testing.T) {
	payload := json.RawMessage(`{
		"entries": [
			{"text": "Step A", "done": false, "active": false},
			{"text": "Step B", "done": true, "active": false}
		]
	}`)
	state := parsePlanState(payload)
	if !state.HasEntries() {
		t.Fatal("flat payload should report entries")
	}
	if len(state.Entries) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(state.Entries))
	}
}

func TestParsePlanStateMalformed(t *testing.T) {
	state := parsePlanState(json.RawMessage(`not json`))
	if state.HasEntries() {
		t.Fatal("malformed payload should report no entries")
	}
}

func TestParsePlanStateSkipsEmptyText(t *testing.T) {
	payload := json.RawMessage(`{
		"update": {
			"entries": [
				{"text": "Valid step", "done": false, "active": false},
				{"text": "", "done": false, "active": false}
			]
		}
	}`)
	state := parsePlanState(payload)
	if len(state.Entries) != 1 {
		t.Fatalf("expected 1 non-empty entry, got %d", len(state.Entries))
	}
}

func TestParsePlanStateOmpContentStatusFormat(t *testing.T) {
	// OMP sends {content, status, priority} instead of {text, done, active}
	payload := json.RawMessage(`{
		"update": {
			"sessionUpdate": "plan",
			"entries": [
				{"content": "Fix auth token", "status": "completed", "priority": "medium"},
				{"content": "Add unit tests", "status": "in_progress", "priority": "medium"},
				{"content": "Update docs", "status": "pending", "priority": "medium"}
			]
		}
	}`)
	state := parsePlanState(payload)
	if !state.HasEntries() {
		t.Fatal("OMP payload should report entries")
	}
	if len(state.Entries) != 3 {
		t.Fatalf("expected 3 entries, got %d", len(state.Entries))
	}
	if state.Entries[0].Text != "Fix auth token" || !state.Entries[0].Done {
		t.Fatalf("entry 0: expected done=true, got %+v", state.Entries[0])
	}
	if state.Entries[1].Text != "Add unit tests" || !state.Entries[1].Active {
		t.Fatalf("entry 1: expected active=true, got %+v", state.Entries[1])
	}
	if state.Entries[2].Text != "Update docs" || state.Entries[2].Done || state.Entries[2].Active {
		t.Fatalf("entry 2: expected pending (done=false, active=false), got %+v", state.Entries[2])
	}
}

func TestAgentThoughtChunkPreservesMessageIdentity(t *testing.T) {
	a := &Agent{}
	var got ThoughtChunk
	a.OnThoughtFunc(func(chunk ThoughtChunk) {
		got = chunk
	})

	a.handleNotification(NotifUpdate, json.RawMessage(`{
		"update": {
			"sessionUpdate": "agent_thought_chunk",
			"messageId": "thought-1",
			"content": {"type": "text", "text": "actual con"}
		}
	}`))

	if got.Text != "actual con" || got.MessageID != "thought-1" {
		t.Fatalf("thought chunk = %+v, want text and message identity", got)
	}
}
