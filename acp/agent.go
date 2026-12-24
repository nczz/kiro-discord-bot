package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ErrAgentProcessExited reports that the ACP child process ended before a
// pending protocol request completed.
var ErrAgentProcessExited = errors.New("agent process exited")

// ErrThinkingLevelUnavailable reports that the active ACP session did not
// advertise a selectable thought-level config option.
var ErrThinkingLevelUnavailable = errors.New("thinking level is not available")

// ErrSessionCapabilityUnavailable reports an optional ACP method that the
// connected agent did not advertise.
var ErrSessionCapabilityUnavailable = errors.New("ACP session capability is not available")

type kiroSessionInfo struct {
	Kind            string  `json:"kind"`
	UsagePercentage float64 `json:"usagePercentage"`
	ContextUsage    struct {
		UsagePercentage float64 `json:"usagePercentage"`
	} `json:"contextUsage"`
	PromptTurnSummaries []struct {
		Unit  string  `json:"unit"`
		Usage float64 `json:"usage"`
	} `json:"promptTurnSummaries"`
	ElapsedTime   int64 `json:"elapsedTime"`
	Summarization struct {
		Status string `json:"status"`
	} `json:"summarization"`
}

// Agent wraps an ACP child process.
type Agent struct {
	Name      string
	SessionID string

	cmd       *exec.Cmd
	transport *Transport
	state     string // starting, idle, working, stopped
	startedAt time.Time

	mu           sync.Mutex
	currentText  strings.Builder
	onChunk      func(string)
	onToolUse    func(bool)          // legacy: called with true on tool_use start, false on end
	onToolCall   func(ToolCallEvent) // called on tool_call notification
	onToolResult func(ToolCallEvent) // called on tool_call_update notification
	onThought    func(ThoughtChunk)  // called on agent_thought_chunk
	onSubagent   func(SubagentState) // called on _kiro.dev/subagent/list_update
	onPlan       func(PlanState)     // called on plan/todo sessionUpdate
	onExit       func()              // called when child process exits unexpectedly

	contextUsage     float64     // latest context usage percentage from metadata
	turnMetrics      TurnMetrics // per-turn metrics from latest metadata
	lastStopReason   string      // stopReason from the most recent prompt result
	sessionTitle     string      // latest standard session_info_update title
	sessionUpdatedAt string      // latest standard session_info_update timestamp

	notificationSeq                 uint64 // increments on metadata/compaction status notifications
	lastContextMetadataNotification uint64
	compactionStartedSeq            uint64 // increments on _kiro.dev/compaction/status started
	compactionCompletedSeq          uint64 // increments on _kiro.dev/compaction/status completed
	lastCompactionCompletedNotif    uint64
	compactionFailedSeq             uint64 // increments on terminal non-completed compaction status
	lastCompactionFailState         string
	cumulativeCost                  float64 // omp: latest cumulative session cost (USD) from usage_update
	turnBaselineCost                float64 // omp: cumulative cost snapshot at the start of the current turn

	initResult    *InitializeResult
	sessResult    *SessionNewResult
	sessionLoaded bool
	sessionReuse  string         // "", "options", "load", "resume", or "new"
	dialect       Dialect        // which ACP backend this agent drives
	profile       dialectProfile // dialect-specific behavior; set in StartAgent
	stopOnce      sync.Once
	abortOnce     sync.Once
	exited        chan struct{} // closed when child process exits
	stderrBuf     *ringBuffer   // captures recent stderr from the agent process
	mcpReady      map[string]struct{}
}

// AgentOptions configures how an agent is spawned.
type AgentOptions struct {
	MaxBuffer           int             // scanner buffer upper limit (bytes); 0 = 64 MiB
	Dialect             Dialect         // ACP backend dialect; zero value = DialectKiro
	Agent               string          // --agent flag; empty = kiro default
	TrustAllTools       bool            // --trust-all-tools; default true
	TrustTools          string          // Kiro V2 --trust-tools launch allowlist; never grants client-side approval
	KiroAgentEngine     KiroAgentEngine // Kiro ACP harness; zero value = v2
	InitialModel        string          // preflight-only initial model; normal starts use StartAgent model
	BotName             string          // clientInfo.name
	BotVersion          string          // clientInfo.version
	LoadSessionID       string          // if non-empty, use session/load instead of session/new
	QuerySessionOptions bool            // query session/options instead of creating a session when supported
	SessionDir          string          // optional agent session storage directory when supported by dialect
	Env                 []string
	MCPServers          []MCPServerConfig
}

// MCPServerConfig is passed to ACP session/new and session/load.
type MCPServerConfig struct {
	Name          string            `json:"name"`
	Command       string            `json:"command,omitempty"`
	Args          []string          `json:"args,omitempty"`
	Env           map[string]string `json:"env,omitempty"`
	URL           string            `json:"url,omitempty"`
	DisabledTools []string          `json:"disabledTools,omitempty"`
}

type mcpEnvVariable struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

func (c MCPServerConfig) MarshalJSON() ([]byte, error) {
	// URL-based MCP server (streamable HTTP transport).
	if c.URL != "" {
		return json.Marshal(struct {
			Name string `json:"name"`
			URL  string `json:"url"`
		}{Name: c.Name, URL: c.URL})
	}
	// Command-based MCP server (stdio transport).
	args := c.Args
	if args == nil {
		args = []string{}
	}
	env := make([]mcpEnvVariable, 0, len(c.Env))
	keys := make([]string, 0, len(c.Env))
	for k := range c.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		env = append(env, mcpEnvVariable{Name: k, Value: c.Env[k]})
	}
	return json.Marshal(struct {
		Name    string           `json:"name"`
		Command string           `json:"command"`
		Args    []string         `json:"args"`
		Env     []mcpEnvVariable `json:"env"`
	}{
		Name:    c.Name,
		Command: c.Command,
		Args:    args,
		Env:     env,
	})
}

