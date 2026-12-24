package acp

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// ACP protocol v1 method names (kiro-cli 2.4.2+)
const (
	MethodInitialize        = "initialize"
	MethodNewSession        = "session/new"
	MethodLoadSession       = "session/load"
	MethodResumeSession     = "session/resume"
	MethodListSessions      = "session/list"
	MethodCloseSession      = "session/close"
	MethodSessionOptions    = "session/options"
	MethodDeleteSession     = "session/delete"
	MethodSetSessionTitle   = "session/set_title"
	MethodPrompt            = "session/prompt"
	MethodCancel            = "session/cancel"
	MethodSetModel          = "session/set_model"
	MethodSetMode           = "session/set_mode"
	MethodRequestPermission = "session/request_permission"
	// omp ACP dialect methods/notifications (omp 16.x).
	MethodSetConfigOption = "session/set_config_option"
	MethodKiroCompact     = "_kiro/session/compact"
	NotifUsageUpdate      = "usage_update" // omp per-session usage (size/used/cost) sessionUpdate
	NotifUpdate           = "session/update"
	NotifUpdateKiro       = "_kiro.dev/session/update"
	NotifMetadata         = "_kiro.dev/metadata"
	NotifCompactionStatus = "_kiro.dev/compaction/status"
	NotifMcpReady         = "_kiro.dev/mcp/server_initialized"
	NotifSubagent         = "_kiro.dev/subagent/list_update"
)

// ProtocolVersion is an ACP major protocol version negotiated during
// initialize. ACP specifies an integer; UnmarshalJSON also accepts a quoted
// integer for compatibility with legacy agents.
type ProtocolVersion uint32

const (
	ProtocolVersionV1     ProtocolVersion = 1
	ClientProtocolVersion                 = ProtocolVersionV1
)

// ErrUnsupportedProtocolVersion reports that the agent selected an ACP major
// version for which this client has no protocol adapter.
var ErrUnsupportedProtocolVersion = errors.New("unsupported ACP protocol version")

func (v *ProtocolVersion) UnmarshalJSON(data []byte) error {
	raw := strings.TrimSpace(string(data))
	if strings.HasPrefix(raw, `"`) {
		var legacy string
		if err := json.Unmarshal(data, &legacy); err != nil {
			return fmt.Errorf("decode ACP protocol version: %w", err)
		}
		raw = strings.TrimSpace(legacy)
	}
	n, err := strconv.ParseUint(raw, 10, 32)
	if err != nil || strconv.FormatUint(n, 10) != raw {
		return fmt.Errorf("invalid ACP protocol version %q", raw)
	}
	*v = ProtocolVersion(n)
	return nil
}

func validateNegotiatedProtocolVersion(version ProtocolVersion) error {
	switch version {
	case ProtocolVersionV1:
		return nil
	default:
		return fmt.Errorf("%w: agent selected v%d; client supports v%d", ErrUnsupportedProtocolVersion, version, ProtocolVersionV1)
	}
}

// session/update notification types (kiro-cli 1.28.2+)
const (
	UpdateToolCall          = "tool_call"
	UpdateToolCallUpdate    = "tool_call_update"
	UpdateAgentChunk        = "agent_message_chunk"
	UpdateAgentThought      = "agent_thought_chunk"
	UpdateConfigOptions     = "config_option_update"
	UpdateCurrentMode       = "current_mode_update"
	UpdateAvailableCommands = "available_commands_update"
	UpdateSessionInfo       = "session_info_update"
)

// ToolCallLocation represents a file affected by a tool call.
type ToolCallLocation struct {
	Path string `json:"path"`
	Line *int   `json:"line,omitempty"`
}

// ThoughtChunk carries one streamed reasoning delta. MessageID groups chunks
// that belong to the same thought when the ACP agent provides one.
type ThoughtChunk struct {
	Text      string
	MessageID string
}

