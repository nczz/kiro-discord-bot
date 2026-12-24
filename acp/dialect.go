package acp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// Dialect identifies which ACP-speaking agent backend an Agent drives.
// Both kiro-cli and omp speak ACP over JSON-RPC 2.0; a dialectProfile captures
// the few points where they differ. Zero value is DialectKiro for backward
// compatibility (existing callers that do not set AgentOptions.Dialect).
type Dialect int

const (
	DialectKiro Dialect = iota
	DialectOmp
)

// KiroAgentEngine identifies Kiro's ACP harness generation. Both generations
// negotiate ACP protocol v1, so process selection must remain explicit.
type KiroAgentEngine string

const (
	KiroAgentEngineV2 KiroAgentEngine = "v2"
	KiroAgentEngineV3 KiroAgentEngine = "v3"
)

// ParseKiroAgentEngine validates and canonicalizes a configured harness.
func ParseKiroAgentEngine(value string) (KiroAgentEngine, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", string(KiroAgentEngineV2):
		return KiroAgentEngineV2, nil
	case string(KiroAgentEngineV3):
		return KiroAgentEngineV3, nil
	default:
		return "", fmt.Errorf("unsupported Kiro agent engine %q (want v2 or v3)", value)
	}
}

func (d Dialect) String() string {
	switch d {
	case DialectOmp:
		return "omp"
	default:
		return "kiro"
	}
}

// dialectProfile abstracts the points where kiro-cli and omp ACP differ.
// Everything else — transport, handshake shape (initialize/session/new/
// session/prompt), streaming (agent_message_chunk), tool_call, permission
// (session/request_permission), MCP injection, stopReason, session/load — is
// shared and lives in agent.go / jsonrpc.go regardless of dialect.
type dialectProfile struct {
	// launchArgs builds the child-process arguments that follow the binary path.
	launchArgs func(model string, opts AgentOptions) []string
	// prepareNewSession adds dialect-specific initial session inputs.
	prepareNewSession func(params map[string]interface{}, model string, opts AgentOptions)
	// setModel switches the active model for an existing session.
	setModel func(a *Agent, modelID string) error
	// setMode switches the active agent mode for an existing session.
	setMode func(a *Agent, modeID string) error
	// cancel requests cancellation of the in-flight prompt for the session.
	cancel func(a *Agent)
	// parseSession parses a session/new (or session/load) result into SessionNewResult.
	parseSession func(raw json.RawMessage) *SessionNewResult
	// compact triggers dialect-specific context compaction.
	compact func(a *Agent, ctx context.Context, onChunk func(string)) (string, error)
}

// profileFor returns the adapter for the selected backend and Kiro harness.
func profileFor(d Dialect, kiroEngine KiroAgentEngine) (dialectProfile, error) {
	switch d {
	case DialectOmp:
		return ompProfile(), nil
	default:
		engine, err := ParseKiroAgentEngine(string(kiroEngine))
		if err != nil {
			return dialectProfile{}, err
		}
		if engine == KiroAgentEngineV3 {
			return kiroV3Profile(), nil
		}
		return kiroProfile(), nil
	}
}

// kiroProfile drives Kiro's ACP dialect.
func kiroProfile() dialectProfile {
	return dialectProfile{
		launchArgs: func(model string, opts AgentOptions) []string {
			// Kiro 3.x otherwise auto-selects its ACP harness. Keep the
			// established V2 contract deterministic until V3 has its own
			// adapter; trust/model/agent flags below are V2-only.
			args := []string{"acp", "--agent-engine", "v2"}
			if opts.TrustTools != "" {
				args = append(args, "--trust-tools", opts.TrustTools)
			} else if opts.TrustAllTools {
				args = append(args, "--trust-all-tools")
			}
			if model != "" {
				args = append(args, "--model", model)
			}
			if opts.Agent != "" {
				args = append(args, "--agent", opts.Agent)
			}
			return args
		},
		setModel: func(a *Agent, modelID string) error {
			_, err := a.transport.Send(MethodSetModel, map[string]interface{}{
				"sessionId": a.SessionID,
				"modelId":   modelID,
			})
			return err
		},
		setMode: func(a *Agent, modeID string) error {
			_, err := a.transport.Send(MethodSetMode, map[string]interface{}{
				"sessionId": a.SessionID,
				"modeId":    modeID,
			})
			return err
		},
		cancel: func(a *Agent) {
			go func() { _ = a.transport.SendNotification(MethodCancel, map[string]string{"sessionId": a.SessionID}) }()
		},
		parseSession: parseSessionResult,
		compact:      (*Agent).compactViaPrompt,
	}
}