// StartAgent spawns an ACP agent process, negotiates a supported protocol
// adapter, and performs session setup.
func StartAgent(name, binary, cwd, model string, opts AgentOptions) (*Agent, error) {
	prof, err := profileFor(opts.Dialect, opts.KiroAgentEngine)
	if err != nil {
		return nil, err
	}
	resolvedCLI, err := ResolveAgentBinary(binary, opts.Dialect)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(resolvedCLI); err != nil {
		return nil, fmt.Errorf("agent binary not found: %s", binary)
	}
	if _, err := os.Stat(cwd); err != nil {
		return nil, fmt.Errorf("working directory not found: %s", cwd)
	}

	args := prof.launchArgs(model, opts)

	cmd := exec.Command(resolvedCLI, args...)
	cmd.Dir = cwd
	cmd.Env = append(os.Environ(), opts.Env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}
	stderrRing := newRingBuffer(4096)
	cmd.Stderr = io.MultiWriter(os.Stderr, stderrRing)

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start: %w", err)
	}

	a := &Agent{
		Name:      name,
		cmd:       cmd,
		transport: NewTransport(stdout, stdin, opts.MaxBuffer),
		state:     "starting",
		startedAt: time.Now(),
		exited:    make(chan struct{}),
		stderrBuf: stderrRing,
		mcpReady:  make(map[string]struct{}),
		dialect:   opts.Dialect,
		profile:   prof,
	}

	a.transport.OnNotification = a.handleNotification
	a.transport.OnRequest = func(method string, params json.RawMessage) interface{} {
		if method != MethodRequestPermission {
			log.Printf("[agent:%s] rejecting unsupported client request method=%s", name, method)
			return RequestError{Code: -32601, Message: "Method not found"}
		}
		if opts.TrustAllTools {
			log.Printf("[agent:%s] approving server request method=%s", name, method)
		} else {
			log.Printf("[agent:%s] denying server request method=%s (TRUST_ALL_TOOLS=false)", name, method)
		}
		return permissionRequestResult(opts, params)
	}

	go func() {
		readErr := a.transport.ReadLoop()
		cause := a.transport.closeError()
		if errors.Is(cause, ErrTransportClosed) {
			if readErr != nil {
				log.Printf("[agent:%s] read loop: %v", name, readErr)
			} else {
				log.Printf("[agent:%s] read loop closed before process exit", name)
			}
			a.terminateAfterTransportFailure(cause)
		}
	}()

	// Watch for child exit and close the transport immediately so pending ACP
	// requests cannot remain blocked on a pipe that no longer has a process.
	go func() {
		a.handleProcessExit(a.cmd.Wait())
	}()

	// Handshake: initialize
	initRaw, err := a.transport.Send(MethodInitialize, initializeParams(opts))
	if err != nil {
		a.Kill()
		return nil, a.wrapHandshakeError("initialize", err)
	}
	var initResp InitializeResult
	if err := json.Unmarshal(initRaw, &initResp); err != nil {
		a.Kill()
		return nil, a.wrapHandshakeError("initialize response", err)
	}
	if err := validateNegotiatedProtocolVersion(initResp.ProtocolVersion); err != nil {
		a.Kill()
		return nil, a.wrapHandshakeError("initialize protocol", err)
	}
	a.initResult = &initResp

	version := "unknown"
	if initResp.AgentInfo != nil {
		version = initResp.AgentInfo.Version
	}
	log.Printf("[agent:%s] pid=%d protocol=%v agent=%s version=%s", name, cmd.Process.Pid, initResp.ProtocolVersion, a.Dialect(), version)

	if opts.QuerySessionOptions && a.SupportsSessionOptions() {
		optionsResult, optionsErr := a.QuerySessionOptions(cwd, "")
		if optionsErr != nil {
			a.Kill()
			return nil, a.wrapHandshakeError("session/options", optionsErr)
		}
		a.installSessionResult(*optionsResult)
		a.sessionReuse = "options"
		a.mu.Lock()
		if a.state != "stopped" {
			a.state = "idle"
		}
		a.mu.Unlock()
		log.Printf("[agent:%s] queried session options", name)
		return a, nil
	}

	// Handshake: session setup — try reuse if requested, fallback to session/new.
	var sessResp SessionNewResult
	var initialModel InitialSessionConfigOption
	sessionReused := false
	initialModelConfigured := false
	if opts.LoadSessionID != "" {
		if a.SupportsLoadSession() {
			loadRaw, loadErr := a.transport.Send(MethodLoadSession, sessionParams(cwd, opts.LoadSessionID, opts.MCPServers))
			if loadErr == nil {
				if r := prof.parseSession(loadRaw); r != nil {
					sessResp = *r
				}
				if sessResp.SessionID == "" {
					sessResp.SessionID = opts.LoadSessionID
				}
				sessionReused = true
				a.sessionLoaded = true
				a.sessionReuse = "load"
			} else {
				log.Printf("[agent:%s] session/load failed (%v)", name, loadErr)
			}
		}
		if !sessionReused && a.SupportsResumeSession() {
			resumeRaw, resumeErr := a.transport.Send(MethodResumeSession, sessionParams(cwd, opts.LoadSessionID, opts.MCPServers))
			if resumeErr == nil {
				if r := prof.parseSession(resumeRaw); r != nil {
					sessResp = *r
				}
				if sessResp.SessionID == "" {
					sessResp.SessionID = opts.LoadSessionID
				}
				sessionReused = true
				a.sessionLoaded = true
				a.sessionReuse = "resume"
			} else {
				log.Printf("[agent:%s] session/resume failed (%v)", name, resumeErr)
			}
		}
		if !sessionReused {
			log.Printf("[agent:%s] session reuse requested but unavailable, falling back to session/new", name)
		}
	}
	if opts.LoadSessionID == "" || !sessionReused {
		params := sessionParams(cwd, "", opts.MCPServers)
		if opts.Dialect == DialectOmp && strings.TrimSpace(model) != "" && a.SupportsSessionOptions() {
			optionsResult, optionsErr := a.QuerySessionOptions(cwd, "")
			if optionsErr != nil {
				a.Kill()
				return nil, a.wrapHandshakeError("session/options", optionsErr)
			}
			selectedModel, optionErr := initialSelectConfigOption(optionsResult.ConfigOptions, "model", model)
			if optionErr != nil {
				a.Kill()
				return nil, a.wrapHandshakeError("initial model", optionErr)
			}
			initialModel = selectedModel
			params["configOptions"] = []InitialSessionConfigOption{initialModel}
			initialModelConfigured = true
		}
		if prof.prepareNewSession != nil {
			prof.prepareNewSession(params, model, opts)
		}
		sessRaw, sessErr := a.transport.Send(MethodNewSession, params)
		if sessErr != nil {
			a.Kill()
			return nil, a.wrapHandshakeError("session/new", sessErr)
		}
		if r := prof.parseSession(sessRaw); r != nil {
			sessResp = *r
		}
		if initialModelConfigured {
			if verifyErr := verifyInitialConfigOption(sessResp.ConfigOptions, initialModel); verifyErr != nil {
				a.Kill()
				return nil, a.wrapHandshakeError("initial model result", verifyErr)
			}
		}
		a.sessionReuse = "new"
	}
	a.installSessionResult(sessResp)
	if opts.Dialect == DialectOmp && strings.TrimSpace(model) != "" && !initialModelConfigured {
		if err := prof.setModel(a, model); err != nil {
			a.Kill()
			return nil, a.wrapHandshakeError("session/set_config_option model", err)
		}
		a.setCurrentModelID(model)
	}
	a.mu.Lock()
	if a.state != "stopped" {
		a.state = "idle"
	}
	a.mu.Unlock()

	log.Printf("[agent:%s] session=%s", name, a.SessionID)
	return a, nil
}

func initializeParams(opts AgentOptions) map[string]interface{} {
	params := map[string]interface{}{
		"protocolVersion": ClientProtocolVersion,
		"clientCapabilities": map[string]interface{}{
			"fs":       map[string]interface{}{"readTextFile": false, "writeTextFile": false},
			"terminal": false,
			"session": map[string]interface{}{
				"configOptions": map[string]interface{}{
					"boolean": map[string]interface{}{},
				},
			},
		},
	}
	if opts.BotName == "" && opts.BotVersion == "" {
		return params
	}
	name := opts.BotName
	if name == "" {
		name = "kiro-discord-bot"
	}
	version := opts.BotVersion
	if version == "" {
		version = "unknown"
	}
	params["clientInfo"] = map[string]string{"name": name, "version": version}
	return params
}

func initialSelectConfigOption(options []SessionConfigOption, category, value string) (InitialSessionConfigOption, error) {
	value = strings.TrimSpace(value)
	for _, option := range options {
		optionCategory := option.Category
		if optionCategory == "" {
			optionCategory = option.ID
		}
		if optionCategory != category || option.Type != "select" {
			continue
		}
		for _, candidate := range option.SelectValues() {
			if candidate.Value == value {
				return InitialSessionConfigOption{ConfigID: option.ID, Value: value}, nil
			}
		}
		return InitialSessionConfigOption{}, fmt.Errorf("%s value %q is not advertised", category, value)
	}
	return InitialSessionConfigOption{}, fmt.Errorf("%w: %s config option", ErrSessionCapabilityUnavailable, category)
}

func verifyInitialConfigOption(options []SessionConfigOption, requested InitialSessionConfigOption) error {
	requestedValue, ok := requested.Value.(string)
	if !ok {
		return fmt.Errorf("unsupported initial config option value type %T", requested.Value)
	}
	for _, option := range options {
		if option.ID != requested.ConfigID {
			continue
		}
		currentValue, currentOK := option.CurrentValue.(string)
		if !currentOK || currentValue != requestedValue {
			return fmt.Errorf("agent kept %s=%v instead of requested %q", requested.ConfigID, option.CurrentValue, requestedValue)
		}
		return nil
	}
	return fmt.Errorf("agent omitted requested config option %q from setup response", requested.ConfigID)
}

func permissionRequestResult(opts AgentOptions, params json.RawMessage) interface{} {
	if opts.TrustAllTools {
		return ApproveRequestResult(params)
	}
	return DenyRequestResult(params)
}

func (a *Agent) handleProcessExit(waitErr error) {
	cause := error(ErrAgentProcessExited)
	if waitErr != nil {
		cause = fmt.Errorf("%w: %v", ErrAgentProcessExited, waitErr)
	}

	a.mu.Lock()
	wasRunning := a.state != "stopped"
	a.state = "stopped"
	transport := a.transport
	exited := a.exited
	cb := a.onExit
	a.mu.Unlock()

	if transport != nil {
		transport.closeWithError(cause)
	}
	if exited != nil {
		close(exited)
	}
	if wasRunning {
		log.Printf("[agent:%s] process exited unexpectedly", a.Name)
		if cb != nil {
			cb()
		}
	}
}