// ToolCallEvent carries parsed tool call notification data.
type ToolCallEvent struct {
	ToolCallID string
	Title      string // human-readable, e.g. "Running: echo hello"
	Kind       string // "read", "edit", "execute", "search", "fetch", etc.
	Status     string // "completed" / "failed" (only in tool_call_update)
	RawInput   map[string]interface{}
	RawOutput  string
	Locations  []ToolCallLocation
}

// InitializeResult holds the agent's initialize response.
type InitializeResult struct {
	ProtocolVersion   ProtocolVersion    `json:"protocolVersion"`
	AgentCapabilities *AgentCapabilities `json:"agentCapabilities,omitempty"`
	AgentInfo         *AgentInfo         `json:"agentInfo,omitempty"`
}

// AgentInfo holds agent implementation metadata from initialize response.
type AgentInfo struct {
	Name    string `json:"name"`
	Title   string `json:"title,omitempty"`
	Version string `json:"version"`
}

// AgentCapabilities describes features supported by the agent.
type AgentCapabilities struct {
	LoadSession         bool                   `json:"loadSession"`
	PromptCapabilities  *PromptCapabilities    `json:"promptCapabilities,omitempty"`
	McpCapabilities     *McpCapabilities       `json:"mcpCapabilities,omitempty"`
	SessionCapabilities map[string]interface{} `json:"sessionCapabilities,omitempty"`
	Meta                *AgentCapabilitiesMeta `json:"_meta,omitempty"`
}

// AgentCapabilitiesMeta contains negotiated vendor extensions.
type AgentCapabilitiesMeta struct {
	Kiro *KiroAgentCapabilities `json:"kiro,omitempty"`
}

// KiroAgentCapabilities contains optional methods advertised by CLI V3.
type KiroAgentCapabilities struct {
	ExtensionMethods []string `json:"extensionMethods,omitempty"`
}

// PromptCapabilities indicates content types accepted in session/prompt.
type PromptCapabilities struct {
	Image           bool `json:"image"`
	Audio           bool `json:"audio"`
	EmbeddedContext bool `json:"embeddedContext"`
}

// McpCapabilities indicates MCP transport types supported by the agent.
type McpCapabilities struct {
	HTTP bool `json:"http"`
	SSE  bool `json:"sse"`
}

// SessionNewResult holds the agent's session/new (or session/load) response.
type SessionNewResult struct {
	SessionID         string                `json:"sessionId"`
	Modes             *ModeState            `json:"modes,omitempty"`
	Models            *ModelState           `json:"models,omitempty"`
	ConfigOptions     []SessionConfigOption `json:"configOptions,omitempty"`
	AvailableCommands []AvailableCommand    `json:"availableCommands,omitempty"`
}

// SessionConfigOption describes one ACP session-level selector. CurrentValue
// is either string (select) or bool (boolean); unknown types remain decodable
// so a newer agent cannot break the session handshake.
type SessionConfigOption struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Description  string          `json:"description,omitempty"`
	Category     string          `json:"category,omitempty"`
	Type         string          `json:"type"`
	CurrentValue interface{}     `json:"currentValue"`
	Options      json.RawMessage `json:"options,omitempty"`
}

// SessionConfigSelectOption describes one selectable config value.
type SessionConfigSelectOption struct {
	Value       string `json:"value"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// AvailableCommand describes one slash command advertised by an ACP agent.
type AvailableCommand struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description"`
	Input       *AvailableCommandInput `json:"input,omitempty"`
}

// AvailableCommandInput describes the optional free-form argument to a command.
type AvailableCommandInput struct {
	Hint string `json:"hint"`
}

// SessionInfo describes a resumable/listed ACP session.
type SessionInfo struct {
	SessionID             string   `json:"sessionId"`
	CWD                   string   `json:"cwd,omitempty"`
	AdditionalDirectories []string `json:"additionalDirectories,omitempty"`
	Title                 string   `json:"title,omitempty"`
	UpdatedAt             string   `json:"updatedAt,omitempty"`
}