// kiroV3Profile drives Kiro's CLI V3 ACP harness. V2-only launch flags are
// intentionally excluded; model and mode are session inputs or config updates.
func kiroV3Profile() dialectProfile {
	return dialectProfile{
		launchArgs: func(_ string, _ AgentOptions) []string {
			return []string{"acp", "--agent-engine", "v3", "--auth-method", "cli"}
		},
		prepareNewSession: func(params map[string]interface{}, model string, opts AgentOptions) {
			kiro := map[string]interface{}{}
			if model = strings.TrimSpace(model); model != "" {
				kiro["modelId"] = model
			}
			if mode := strings.TrimSpace(opts.Agent); mode != "" {
				kiro["modeId"] = mode
			}
			if len(kiro) > 0 {
				params["_meta"] = map[string]interface{}{"kiro": kiro}
			}
		},
		setModel: func(a *Agent, modelID string) error {
			return a.SetConfigOption("model", modelID)
		},
		setMode: func(a *Agent, modeID string) error {
			_, err := a.transport.Send(MethodSetMode, map[string]interface{}{
				"sessionId": a.SessionID,
				"modeId":    modeID,
			})
			return err
		},
		cancel: func(a *Agent) {
			go func() { _ = a.transport.SendNotification(MethodCancel, map[string]string{"sessionId": a.SessionID}) }()
		},
		parseSession: parseSessionResult,
		compact:      (*Agent).compactViaKiroExtension,
	}
}

// SelectValues returns the flattened values of a select option. ACP permits
// either a flat list or grouped lists; unknown/malformed option shapes are
// ignored without affecting the rest of the session state.
func (o SessionConfigOption) SelectValues() []SessionConfigSelectOption {
	if len(o.Options) == 0 {
		return nil
	}
	var flat []SessionConfigSelectOption
	if json.Unmarshal(o.Options, &flat) == nil {
		out := make([]SessionConfigSelectOption, 0, len(flat))
		for _, v := range flat {
			if v.Value != "" {
				out = append(out, v)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	var groups []struct {
		Options []SessionConfigSelectOption `json:"options"`
	}
	if json.Unmarshal(o.Options, &groups) != nil {
		return nil
	}
	var out []SessionConfigSelectOption
	for _, group := range groups {
		for _, v := range group.Options {
			if v.Value != "" {
				out = append(out, v)
			}
		}
	}
	return out
}

func (o SessionConfigOption) currentString() string {
	value, _ := o.CurrentValue.(string)
	return value
}

// ompProfile drives the `omp acp` ACP dialect (omp 16.x). Differences from kiro:
// launch only uses generic omp flags such as --session-dir; model and mode
// switches use session/set_config_option; cancel must be a JSON-RPC notification;
// session/new returns configOptions (not modes/models).
func ompProfile() dialectProfile {
	return dialectProfile{
		launchArgs: func(model string, opts AgentOptions) []string {
			args := []string{}
			if opts.SessionDir != "" {
				args = append(args, "--session-dir", opts.SessionDir)
			}
			// `omp acp` takes no kiro-style flags; tool permission is always via
			// session/request_permission (handled by the shared OnRequest path).
			// Model is selected post-handshake via setModel, not at launch.
			return append(args, "acp")
		},
		setModel: func(a *Agent, modelID string) error {
			return a.SetConfigOption("model", modelID)
		},
		setMode: func(a *Agent, modeID string) error {
			return a.SetConfigOption("mode", modeID)
		},
		cancel: func(a *Agent) {
			// omp requires session/cancel as a notification (no id), per ACP spec.
			go func() { _ = a.transport.SendNotification(MethodCancel, map[string]string{"sessionId": a.SessionID}) }()
		},
		parseSession: parseSessionResult,
		compact:      (*Agent).compactViaPrompt,
	}
}

// parseSessionResult keeps the complete ACP config option state and maps the
// standard model/mode categories onto the legacy helpers used by bot commands.
func parseSessionResult(raw json.RawMessage) *SessionNewResult {
	var out SessionNewResult
	if err := json.Unmarshal(raw, &out); err != nil {
		return &SessionNewResult{}
	}
	models, modes := configOptionStates(out.ConfigOptions)
	if models != nil {
		out.Models = models
	}
	if modes != nil {
		out.Modes = modes
	}
	return &out
}

func configOptionStates(options []SessionConfigOption) (*ModelState, *ModeState) {
	var models *ModelState
	var modes *ModeState
	for _, opt := range options {
		category := opt.Category
		if category == "" {
			category = opt.ID
		}
		switch category {
		case "model":
			models = &ModelState{CurrentModelID: opt.currentString()}
			for _, value := range opt.SelectValues() {
				models.AvailableModels = append(models.AvailableModels, ModelEntry{
					ModelID: value.Value, Name: value.Name, Description: value.Description,
				})
			}
		case "mode":
			modes = &ModeState{CurrentModeID: opt.currentString()}
			for _, value := range opt.SelectValues() {
				modes.AvailableModes = append(modes.AvailableModes, ModeEntry{
					ID: value.Value, Name: value.Name, Description: value.Description,
				})
			}
		}
	}
	return models, modes
}