func (a *Agent) terminateAfterTransportFailure(cause error) {
	a.mu.Lock()
	if a.state == "stopped" || a.cmd == nil || a.cmd.Process == nil {
		a.mu.Unlock()
		return
	}
	pid := a.cmd.Process.Pid
	exited := a.exited
	a.mu.Unlock()

	log.Printf("[agent:%s] terminating pid=%d after transport failure: %v", a.Name, pid, cause)
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	go func() {
		select {
		case <-exited:
		case <-time.After(2 * time.Second):
			log.Printf("[agent:%s] force killing pid=%d after transport failure", a.Name, pid)
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	}()
}

func (a *Agent) awaitProcessExitAfterTransportError(err error) error {
	if err == nil || (!errors.Is(err, ErrTransportClosed) && !errors.Is(err, ErrAgentProcessExited)) {
		return err
	}
	a.mu.Lock()
	exited := a.exited
	a.mu.Unlock()
	if exited != nil {
		<-exited
	}
	if errors.Is(err, ErrAgentProcessExited) {
		return err
	}
	return fmt.Errorf("%w: %v", ErrAgentProcessExited, err)
}

func sessionParams(cwd, sessionID string, servers []MCPServerConfig) map[string]interface{} {
	if servers == nil {
		servers = []MCPServerConfig{}
	}
	params := map[string]interface{}{
		"cwd":        cwd,
		"mcpServers": servers,
	}
	if sessionID != "" {
		params["sessionId"] = sessionID
	}
	return params
}

func (a *Agent) wrapHandshakeError(stage string, err error) error {
	if stderr := a.RecentStderr(); stderr != "" {
		return fmt.Errorf("%s: %w | stderr: %s", stage, err, stderr)
	}
	return fmt.Errorf("%s: %w", stage, err)
}

// ResolveAgentBinary resolves an ACP agent backend binary. Kiro keeps the
// historical error text for user-facing compatibility; other engines use
// backend-neutral wording.
func ResolveAgentBinary(binary string, dialect Dialect) (string, error) {
	if dialect == DialectKiro {
		return ResolveKiroCLI(binary)
	}
	if binary == "" {
		binary = dialect.String()
	}
	if filepath.IsAbs(binary) || strings.Contains(binary, string(os.PathSeparator)) {
		if _, err := os.Stat(binary); err != nil {
			return "", fmt.Errorf("agent binary not found: %s", binary)
		}
		return binary, nil
	}
	resolved, err := exec.LookPath(binary)
	if err != nil {
		return "", fmt.Errorf("agent binary not found in PATH: %s", binary)
	}
	return resolved, nil
}

// ResolveKiroCLI resolves a kiro-cli path. Absolute or path-like values are
// validated directly; bare command names are resolved through PATH.
func ResolveKiroCLI(kiroCLI string) (string, error) {
	if kiroCLI == "" {
		kiroCLI = "kiro-cli"
	}
	if filepath.IsAbs(kiroCLI) || strings.Contains(kiroCLI, string(os.PathSeparator)) {
		if _, err := os.Stat(kiroCLI); err != nil {
			return "", fmt.Errorf("kiro-cli binary not found: %s", kiroCLI)
		}
		return kiroCLI, nil
	}
	resolved, err := exec.LookPath(kiroCLI)
	if err != nil {
		return "", fmt.Errorf("kiro-cli binary not found in PATH: %s", kiroCLI)
	}
	return resolved, nil
}

// parseSubagentState defensively parses a _kiro.dev/subagent/list_update payload.
// The verified shape from kiro-cli 2.10.0 is {"subagents":[...],"pendingStages":[...]}.
// Element fields are unverified (never observed populated), so they are extracted
// best-effort from common key names and may be empty.
func parseSubagentState(params json.RawMessage) SubagentState {
	var raw struct {
		Subagents     []map[string]interface{} `json:"subagents"`
		PendingStages []map[string]interface{} `json:"pendingStages"`
	}
	if json.Unmarshal(params, &raw) != nil {
		return SubagentState{}
	}
	return SubagentState{
		Subagents:     subagentEntries(raw.Subagents),
		PendingStages: subagentEntries(raw.PendingStages),
	}
}

func subagentEntries(items []map[string]interface{}) []SubagentEntry {
	if len(items) == 0 {
		return nil
	}
	out := make([]SubagentEntry, 0, len(items))
	for _, m := range items {
		out = append(out, SubagentEntry{
			Name:        firstString(m, "name", "title", "id"),
			Status:      firstString(m, "status", "state"),
			Description: firstString(m, "description", "task", "summary"),
		})
	}
	return out
}

// firstString returns the first key in keys whose value is a non-empty string.
func firstString(m map[string]interface{}, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// parsePlanState parses a plan/todo notification payload into PlanState.
// Supports two payload shapes:
//   - OMP: entries[].{content, status("pending"|"in_progress"|"completed"), priority}
//   - Generic: entries[].{text, done(bool), active(bool)}
//
// Both may appear inside an "update" wrapper or at top level.
func parsePlanState(params json.RawMessage) PlanState {
	type rawEntry struct {
		// OMP shape
		Content  string `json:"content"`
		Status   string `json:"status"`
		Priority string `json:"priority"`
		// Generic shape
		Text   string `json:"text"`
		Done   bool   `json:"done"`
		Active bool   `json:"active"`
	}
	convert := func(raw []rawEntry) PlanState {
		entries := make([]PlanEntry, 0, len(raw))
		for _, e := range raw {
			text := e.Text
			if text == "" {
				text = e.Content // OMP uses "content" instead of "text"
			}
			if text == "" {
				continue
			}
			done := e.Done
			active := e.Active
			// OMP uses status string instead of boolean flags
			if e.Status != "" {
				done = e.Status == "completed"
				active = e.Status == "in_progress"
			}
			entries = append(entries, PlanEntry{Text: text, Done: done, Active: active})
		}
		return PlanState{Entries: entries}
	}

	// Try wrapped shape: {"update":{"entries":[...]}}
	var wrapped struct {
		Update struct {
			Entries []rawEntry `json:"entries"`
		} `json:"update"`
	}
	if json.Unmarshal(params, &wrapped) == nil && len(wrapped.Update.Entries) > 0 {
		return convert(wrapped.Update.Entries)
	}
	// Fallback: top-level {"entries":[...]}
	var flat struct {
		Entries []rawEntry `json:"entries"`
	}
	if json.Unmarshal(params, &flat) == nil && len(flat.Entries) > 0 {
		return convert(flat.Entries)
	}
	return PlanState{}
}

func parsePromptStopReason(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var res struct {
		StopReason string `json:"stopReason"`
	}
	if json.Unmarshal(raw, &res) != nil {
		return ""
	}
	return strings.TrimSpace(res.StopReason)
}

func (a *Agent) recordStopReason(raw json.RawMessage) {
	if reason := parsePromptStopReason(raw); reason != "" {
		a.mu.Lock()
		a.lastStopReason = reason
		a.mu.Unlock()
	}
}

func (a *Agent) handleNotification(method string, params json.RawMessage) {
	// Handle metadata notifications (context usage, metering, duration)
	if method == NotifMetadata {
		var meta struct {
			ContextUsagePercentage float64        `json:"contextUsagePercentage"`
			MeteringUsage          []MeteringItem `json:"meteringUsage"`
			TurnDurationMs         int64          `json:"turnDurationMs"`
		}
		if json.Unmarshal(params, &meta) == nil {
			a.mu.Lock()
			if meta.ContextUsagePercentage > 0 {
				a.notificationSeq++
				a.lastContextMetadataNotification = a.notificationSeq
				a.contextUsage = meta.ContextUsagePercentage
			}
			if len(meta.MeteringUsage) > 0 {
				a.turnMetrics.MeteringUsage = meta.MeteringUsage
			}
			if meta.TurnDurationMs > 0 {
				a.turnMetrics.TurnDurationMs = meta.TurnDurationMs
			}
			a.turnMetrics.ContextUsage = a.contextUsage
			a.mu.Unlock()
		}
		return
	}

	if method == NotifCompactionStatus {
		statusType := parseCompactionStatusType(params)
		if statusType == "" {
			return
		}
		a.mu.Lock()
		a.notificationSeq++
		switch statusType {
		case "started":
			a.compactionStartedSeq++
		case "completed":
			a.compactionCompletedSeq++
			a.lastCompactionCompletedNotif = a.notificationSeq
		default:
			a.compactionFailedSeq++
			a.lastCompactionFailState = statusType
		}
		a.mu.Unlock()
		return
	}

	// Track MCP server initialization notifications
	if method == NotifMcpReady {
		var mcpNotif struct {
			ServerName string `json:"serverName"`
		}
		if json.Unmarshal(params, &mcpNotif) == nil && mcpNotif.ServerName != "" {
			a.mu.Lock()
			a.mcpReady[mcpNotif.ServerName] = struct{}{}
			a.mu.Unlock()
			log.Printf("[agent:%s] mcp server ready: %s", a.Name, mcpNotif.ServerName)
		}
		return
	}

	// Subagent / staging progress (kiro-cli 2.x). Only the top-level array shape
	// is verified; element fields are extracted defensively.
	if method == NotifSubagent {
		state := parseSubagentState(params)
		a.mu.Lock()
		cb := a.onSubagent
		a.mu.Unlock()
		if cb != nil && state.HasActivity() {
			cb(state)
		}
		return
	}

	if method != NotifUpdate && method != NotifUpdateKiro {
		return
	}
	var notif struct {
		Update struct {
			SessionUpdate string `json:"sessionUpdate"`
			MessageID     string `json:"messageId,omitempty"`
			Content       *struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content,omitempty"`
			ToolCallID        string                 `json:"toolCallId,omitempty"`
			Title             json.RawMessage        `json:"title,omitempty"`
			UpdatedAt         json.RawMessage        `json:"updatedAt,omitempty"`
			Kind              string                 `json:"kind,omitempty"`
			Status            string                 `json:"status,omitempty"`
			RawInput          map[string]interface{} `json:"rawInput,omitempty"`
			RawOutput         interface{}            `json:"rawOutput,omitempty"`
			Locations         []ToolCallLocation     `json:"locations,omitempty"`
			ConfigOptions     []SessionConfigOption  `json:"configOptions,omitempty"`
			CurrentModeID     string                 `json:"currentModeId,omitempty"`
			AvailableCommands []AvailableCommand     `json:"availableCommands,omitempty"`
			Meta              struct {
				Kiro kiroSessionInfo `json:"kiro"`
			} `json:"_meta,omitempty"`
		} `json:"update"`
	}
	if json.Unmarshal(params, &notif) != nil {
		return
	}

	switch notif.Update.SessionUpdate {
	case UpdateConfigOptions:
		a.replaceConfigOptions(notif.Update.ConfigOptions)
		return

	case UpdateCurrentMode:
		a.setCurrentModeID(notif.Update.CurrentModeID)
		return

	case UpdateAvailableCommands:
		a.mu.Lock()
		if a.sessResult == nil {
			a.sessResult = &SessionNewResult{}
		}
		a.sessResult.AvailableCommands = append(a.sessResult.AvailableCommands[:0], notif.Update.AvailableCommands...)
		a.mu.Unlock()
		return

	case UpdateSessionInfo:
		a.applyStandardSessionInfo(notif.Update.Title, notif.Update.UpdatedAt)
		a.applyKiroSessionInfo(notif.Update.Meta.Kiro)
		return

	case NotifUsageUpdate:
		// omp per-session usage: {size, used, cost:{amount,currency}}. Cost is
		// cumulative; per-turn cost = delta since the turn's baseline snapshot.
		var u struct {
			Update struct {
				Size float64 `json:"size"`
				Used float64 `json:"used"`
				Cost struct {
					Amount   float64 `json:"amount"`
					Currency string  `json:"currency"`
				} `json:"cost"`
			} `json:"update"`
		}
		if json.Unmarshal(params, &u) != nil {
			return
		}
		a.mu.Lock()
		a.cumulativeCost = u.Update.Cost.Amount
		delta := a.cumulativeCost - a.turnBaselineCost
		if delta < 0 {
			delta = 0 // cumulative reset (e.g. after compaction) → treat as 0 this turn
		}
		if u.Update.Size > 0 {
			a.contextUsage = u.Update.Used / u.Update.Size * 100
			a.turnMetrics.ContextUsage = a.contextUsage
		}
		currency := strings.TrimSpace(u.Update.Cost.Currency)
		if currency == "" {
			currency = "USD"
		}
		if delta > 0 {
			a.turnMetrics.MeteringUsage = []MeteringItem{{Value: delta, Unit: currency}}
		}
		a.mu.Unlock()
		return

	case UpdateAgentChunk:
		if notif.Update.Content == nil || notif.Update.Content.Text == "" {
			return
		}
		a.mu.Lock()
		a.currentText.WriteString(notif.Update.Content.Text)
		cb := a.onChunk
		a.mu.Unlock()
		if cb != nil {
			cb(notif.Update.Content.Text)
		}

	case UpdateAgentThought:
		if notif.Update.Content == nil || notif.Update.Content.Text == "" {
			return
		}
		a.mu.Lock()
		cb := a.onThought
		a.mu.Unlock()
		if cb != nil {
			cb(ThoughtChunk{Text: notif.Update.Content.Text, MessageID: notif.Update.MessageID})
		}

	case UpdateToolCall:
		evt := ToolCallEvent{
			ToolCallID: notif.Update.ToolCallID,
			Title:      rawJSONString(notif.Update.Title),
			Kind:       notif.Update.Kind,
			RawInput:   notif.Update.RawInput,
			Locations:  notif.Update.Locations,
		}
		a.mu.Lock()
		cb := a.onToolCall
		cbLegacy := a.onToolUse
		a.mu.Unlock()
		if cb != nil {
			cb(evt)
		}
		if cbLegacy != nil {
			cbLegacy(true)
		}

	case UpdateToolCallUpdate:
		rawOut := ""
		if notif.Update.RawOutput != nil {
			if b, err := json.Marshal(notif.Update.RawOutput); err == nil {
				rawOut = string(b)
			}
		}
		evt := ToolCallEvent{
			ToolCallID: notif.Update.ToolCallID,
			Title:      rawJSONString(notif.Update.Title),
			Kind:       notif.Update.Kind,
			Status:     notif.Update.Status,
			RawInput:   notif.Update.RawInput,
			RawOutput:  rawOut,
			Locations:  notif.Update.Locations,
		}
		a.mu.Lock()
		cb := a.onToolResult
		cbLegacy := a.onToolUse
		a.mu.Unlock()
		if cb != nil {
			cb(evt)
		}
		if cbLegacy != nil {
			cbLegacy(false)
		}

	case "tool_use_start":
		a.mu.Lock()
		cb := a.onToolUse
		a.mu.Unlock()
		if cb != nil {
			cb(true)
		}
	case "tool_use_end":
		a.mu.Lock()
		cb := a.onToolUse
		a.mu.Unlock()
		if cb != nil {
			cb(false)
		}

	case NotifPlan:
		state := parsePlanState(params)
		a.mu.Lock()
		cb := a.onPlan
		a.mu.Unlock()
		if cb != nil && state.HasEntries() {
			cb(state)
		}
	}
}

func rawJSONString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	return value
}

func nullableJSONString(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return "", true
	}
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return "", false
	}
	return value, true
}