// InitialSessionConfigOption is a config value applied atomically during
// session setup when the agent advertises sessionCapabilities.options.
type InitialSessionConfigOption struct {
	ConfigID string      `json:"configId"`
	Type     string      `json:"type,omitempty"`
	Value    interface{} `json:"value"`
}

// SetSessionTitleResult reports the title stored by the agent after optional
// normalization.
type SetSessionTitleResult struct {
	Title string `json:"title"`
}

// ListSessionsResult holds the response from session/list.
type ListSessionsResult struct {
	Sessions   []SessionInfo `json:"sessions"`
	NextCursor string        `json:"nextCursor,omitempty"`
}

// ModeState holds available agent modes from session/new response.
type ModeState struct {
	CurrentModeID  string      `json:"currentModeId"`
	AvailableModes []ModeEntry `json:"availableModes"`
}

// ModeEntry describes a single agent mode.
type ModeEntry struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// ModelState holds available models from session/new response.
type ModelState struct {
	CurrentModelID  string       `json:"currentModelId"`
	AvailableModels []ModelEntry `json:"availableModels"`
}

// ModelEntry describes a single available model.
type ModelEntry struct {
	ModelID     string `json:"modelId"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// PromptContent represents a single content block in a session/prompt request.
type PromptContent struct {
	Type     string `json:"type"`               // "text" or "image"
	Text     string `json:"text,omitempty"`     // for type "text"
	Data     string `json:"data,omitempty"`     // base64 content for type "image"
	MimeType string `json:"mimeType,omitempty"` // MIME type for type "image"
	URI      string `json:"uri,omitempty"`      // optional source URI for type "image"
}

// MeteringItem represents a single metering entry from metadata.
type MeteringItem struct {
	Value float64 `json:"value"`
	Unit  string  `json:"unit"`
}

// TurnMetrics holds per-turn metrics from _kiro.dev/metadata.
type TurnMetrics struct {
	ContextUsage   float64
	MeteringUsage  []MeteringItem
	TurnDurationMs int64
}

// session/prompt stopReason values returned in the prompt result.
// "end_turn" is the normal completion. Other values indicate the turn ended
// for a reason the user should know about.
const (
	StopEndTurn   = "end_turn"
	StopMaxTokens = "max_tokens"
	StopRefusal   = "refusal"
	StopCancelled = "cancelled"
)

// SubagentEntry is a best-effort view of a single subagent or pending stage
// from _kiro.dev/subagent/list_update. Only the top-level array shape is
// verified against kiro-cli 2.10.0; element fields are extracted defensively
// and may be empty when the agent does not provide them.
type SubagentEntry struct {
	Name        string // best-effort: "name" / "title"
	Status      string // best-effort: "status" / "state"
	Description string // best-effort: "description" / "task"
}

// SubagentState carries parsed _kiro.dev/subagent/list_update data. Counts are
// derived from the verified top-level "subagents" and "pendingStages" arrays.
type SubagentState struct {
	Subagents     []SubagentEntry
	PendingStages []SubagentEntry
}

// HasActivity reports whether there is any subagent or pending stage to show.
func (s SubagentState) HasActivity() bool {
	return len(s.Subagents) > 0 || len(s.PendingStages) > 0
}

// NotifPlan is the sessionUpdate value for plan/todo notifications.
const NotifPlan = "plan"

// PlanEntry represents a single item in an agent plan/todo list.
type PlanEntry struct {
	Text   string // plan step description
	Done   bool   // whether this step is completed
	Active bool   // whether this step is currently active
}

// PlanState carries parsed plan/todo notification data.
type PlanState struct {
	Entries []PlanEntry
}

// HasEntries reports whether the plan has any visible entries.
func (p PlanState) HasEntries() bool {
	return len(p.Entries) > 0
}