func (a *Agent) applyStandardSessionInfo(titleRaw, updatedAtRaw json.RawMessage) {
	title, titleSet := nullableJSONString(titleRaw)
	updatedAt, updatedAtSet := nullableJSONString(updatedAtRaw)
	if !titleSet && !updatedAtSet {
		return
	}
	a.mu.Lock()
	if titleSet {
		a.sessionTitle = title
	}
	if updatedAtSet {
		a.sessionUpdatedAt = updatedAt
	}
	a.mu.Unlock()
}

func (a *Agent) applyKiroSessionInfo(info kiroSessionInfo) {
	kind := strings.ToLower(strings.TrimSpace(info.Kind))
	a.mu.Lock()
	defer a.mu.Unlock()

	switch kind {
	case "context_usage":
		usage := info.UsagePercentage
		if info.ContextUsage.UsagePercentage != 0 {
			usage = info.ContextUsage.UsagePercentage
		}
		a.notificationSeq++
		a.lastContextMetadataNotification = a.notificationSeq
		a.contextUsage = usage
		a.turnMetrics.ContextUsage = usage
	case "turn_completion":
		if len(info.PromptTurnSummaries) > 0 {
			a.turnMetrics.MeteringUsage = make([]MeteringItem, 0, len(info.PromptTurnSummaries))
			for _, summary := range info.PromptTurnSummaries {
				a.turnMetrics.MeteringUsage = append(a.turnMetrics.MeteringUsage, MeteringItem{
					Value: summary.Usage,
					Unit:  summary.Unit,
				})
			}
		}
		if info.ElapsedTime > 0 {
			a.turnMetrics.TurnDurationMs = info.ElapsedTime
		}
		a.turnMetrics.ContextUsage = a.contextUsage
	case "summarization_started":
		a.notificationSeq++
		a.compactionStartedSeq++
	case "summarization_completed":
		a.notificationSeq++
		a.compactionCompletedSeq++
		a.lastCompactionCompletedNotif = a.notificationSeq
	case "summarization_failed", "summarization_cancelled":
		a.notificationSeq++
		a.compactionFailedSeq++
		a.lastCompactionFailState = strings.TrimSpace(info.Summarization.Status)
		if a.lastCompactionFailState == "" {
			a.lastCompactionFailState = strings.TrimPrefix(kind, "summarization_")
		}
	}
}

// Pid returns the OS process ID.
func (a *Agent) Pid() int {
	if a.cmd.Process != nil {
		return a.cmd.Process.Pid
	}
	return 0
}

// RecentStderr returns the most recent stderr output from the agent process (up to 4 KB).
func (a *Agent) RecentStderr() string {
	if a.stderrBuf == nil {
		return ""
	}
	return strings.TrimSpace(a.stderrBuf.String())
}

// IsAlive returns true if the child process is still running.
func (a *Agent) IsAlive() bool {
	select {
	case <-a.exited:
		return false
	default:
		return true
	}
}

// OnExitFunc sets a callback invoked when the child process exits unexpectedly.
func (a *Agent) OnExitFunc(fn func()) {
	a.mu.Lock()
	a.onExit = fn
	a.mu.Unlock()
}

// OnToolUseFunc sets a callback invoked when tool use starts (true) or ends (false).
func (a *Agent) OnToolUseFunc(fn func(bool)) {
	a.mu.Lock()
	a.onToolUse = fn
	a.mu.Unlock()
}

// OnToolCallFunc sets a callback invoked on tool_call notifications with full detail.
func (a *Agent) OnToolCallFunc(fn func(ToolCallEvent)) {
	a.mu.Lock()
	a.onToolCall = fn
	a.mu.Unlock()
}

// OnToolResultFunc sets a callback invoked on tool_call_update notifications with result.
func (a *Agent) OnToolResultFunc(fn func(ToolCallEvent)) {
	a.mu.Lock()
	a.onToolResult = fn
	a.mu.Unlock()
}

// OnThoughtFunc sets a callback invoked for streamed agent_thought_chunk deltas.
func (a *Agent) OnThoughtFunc(fn func(ThoughtChunk)) {
	a.mu.Lock()
	a.onThought = fn
	a.mu.Unlock()
}

// OnSubagentFunc sets a callback invoked on _kiro.dev/subagent/list_update
// notifications when there is subagent or pending-stage activity.
func (a *Agent) OnSubagentFunc(fn func(SubagentState)) {
	a.mu.Lock()
	a.onSubagent = fn
	a.mu.Unlock()
}

// State returns the current agent state.
func (a *Agent) State() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.state
}

// Uptime returns how long the current ACP process has been running.
func (a *Agent) Uptime() time.Duration {
	a.mu.Lock()
	startedAt := a.startedAt
	a.mu.Unlock()
	if startedAt.IsZero() {
		return 0
	}
	return time.Since(startedAt)
}

// AgentVersion returns the agent backend version from the initialize response.
func (a *Agent) AgentVersion() string {
	if a.initResult != nil && a.initResult.AgentInfo != nil {
		return a.initResult.AgentInfo.Version
	}
	return ""
}

// Dialect returns the ACP backend dialect this agent drives.
func (a *Agent) Dialect() Dialect {
	if a.dialect == DialectOmp {
		return DialectOmp
	}
	return DialectKiro
}

// ProtocolVersion returns the negotiated ACP major version. Zero means the
// agent has not completed initialization.
func (a *Agent) ProtocolVersion() ProtocolVersion {
	if a.initResult != nil {
		return a.initResult.ProtocolVersion
	}
	return 0
}

// AvailableModels returns the models from the session/new response, or nil.
func (a *Agent) AvailableModels() []ModelEntry {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sessResult != nil && a.sessResult.Models != nil {
		return append([]ModelEntry(nil), a.sessResult.Models.AvailableModels...)
	}
	return nil
}

// CurrentModelID returns the active model ID from the session/new response.
func (a *Agent) CurrentModelID() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sessResult != nil && a.sessResult.Models != nil {
		return a.sessResult.Models.CurrentModelID
	}
	return ""
}

// AvailableModes returns the modes from the session/new response, or nil.
func (a *Agent) AvailableModes() []ModeEntry {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sessResult != nil && a.sessResult.Modes != nil {
		return append([]ModeEntry(nil), a.sessResult.Modes.AvailableModes...)
	}
	return nil
}

// CurrentModeID returns the active mode ID from the session/new response.
func (a *Agent) CurrentModeID() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sessResult != nil && a.sessResult.Modes != nil {
		return a.sessResult.Modes.CurrentModeID
	}
	return ""
}

// ConfigOptions returns a snapshot of the session's generic ACP options.
func (a *Agent) ConfigOptions() []SessionConfigOption {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sessResult == nil {
		return nil
	}
	out := append([]SessionConfigOption(nil), a.sessResult.ConfigOptions...)
	for i := range out {
		out[i].Options = append(json.RawMessage(nil), out[i].Options...)
	}
	return out
}

// ThinkingLevels returns the active value and advertised choices for the
// thought-level config category. The config option ID is deliberately not
// assumed: ACP agents may rename it while retaining the standard category.
func (a *Agent) ThinkingLevels() (string, []SessionConfigSelectOption, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sessResult == nil {
		return "", nil, false
	}
	for _, option := range a.sessResult.ConfigOptions {
		category := option.Category
		if category == "" {
			category = option.ID
		}
		if category == "thought_level" && option.Type == "select" {
			levels := option.SelectValues()
			if len(levels) == 0 {
				return "", nil, false
			}
			return option.currentString(), levels, true
		}
	}
	return "", nil, false
}

// AvailableCommands returns a snapshot of commands advertised for the session.
func (a *Agent) AvailableCommands() []AvailableCommand {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sessResult == nil {
		return nil
	}
	out := append([]AvailableCommand(nil), a.sessResult.AvailableCommands...)
	for i := range out {
		if out[i].Input != nil {
			input := *out[i].Input
			out[i].Input = &input
		}
	}
	return out
}

// SessionReuseMethod returns how the current ACP session was established:
// "options", "load", "resume", "new", or "" for agents constructed directly in tests.
func (a *Agent) SessionReuseMethod() string {
	return a.sessionReuse
}

// SupportsKiroExtension reports whether CLI V3 advertised an optional method.
func (a *Agent) SupportsKiroExtension(method string) bool {
	if a.initResult == nil || a.initResult.AgentCapabilities == nil ||
		a.initResult.AgentCapabilities.Meta == nil ||
		a.initResult.AgentCapabilities.Meta.Kiro == nil {
		return false
	}
	for _, candidate := range a.initResult.AgentCapabilities.Meta.Kiro.ExtensionMethods {
		if candidate == method {
			return true
		}
	}
	return false
}

// SupportsSessionCapability returns true if initialize advertised a named
// session lifecycle capability such as "resume", "close", or "list".
func (a *Agent) SupportsSessionCapability(name string) bool {
	if a.initResult == nil || a.initResult.AgentCapabilities == nil {
		return false
	}
	v, ok := a.initResult.AgentCapabilities.SessionCapabilities[name]
	if !ok || v == nil {
		return false
	}
	if b, ok := v.(bool); ok {
		return b
	}
	_, ok = v.(map[string]interface{})
	return ok
}

// SupportsResumeSession returns true if session/resume is advertised.
func (a *Agent) SupportsResumeSession() bool {
	return a.SupportsSessionCapability("resume")
}

// SupportsCloseSession returns true if session/close is advertised.
func (a *Agent) SupportsCloseSession() bool {
	return a.SupportsSessionCapability("close")
}

// SupportsListSessions returns true if session/list is advertised.
func (a *Agent) SupportsListSessions() bool {
	return a.SupportsSessionCapability("list")
}

// SupportsForkSession returns true if the optional ACP session fork capability
// is advertised. The wire method remains capability-gated because it is still
// unstable in ACP v1.
func (a *Agent) SupportsForkSession() bool {
	return a.SupportsSessionCapability("fork")
}

// SupportsSessionOptions reports whether session/options and setup-time config
// values are advertised.
func (a *Agent) SupportsSessionOptions() bool {
	return a.SupportsSessionCapability("options")
}

// SupportsDeleteSession reports whether session/delete is advertised.
func (a *Agent) SupportsDeleteSession() bool {
	return a.SupportsSessionCapability("delete")
}

// SupportsSessionTitle reports whether session/set_title is advertised.
func (a *Agent) SupportsSessionTitle() bool {
	return a.SupportsSessionCapability("title")
}

// MCPReadyServers returns MCP servers reported as initialized by the agent.
func (a *Agent) MCPReadyServers() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	servers := make([]string, 0, len(a.mcpReady))
	for server := range a.mcpReady {
		servers = append(servers, server)
	}
	sort.Strings(servers)
	return servers
}

// LoadedSession returns true when this agent was created via session/load.
func (a *Agent) LoadedSession() bool {
	return a.sessionLoaded
}

// SupportsLoadSession returns true if the agent advertises loadSession capability.
func (a *Agent) SupportsLoadSession() bool {
	return a.initResult != nil && a.initResult.AgentCapabilities != nil && a.initResult.AgentCapabilities.LoadSession
}

// SupportsImagePrompt returns true if the agent accepts image content in prompts.
func (a *Agent) SupportsImagePrompt() bool {
	return a.initResult != nil && a.initResult.AgentCapabilities != nil &&
		a.initResult.AgentCapabilities.PromptCapabilities != nil &&
		a.initResult.AgentCapabilities.PromptCapabilities.Image
}

// HasModel returns true if modelID is listed in the session's available models.
func (a *Agent) HasModel(modelID string) bool {
	for _, model := range a.AvailableModels() {
		if model.ModelID == modelID {
			return true
		}
	}
	return false
}

// HasMode returns true if modeID is listed in the session's available modes.
func (a *Agent) HasMode(modeID string) bool {
	for _, mode := range a.AvailableModes() {
		if mode.ID == modeID {
			return true
		}
	}
	return false
}

func (a *Agent) setCurrentModelID(modelID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sessResult == nil {
		return
	}
	if a.sessResult.Models == nil {
		a.sessResult.Models = &ModelState{}
	}
	a.sessResult.Models.CurrentModelID = modelID
}

func (a *Agent) setCurrentModeID(modeID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sessResult == nil {
		return
	}
	if a.sessResult.Modes == nil {
		a.sessResult.Modes = &ModeState{}
	}
	a.sessResult.Modes.CurrentModeID = modeID
}

func (a *Agent) installSessionResult(result SessionNewResult) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if pending := a.sessResult; pending != nil {
		if pending.ConfigOptions != nil {
			result.ConfigOptions = pending.ConfigOptions
			result.Models = pending.Models
			result.Modes = pending.Modes
		} else if pending.Modes != nil && pending.Modes.CurrentModeID != "" {
			if result.Modes == nil {
				result.Modes = &ModeState{}
			}
			result.Modes.CurrentModeID = pending.Modes.CurrentModeID
		}
		if pending.AvailableCommands != nil {
			result.AvailableCommands = pending.AvailableCommands
		}
	}
	a.SessionID = result.SessionID
	a.sessResult = &result
}

func cloneConfigOptions(options []SessionConfigOption) []SessionConfigOption {
	if options == nil {
		return nil
	}
	out := make([]SessionConfigOption, len(options))
	copy(out, options)
	return out
}

func (a *Agent) replaceConfigOptions(options []SessionConfigOption) {
	models, modes := configOptionStates(options)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sessResult == nil {
		a.sessResult = &SessionNewResult{}
	}
	a.sessResult.ConfigOptions = cloneConfigOptions(options)
	a.sessResult.Models = models
	a.sessResult.Modes = modes
}

func (a *Agent) updateConfigOptionValue(configID string, value interface{}) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sessResult == nil {
		return
	}
	for i := range a.sessResult.ConfigOptions {
		if a.sessResult.ConfigOptions[i].ID == configID {
			a.sessResult.ConfigOptions[i].CurrentValue = value
			models, modes := configOptionStates(a.sessResult.ConfigOptions)
			a.sessResult.Models = models
			a.sessResult.Modes = modes
			return
		}
	}
}

var (
	ErrCompactionIncomplete       = errors.New("compaction did not complete")
	ErrCompactionMissingMetrics   = errors.New("compaction completed without context metrics")
	ErrKiroExtensionNotAdvertised = errors.New("Kiro extension not advertised")
)

type compactionSnapshot struct {
	compactionStartedSeq   uint64
	compactionCompletedSeq uint64
	compactionFailedSeq    uint64
}

func parseCompactionStatusType(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var payload struct {
		Status struct {
			Type string `json:"type"`
		} `json:"status"`
	}
	if json.Unmarshal(raw, &payload) != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(payload.Status.Type))
}

func compactResponseIndicatesAsync(response string) bool {
	return strings.Contains(strings.ToLower(response), "compacting conversation")
}

func (a *Agent) compactionSnapshot() compactionSnapshot {
	a.mu.Lock()
	defer a.mu.Unlock()
	return compactionSnapshot{
		compactionStartedSeq:   a.compactionStartedSeq,
		compactionCompletedSeq: a.compactionCompletedSeq,
		compactionFailedSeq:    a.compactionFailedSeq,
	}
}

func (a *Agent) compactionStartedSince(snap compactionSnapshot) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.compactionStartedSeq > snap.compactionStartedSeq
}

func (a *Agent) waitForAsyncCompaction(ctx context.Context, snap compactionSnapshot) error {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		a.mu.Lock()
		completed := a.compactionCompletedSeq > snap.compactionCompletedSeq
		metadataAfterCompleted := completed && a.lastContextMetadataNotification > a.lastCompactionCompletedNotif
		failed := a.compactionFailedSeq > snap.compactionFailedSeq
		failState := a.lastCompactionFailState
		a.mu.Unlock()
		if failed {
			if failState == "" {
				failState = "failed"
			}
			return fmt.Errorf("%w: status %s", ErrCompactionIncomplete, failState)
		}
		if completed && metadataAfterCompleted {
			return nil
		}
		if completed && !metadataAfterCompleted {
			select {
			case <-ctx.Done():
				return fmt.Errorf("%w: %v", ErrCompactionMissingMetrics, ctx.Err())
			case <-ticker.C:
				continue
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w: %v", ErrCompactionIncomplete, ctx.Err())
		case <-ticker.C:
		}
	}
}

// Ask sends a prompt and waits for the complete response. onChunk is called for each streaming chunk.
func (a *Agent) Ask(ctx context.Context, prompt string, onChunk func(string)) (string, error) {
	a.mu.Lock()
	a.state = "working"
	a.currentText.Reset()
	a.turnMetrics = TurnMetrics{}
	a.lastStopReason = ""
	a.turnBaselineCost = a.cumulativeCost
	a.onChunk = onChunk
	a.mu.Unlock()

	defer func() {
		a.mu.Lock()
		if a.state != "stopped" {
			a.state = "idle"
		}
		a.onChunk = nil
		a.onToolUse = nil
		a.mu.Unlock()
	}()

	type askResult struct {
		raw json.RawMessage
		err error
	}
	ch := make(chan askResult, 1)
	go func() {
		raw, err := a.transport.Send(MethodPrompt, map[string]interface{}{
			"sessionId": a.SessionID,
			"prompt":    []map[string]string{{"type": "text", "text": prompt}},
		})
		ch <- askResult{raw, err}
	}()

	select {
	case <-ctx.Done():
		a.activeProfile().cancel(a)
		select {
		case r := <-ch:
			_ = a.awaitProcessExitAfterTransportError(r.err)
		case <-time.After(5 * time.Second):
		}
		return "", ctx.Err()
	case r := <-ch:
		r.err = a.awaitProcessExitAfterTransportError(r.err)
		if r.err != nil {
			return "", r.err
		}
		a.recordStopReason(r.raw)
		a.mu.Lock()
		text := a.currentText.String()
		a.mu.Unlock()
		return text, nil
	}
}

// Compact delegates to the active harness adapter.
func (a *Agent) Compact(ctx context.Context, onChunk func(string)) (string, error) {
	return a.activeProfile().compact(a, ctx, onChunk)
}

// compactViaPrompt preserves the V2/OMP slash-command flow and waits for the
// asynchronous Kiro V2 compaction status sequence when one is emitted.
func (a *Agent) compactViaPrompt(ctx context.Context, onChunk func(string)) (string, error) {
	snap := a.compactionSnapshot()
	response, err := a.Ask(ctx, "/compact", onChunk)
	if err != nil {
		return response, err
	}
	if !a.compactionStartedSince(snap) && !compactResponseIndicatesAsync(response) {
		return response, nil
	}
	a.mu.Lock()
	a.state = "working"
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		if a.state != "stopped" {
			a.state = "idle"
		}
		a.mu.Unlock()
	}()
	if err := a.waitForAsyncCompaction(ctx, snap); err != nil {
		return response, err
	}
	return response, nil
}

func (a *Agent) compactViaKiroExtension(ctx context.Context, _ func(string)) (string, error) {
	if !a.SupportsKiroExtension(MethodKiroCompact) {
		return "", fmt.Errorf("%w: %s", ErrKiroExtensionNotAdvertised, MethodKiroCompact)
	}
	snap := a.compactionSnapshot()
	a.mu.Lock()
	a.state = "working"
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		if a.state != "stopped" {
			a.state = "idle"
		}
		a.mu.Unlock()
	}()

	result := make(chan error, 1)
	go func() {
		_, err := a.transport.Send(MethodKiroCompact, map[string]string{"sessionId": a.SessionID})
		result <- err
	}()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case err := <-result:
		if err != nil {
			return "", a.awaitProcessExitAfterTransportError(err)
		}
	}
	if err := a.waitForAsyncCompaction(ctx, snap); err != nil {
		return "", err
	}
	return "", nil
}

// AsyncCallbacks holds callbacks for AskAsync.
type AsyncCallbacks struct {
	OnChunk          func(string)
	OnToolCall       func(ToolCallEvent)
	OnToolResult     func(ToolCallEvent)
	OnThought        func(ThoughtChunk)
	OnSubagentUpdate func(SubagentState)
	OnPlan           func(PlanState)
	OnComplete       func(response string, err error)
}

// AskAsync sends a prompt and returns immediately. Callbacks fire as notifications arrive.
// OnComplete is called when the prompt finishes (or fails). Caller must not reuse the agent
// until OnComplete fires or IsBusy() returns false.
func (a *Agent) AskAsync(prompt string, cb AsyncCallbacks) {
	a.AskAsyncMulti([]PromptContent{{Type: "text", Text: prompt}}, cb)
}

// AskAsyncMulti sends a multi-content prompt and returns immediately.
// Supports text and image content blocks. Caller must not reuse the agent
// until OnComplete fires or IsBusy() returns false.
func (a *Agent) AskAsyncMulti(content []PromptContent, cb AsyncCallbacks) {
	a.mu.Lock()
	a.state = "working"
	a.currentText.Reset()
	a.turnMetrics = TurnMetrics{}
	a.lastStopReason = ""
	a.turnBaselineCost = a.cumulativeCost
	a.onChunk = cb.OnChunk
	a.onToolCall = cb.OnToolCall
	a.onToolResult = cb.OnToolResult
	a.onThought = cb.OnThought
	a.onSubagent = cb.OnSubagentUpdate
	a.onPlan = cb.OnPlan
	a.mu.Unlock()

	go func() {
		raw, err := a.transport.Send(MethodPrompt, map[string]interface{}{
			"sessionId": a.SessionID,
			"prompt":    content,
		})
		err = a.awaitProcessExitAfterTransportError(err)

		a.mu.Lock()
		text := a.currentText.String()
		if a.state != "stopped" {
			a.state = "idle"
		}
		a.onChunk = nil
		a.onToolCall = nil
		a.onToolResult = nil
		a.onThought = nil
		a.onSubagent = nil
		a.onPlan = nil
		a.mu.Unlock()

		if err != nil {
			if cb.OnComplete != nil {
				cb.OnComplete("", err)
			}
			return
		}
		// Capture stopReason from the prompt result (e.g. end_turn, max_tokens,
		// refusal, cancelled). Stored turn-scoped so worker can read it in
		// OnComplete, mirroring the TurnMetrics()/ContextUsage() pattern.
		a.recordStopReason(raw)
		if cb.OnComplete != nil {
			cb.OnComplete(text, nil)
		}
	}()
}

// IsBusy returns true if the agent is currently processing a prompt.
func (a *Agent) IsBusy() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.state == "working"
}

// QuerySessionOptions returns the config snapshot a session would start with
// without creating or resuming it.
func (a *Agent) QuerySessionOptions(cwd, sessionID string) (*SessionNewResult, error) {
	if !a.SupportsSessionOptions() {
		return nil, fmt.Errorf("%w: options", ErrSessionCapabilityUnavailable)
	}
	if !filepath.IsAbs(cwd) {
		return nil, errors.New("session options cwd must be absolute")
	}
	params := map[string]interface{}{"cwd": cwd}
	if sessionID != "" {
		if !a.SupportsLoadSession() && !a.SupportsResumeSession() {
			return nil, fmt.Errorf("%w: options for existing session", ErrSessionCapabilityUnavailable)
		}
		params["sessionId"] = sessionID
	}
	raw, err := a.transport.Send(MethodSessionOptions, params)
	if err != nil {
		return nil, err
	}
	result := a.activeProfile().parseSession(raw)
	if result == nil {
		return &SessionNewResult{}, nil
	}
	return result, nil
}

// SetSessionTitle updates an active or inactive session title when advertised
// and returns the normalized title stored by the agent.
func (a *Agent) SetSessionTitle(sessionID, title string) (string, error) {
	if !a.SupportsSessionTitle() {
		return "", fmt.Errorf("%w: title", ErrSessionCapabilityUnavailable)
	}
	if strings.TrimSpace(sessionID) == "" {
		return "", errors.New("session id is empty")
	}
	if strings.TrimSpace(title) == "" {
		return "", errors.New("session title is empty")
	}
	raw, err := a.transport.Send(MethodSetSessionTitle, map[string]string{
		"sessionId": sessionID,
		"title":     title,
	})
	if err != nil {
		return "", err
	}
	var result SetSessionTitleResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return "", err
	}
	if result.Title == "" {
		return "", errors.New("agent returned an empty session title")
	}
	if sessionID == a.SessionID {
		a.mu.Lock()
		a.sessionTitle = result.Title
		a.mu.Unlock()
	}
	return result.Title, nil
}

// DeleteSession removes a session from agent history when advertised. ACP
// treats resource-not-found as an idempotent successful delete.
func (a *Agent) DeleteSession(sessionID string) error {
	if !a.SupportsDeleteSession() {
		return fmt.Errorf("%w: delete", ErrSessionCapabilityUnavailable)
	}
	if strings.TrimSpace(sessionID) == "" {
		return errors.New("session id is empty")
	}
	_, err := a.transport.Send(MethodDeleteSession, map[string]string{"sessionId": sessionID})
	var rpcErr *RPCError
	if errors.As(err, &rpcErr) && rpcErr.Code == -32002 {
		return nil
	}
	return err
}

// CloseSession asks the agent to close the current ACP session when supported.
func (a *Agent) CloseSession() error {
	if a.SessionID == "" {
		return nil
	}
	if !a.SupportsCloseSession() {
		return fmt.Errorf("%w: close", ErrSessionCapabilityUnavailable)
	}
	_, err := a.transport.Send(MethodCloseSession, map[string]string{"sessionId": a.SessionID})
	return err
}

// ListSessions returns sessions known to the current ACP agent when supported.
func (a *Agent) ListSessions(cursor string) ([]SessionInfo, string, error) {
	if !a.SupportsListSessions() {
		return nil, "", fmt.Errorf("%w: list", ErrSessionCapabilityUnavailable)
	}
	params := map[string]string{}
	if cursor != "" {
		params["cursor"] = cursor
	}
	raw, err := a.transport.Send(MethodListSessions, params)
	if err != nil {
		return nil, "", err
	}
	var out ListSessionsResult
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, "", err
	}
	return out.Sessions, out.NextCursor, nil
}

// activeProfile returns this agent's dialect profile, falling back to the kiro
// profile for zero-value agents constructed directly in tests.
func (a *Agent) activeProfile() dialectProfile {
	if a.profile.cancel == nil {
		return kiroProfile()
	}
	return a.profile
}

// CancelPrompt sends a spec-compliant notification to cancel the in-flight
// prompt. Non-blocking.
func (a *Agent) CancelPrompt() {
	a.activeProfile().cancel(a)
}

// Interrupt sends SIGINT to the agent process group. It is intentionally less
// terminal than Stop/Kill: if the ACP process survives, the session can keep
// serving future prompts; if it exits, Manager's existing on-exit path restarts
// on the next message without clearing persisted session metadata.
func (a *Agent) Interrupt() error {
	if a.cmd.Process == nil {
		return nil
	}
	pid := a.cmd.Process.Pid
	log.Printf("[agent:%s] interrupting pid=%d", a.Name, pid)
	return syscall.Kill(-pid, syscall.SIGINT)
}

// SetConfigOption updates one generic ACP session option. Agents return the
// complete option list; when an older implementation omits it, the local
// current value is updated without changing the available values.
func (a *Agent) SetConfigOption(configID string, value interface{}) error {
	if strings.TrimSpace(configID) == "" {
		return errors.New("config option id is empty")
	}
	params := map[string]interface{}{
		"sessionId": a.SessionID,
		"configId":  configID,
		"value":     value,
	}
	switch value.(type) {
	case string:
	case bool:
		params["type"] = "boolean"
	default:
		return fmt.Errorf("unsupported config option value type %T", value)
	}
	raw, err := a.transport.Send(MethodSetConfigOption, params)
	if err != nil {
		return err
	}
	var result struct {
		ConfigOptions []SessionConfigOption `json:"configOptions"`
	}
	if json.Unmarshal(raw, &result) == nil && result.ConfigOptions != nil {
		a.replaceConfigOptions(result.ConfigOptions)
	} else {
		a.updateConfigOptionValue(configID, value)
	}
	return nil
}

// SetThinkingLevel updates the advertised thought-level config option after
// validating the value against the current, model-dependent choice list.
func (a *Agent) SetThinkingLevel(value string) error {
	value = strings.TrimSpace(value)
	if value == "" {
		return errors.New("thinking level is empty")
	}

	a.mu.Lock()
	var option *SessionConfigOption
	if a.sessResult != nil {
		for i := range a.sessResult.ConfigOptions {
			candidate := &a.sessResult.ConfigOptions[i]
			category := candidate.Category
			if category == "" {
				category = candidate.ID
			}
			if category == "thought_level" && candidate.Type == "select" {
				copy := *candidate
				copy.Options = append(json.RawMessage(nil), candidate.Options...)
				option = &copy
				break
			}
		}
	}
	a.mu.Unlock()

	if option == nil {
		return ErrThinkingLevelUnavailable
	}
	levels := option.SelectValues()
	if len(levels) == 0 {
		return ErrThinkingLevelUnavailable
	}
	for _, level := range levels {
		if level.Value == value {
			return a.SetConfigOption(option.ID, value)
		}
	}
	return fmt.Errorf("unknown thinking level %q", value)
}

// SetModel switches the model for the current session via the active dialect.
// Returns nil on success, or an error if the backend rejects the change.
func (a *Agent) SetModel(modelID string) error {
	err := a.activeProfile().setModel(a, modelID)
	if err == nil {
		a.setCurrentModelID(modelID)
	}
	return err
}

// SetMode switches the agent mode for the current session using the active
// dialect's mode setter.
// Returns nil on success, or an error if unsupported by the active backend.
func (a *Agent) SetMode(modeID string) error {
	err := a.activeProfile().setMode(a, modeID)
	if err == nil {
		a.setCurrentModeID(modeID)
	}
	return err
}

// ContextUsage returns the latest context usage percentage (0-100).
func (a *Agent) ContextUsage() float64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.contextUsage
}

// TurnMetrics returns the metrics from the most recent turn.
func (a *Agent) TurnMetrics() TurnMetrics {
	a.mu.Lock()
	defer a.mu.Unlock()
	metrics := a.turnMetrics
	metrics.MeteringUsage = append([]MeteringItem(nil), metrics.MeteringUsage...)
	return metrics
}

// SessionTitle returns the latest title reported by standard session metadata.
func (a *Agent) SessionTitle() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sessionTitle
}

// SessionUpdatedAt returns the latest updatedAt timestamp reported by standard
// session metadata.
func (a *Agent) SessionUpdatedAt() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sessionUpdatedAt
}

// StopReason returns the stopReason from the most recent completed prompt turn
// (e.g. "end_turn", "max_tokens", "refusal", "cancelled"). Empty if the agent
// did not report one. Reset at the start of each turn.
func (a *Agent) StopReason() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastStopReason
}

// Abort terminates an unhealthy agent without pre-marking it stopped. The
// process watcher therefore treats the exit as unexpected and runs OnExit so
// the manager can remove the unusable worker and recreate it on the next job.
func (a *Agent) Abort() {
	a.abortOnce.Do(func() {
		a.mu.Lock()
		if a.state == "stopped" || a.cmd == nil || a.cmd.Process == nil {
			a.mu.Unlock()
			return
		}
		pid := a.cmd.Process.Pid
		exited := a.exited
		a.mu.Unlock()

		log.Printf("[agent:%s] aborting unhealthy pid=%d", a.Name, pid)
		_ = syscall.Kill(-pid, syscall.SIGTERM)
		select {
		case <-exited:
		case <-time.After(2 * time.Second):
			log.Printf("[agent:%s] force killing unhealthy pid=%d", a.Name, pid)
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			<-exited
		}
	})
}

// Stop gracefully stops the agent: SIGTERM → wait 2s → SIGKILL entire process group.
// Safe to call multiple times.
func (a *Agent) Stop() {
	a.stopOnce.Do(func() {
		a.mu.Lock()
		a.state = "stopped"
		a.mu.Unlock()

		if a.cmd == nil || a.cmd.Process == nil {
			return
		}

		pid := a.cmd.Process.Pid
		log.Printf("[agent:%s] stopping pid=%d", a.Name, pid)

		if a.SupportsCloseSession() {
			closeDone := make(chan error, 1)
			go func() { closeDone <- a.CloseSession() }()
			select {
			case err := <-closeDone:
				if err != nil {
					log.Printf("[agent:%s] session/close failed: %v", a.Name, err)
				}
			case <-time.After(500 * time.Millisecond):
				log.Printf("[agent:%s] session/close timed out", a.Name)
			}
		}

		_ = syscall.Kill(-pid, syscall.SIGTERM)

		select {
		case <-a.exited:
			log.Printf("[agent:%s] exited cleanly", a.Name)
		case <-time.After(2 * time.Second):
			log.Printf("[agent:%s] force killing", a.Name)
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			<-a.exited
		}
	})
}

// Kill immediately kills the agent process group.
func (a *Agent) Kill() {
	a.stopOnce.Do(func() {
		a.mu.Lock()
		a.state = "stopped"
		a.mu.Unlock()
		if a.cmd != nil && a.cmd.Process != nil {
			_ = syscall.Kill(-a.cmd.Process.Pid, syscall.SIGKILL)
			<-a.exited
		}
	})
}

// PreflightReport is the negotiated engine identity returned after a complete
// spawn → handshake → prompt → stop readiness check.
type PreflightReport struct {
	ProtocolVersion ProtocolVersion
	AgentVersion    string
}

// PreflightCheck validates the full ACP lifecycle: spawn → handshake → ask → stop.
func PreflightCheck(kiroCLI string) error {
	return PreflightCheckWithOptions(kiroCLI, AgentOptions{TrustAllTools: true})
}

// PreflightCheckWithOptions validates the full ACP lifecycle using the same
// process options as production runtime agents.
func PreflightCheckWithOptions(binary string, opts AgentOptions) error {
	_, err := PreflightCheckReportWithOptions(binary, opts)
	return err
}

// PreflightCheckReportWithOptions performs preflight and returns the negotiated
// protocol identity for diagnostics.
func PreflightCheckReportWithOptions(binary string, opts AgentOptions) (PreflightReport, error) {
	opts.LoadSessionID = ""
	opts.MCPServers = nil
	agent, err := StartAgent("preflight", binary, "/tmp", opts.InitialModel, opts)
	if err != nil {
		return PreflightReport{}, fmt.Errorf("handshake failed: %w", err)
	}
	defer agent.Stop()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	resp, err := agent.Ask(ctx, "Reply with exactly: OK", nil)
	if err != nil {
		return PreflightReport{}, fmt.Errorf("ask failed: %w", err)
	}
	if !strings.Contains(resp, "OK") {
		return PreflightReport{}, fmt.Errorf("unexpected response: %.100s", resp)
	}

	report := PreflightReport{
		ProtocolVersion: agent.ProtocolVersion(),
		AgentVersion:    agent.AgentVersion(),
	}
	log.Printf("[preflight] %s v%s, protocol=%v, check passed", agent.Dialect(), report.AgentVersion, report.ProtocolVersion)
	return report, nil
}
