package botmcp

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"github.com/bwmarrin/discordgo"
	"image"
	"image/color"
	"image/jpeg"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	mcpclient "github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/nczz/kiro-discord-bot/a2a"
	"github.com/nczz/kiro-discord-bot/audit"
	"github.com/nczz/kiro-discord-bot/heartbeat"
	"github.com/nczz/kiro-discord-bot/internal/botegress"
	"github.com/nczz/kiro-discord-bot/internal/channelmeta"
	"github.com/nczz/kiro-discord-bot/internal/cronpolicy"
	"github.com/nczz/kiro-discord-bot/internal/discordmention"
)

func containsString(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

func TestCurrentMentionRefsReadsTargetState(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "target.json")
	rawState := `{"mention_refs":[{"kind":"user","id":"123456789012345678","display_name":"mxp.tw","placeholder":"[[discord:user:123456789012345678]]"}]}` + "\n"
	if err := os.WriteFile(statePath, []byte(rawState), 0644); err != nil {
		t.Fatalf("write target state: %v", err)
	}
	t.Setenv("BOT_TOOLS_TARGET_STATE_PATH", statePath)

	refs := currentMentionRefs()
	if len(refs) != 1 || refs[0] != discordmention.UserRef("123456789012345678", "mxp.tw") {
		t.Fatalf("current mention refs = %+v", refs)
	}
}

func TestDataSummaryAndChannelListAreMetadataOnly(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "sessions.json"), []byte(`{}`), 0644); err != nil {
		t.Fatalf("write sessions: %v", err)
	}
	chDir := filepath.Join(dir, "ch-channel-1")
	if err := os.MkdirAll(chDir, 0755); err != nil {
		t.Fatalf("mkdir channel dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(chDir, "chat.jsonl"), []byte(`{"content":"secret"}`), 0644); err != nil {
		t.Fatalf("write chat log: %v", err)
	}
	if err := os.WriteFile(filepath.Join(chDir, "memory.json"), []byte(`["rule"]`), 0644); err != nil {
		t.Fatalf("write memory: %v", err)
	}
	if err := channelmeta.Upsert(dir, channelmeta.Entry{ID: "channel-1", Name: "general", Type: "channel"}); err != nil {
		t.Fatalf("write channel metadata: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "cron"), 0755); err != nil {
		t.Fatalf("mkdir cron: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cron", "cron.json"), []byte(`[]`), 0644); err != nil {
		t.Fatalf("write cron: %v", err)
	}
	agentRuntimeSettings := filepath.Join(dir, "kiro-agent-runtime", "settings")
	if err := os.MkdirAll(agentRuntimeSettings, 0755); err != nil {
		t.Fatalf("mkdir agent runtime settings: %v", err)
	}
	if err := os.WriteFile(filepath.Join(agentRuntimeSettings, "mcp.json"), []byte(`{"mcpServers":{}}`), 0644); err != nil {
		t.Fatalf("write runtime mcp: %v", err)
	}
	if err := os.WriteFile(filepath.Join(agentRuntimeSettings, "cli.json"), []byte(`{}`), 0644); err != nil {
		t.Fatalf("write runtime cli: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "kiro-runtime"), 0755); err != nil {
		t.Fatalf("mkdir legacy runtime: %v", err)
	}

	s, err := dataSummary(dir)
	if err != nil {
		t.Fatalf("summary: %v", err)
	}
	if !s.SessionsFile || !s.CronStore || s.ChannelDirs != 1 || !s.KiroAgentRuntimeDir || !s.LegacyKiroRuntimeDir || !s.RuntimeMCPConfig || !s.RuntimeCLISettingsFile {
		t.Fatalf("unexpected summary: %+v", s)
	}
	rawSummary, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("marshal summary: %v", err)
	}
	if strings.Contains(string(rawSummary), dir) || strings.Contains(string(rawSummary), "data_dir") {
		t.Fatalf("summary exposed data directory path: %s", rawSummary)
	}

	rows, err := listChannelData(dir)
	if err != nil {
		t.Fatalf("list channels: %v", err)
	}
	if len(rows) != 1 || rows[0].ChannelID != "channel-1" || rows[0].Name != "general" || rows[0].Type != "channel" || !rows[0].ChatLog || !rows[0].MemoryFile {
		t.Fatalf("unexpected channel rows: %+v", rows)
	}
}

func TestNewServerExists(t *testing.T) {
	if NewServer() == nil {
		t.Fatal("NewServer returned nil")
	}
}

func TestDefaultSafeToolNamesExcludeDestructiveTools(t *testing.T) {
	tools := DefaultSafeToolNames()
	if len(tools) == 0 {
		t.Fatal("default safe tools are empty")
	}
	seen := map[string]bool{}
	for _, tool := range tools {
		if seen[tool] {
			t.Fatalf("duplicate default safe tool: %s", tool)
		}
		seen[tool] = true
	}
	if seen[ToolDeleteCron] {
		t.Fatalf("destructive tool %s must not be default-enabled", ToolDeleteCron)
	}
	if seen[ToolSendMessage] {
		t.Fatalf("message egress tool must not be default-enabled for ordinary replies: %+v", tools)
	}
	if !seen[ToolSendFile] {
		t.Fatalf("file egress tool should be default-enabled for interactive file delivery: %+v", tools)
	}
	if !seen[ToolSendImageURL] {
		t.Fatalf("URL image egress tool should be default-enabled for MCP image delivery: %+v", tools)
	}
	if !seen[ToolQueryChannelHistory] {
		t.Fatalf("channel history query tool should be default-enabled for scoped discussion lookup: %+v", tools)
	}
	if !seen[ToolQueryUsage] {
		t.Fatalf("usage query tool should be default-enabled for scoped usage summaries: %+v", tools)
	}
	if !seen[ToolCreateReminder] {
		t.Fatalf("one-time reminder tool should be default-enabled to avoid agent-side scheduling bypasses: %+v", tools)
	}
	if !seen[ToolUpdateCron] || !seen[ToolUpdateReminder] {
		t.Fatalf("safe non-destructive update tools should be default-enabled: %+v", tools)
	}
	if !seen[ToolListMonitor] || !seen[ToolCreateMonitor] || !seen[ToolUpdateMonitor] {
		t.Fatalf("monitor list/create/update tools should be default-enabled: %+v", tools)
	}
	if seen[ToolDeleteMonitor] {
		t.Fatalf("destructive monitor delete tool must not be default-enabled: %+v", tools)
	}
	if !seen[ToolCurrentTime] || !seen[ToolResolveDateRange] {
		t.Fatalf("time helper tools should be default-enabled for safe date answers: %+v", tools)
	}
	if seen[ToolA2ADelegate] || seen[ToolA2ARuntimePreflight] {
		t.Fatalf("A2A tools should not be default-enabled when A2A is disabled: %+v", tools)
	}
	if seen[ToolQueryAudit] {
		t.Fatalf("audit query tool must not be default-enabled outside manager-authorized /audit prompt jobs: %+v", tools)
	}
	if !seen[ToolMemoryList] || !seen[ToolMemoryAdd] {
		t.Fatalf("memory list/add tools should be default-enabled for explicit channel memory requests: %+v", tools)
	}
	if seen[ToolMemoryRemove] || seen[ToolMemoryClear] {
		t.Fatalf("destructive memory tools must not be default-enabled: %+v", tools)
	}
	auditTools := AuditPromptToolNames()
	if len(auditTools) != 1 || auditTools[0] != ToolQueryAudit {
		t.Fatalf("audit prompt tools = %+v, want only %s", auditTools, ToolQueryAudit)
	}

	a2aTools := DefaultSafeToolNamesForA2A(true)
	a2aSeen := map[string]bool{}
	for _, tool := range a2aTools {
		a2aSeen[tool] = true
	}
	for _, tool := range []string{ToolA2APeers, ToolA2ATaskStatus, ToolA2ATrustPeer, ToolA2ADelegate, ToolA2ACancel, ToolA2AInputReply, ToolA2AAuthReply} {
		if !a2aSeen[tool] {
			t.Fatalf("A2A MCP tool %s should be default-enabled only when A2A is enabled: %+v", tool, a2aTools)
		}
	}
	for _, tool := range []string{ToolA2APolicyGet, ToolA2ARuntimePreflight, ToolA2APolicyPlan, ToolA2APolicyApply} {
		if a2aSeen[tool] {
			t.Fatalf("expert A2A MCP tool %s must not be default-enabled for normal agents: %+v", tool, a2aTools)
		}
	}
}

func TestNewServerWithOptionsGatesA2ATools(t *testing.T) {
	disabled := listToolNames(t, NewServerWithOptions(ServerOptions{}))
	if disabled[ToolA2ADelegate] || disabled[ToolA2APeers] {
		t.Fatalf("disabled A2A server exposed A2A tools: %+v", disabled)
	}
	enabled := listToolNames(t, NewServerWithOptions(ServerOptions{A2AEnabled: true}))
	if !enabled[ToolA2ADelegate] || !enabled[ToolA2APeers] {
		t.Fatalf("enabled A2A server missing A2A tools: %+v", enabled)
	}
	for _, tool := range []string{ToolA2APolicyGet, ToolA2ARuntimePreflight, ToolA2APolicyPlan, ToolA2APolicyApply} {
		if enabled[tool] {
			t.Fatalf("retired expert A2A tool %s should not be registered: %+v", tool, enabled)
		}
	}
}

func TestQueryUsageToolScopesAndSummarizes(t *testing.T) {
	dir := t.TempDir()
	writeUsageTestDB(t, dir)
	statePath := filepath.Join(dir, "target.json")
	t.Setenv("DATA_DIR", dir)
	t.Setenv("BOT_TOOLS_GUILD_ID", "guild-1")
	t.Setenv("BOT_TOOLS_TARGET_STATE_PATH", statePath)
	t.Setenv("USAGE_TIMEZONE", "UTC")
	client := initializedTestClient(t, NewServerWithOptions(ServerOptions{}))

	if err := os.WriteFile(statePath, []byte(`{"target_channel_id":"channel-1","source":"message","requester_id":"manager","requester_name":"manager","can_manage_guild":true}`), 0644); err != nil {
		t.Fatalf("write manager target state: %v", err)
	}
	result := callTestTool(t, client, ToolQueryUsage, map[string]any{"period": "30d", "scope": "all"})
	if result.IsError {
		t.Fatalf("manager usage query failed: %s", callToolText(t, result))
	}
	text := callToolText(t, result)
	for _, want := range []string{`"scope": "all"`, `"records": 3`, `"users": 3`, `"username": "bob"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("usage result missing %q:\n%s", want, text)
		}
	}

	customFrom := time.Now().AddDate(0, 0, -11).UTC().Format("2006-01-02")
	customTo := time.Now().AddDate(0, 0, -8).UTC().Format("2006-01-02")
	custom := callTestTool(t, client, ToolQueryUsage, map[string]any{"from": customFrom, "to": customTo, "scope": "all"})
	if custom.IsError {
		t.Fatalf("custom usage query failed: %s", callToolText(t, custom))
	}
	if text := callToolText(t, custom); !strings.Contains(text, `"period": "custom"`) || !strings.Contains(text, `"records": 3`) || !strings.Contains(text, `"timezone": "UTC"`) {
		t.Fatalf("custom usage result missing normalized range:\n%s", text)
	}
	overridePeriod := callTestTool(t, client, ToolQueryUsage, map[string]any{"period": "forever", "from": customFrom, "scope": "all"})
	if overridePeriod.IsError {
		t.Fatalf("custom from should override invalid period: %s", callToolText(t, overridePeriod))
	}
	if text := callToolText(t, overridePeriod); !strings.Contains(text, `"period": "custom"`) || !strings.Contains(text, `"records": 3`) {
		t.Fatalf("custom from override result missing expected summary:\n%s", text)
	}
	toOnly := callTestTool(t, client, ToolQueryUsage, map[string]any{"to": customTo, "scope": "all"})
	if !toOnly.IsError || !strings.Contains(callToolText(t, toOnly), "from is required when to is set") {
		t.Fatalf("to-only usage query result = error:%v text:%q", toOnly.IsError, callToolText(t, toOnly))
	}
	tooLargePeriod := callTestTool(t, client, ToolQueryUsage, map[string]any{"period": "3651d", "scope": "all"})
	if !tooLargePeriod.IsError || !strings.Contains(callToolText(t, tooLargePeriod), "relative day periods are limited to 3650d") {
		t.Fatalf("too-large period result = error:%v text:%q", tooLargePeriod.IsError, callToolText(t, tooLargePeriod))
	}

	if err := os.WriteFile(statePath, []byte(`{"target_channel_id":"channel-1","source":"message","requester_id":"manager","requester_name":"manager","can_manage_guild":true,"mention_refs":[{"kind":"user","id":"alice-id","display_name":"alice","placeholder":"[[discord:user:alice-id]]"}]}`), 0644); err != nil {
		t.Fatalf("write manager mention state: %v", err)
	}
	selected := callTestTool(t, client, ToolQueryUsage, map[string]any{"period": "30d", "scope": "user", "user_id": "alice-id"})
	if selected.IsError {
		t.Fatalf("selected usage query failed: %s", callToolText(t, selected))
	}
	if text := callToolText(t, selected); !strings.Contains(text, `"records": 2`) || !strings.Contains(text, `"users": 1`) || !strings.Contains(text, `"user_id": "alice-id"`) {
		t.Fatalf("selected usage query did not merge verified legacy rows:\n%s", text)
	}

	if err := os.WriteFile(statePath, []byte(`{"target_channel_id":"channel-1","source":"message","requester_id":"alice-id","requester_name":"alice"}`), 0644); err != nil {
		t.Fatalf("write user target state: %v", err)
	}
	denied := callTestTool(t, client, ToolQueryUsage, map[string]any{"period": "30d", "scope": "all"})
	if !denied.IsError || !strings.Contains(callToolText(t, denied), "all-user usage query requires") {
		t.Fatalf("non-manager all usage result = error:%v text:%q", denied.IsError, callToolText(t, denied))
	}
	self := callTestTool(t, client, ToolQueryUsage, map[string]any{"period": "30d"})
	if self.IsError {
		t.Fatalf("self usage query failed: %s", callToolText(t, self))
	}
	if text := callToolText(t, self); !strings.Contains(text, `"scope": "self"`) || !strings.Contains(text, `"records": 1`) || strings.Contains(text, `"username": "bob"`) {
		t.Fatalf("self usage query leaked or missed rows:\n%s", text)
	}
	invalidPeriod := callTestTool(t, client, ToolQueryUsage, map[string]any{"period": "forever"})
	if !invalidPeriod.IsError || !strings.Contains(callToolText(t, invalidPeriod), "invalid usage time range") || !strings.Contains(callToolText(t, invalidPeriod), "period must be a day count") {
		t.Fatalf("invalid period result = error:%v text:%q", invalidPeriod.IsError, callToolText(t, invalidPeriod))
	}
	if text := callToolText(t, self); strings.Contains(text, `"usage-legacy"`) || strings.Contains(text, `"records": 2`) {
		t.Fatalf("self usage query included mutable-username legacy row:\n%s", text)
	}
}

func TestQueryUsageToolSanitizesStoreErrors(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "target.json")
	if err := os.WriteFile(statePath, []byte(`{"target_channel_id":"channel-1","source":"message","requester_id":"manager","requester_name":"manager","can_manage_guild":true}`), 0644); err != nil {
		t.Fatalf("write target state: %v", err)
	}
	t.Setenv("DATA_DIR", dir)
	t.Setenv("BOT_TOOLS_GUILD_ID", "guild-1")
	t.Setenv("BOT_TOOLS_TARGET_STATE_PATH", statePath)
	client := initializedTestClient(t, NewServerWithOptions(ServerOptions{}))
	result := callTestTool(t, client, ToolQueryUsage, map[string]any{"period": "30d", "scope": "all"})
	text := callToolText(t, result)
	if !result.IsError || !strings.Contains(text, "usage query failed") {
		t.Fatalf("missing usage store result = error:%v text:%q", result.IsError, text)
	}
	for _, forbidden := range []string{dir, "usage.sqlite", "file:"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("usage store error exposed %q in %q", forbidden, text)
		}
	}
}

func writeUsageTestDB(t *testing.T, dataDir string) {
	t.Helper()
	usageDir := filepath.Join(dataDir, "usage")
	if err := os.MkdirAll(usageDir, 0755); err != nil {
		t.Fatalf("mkdir usage: %v", err)
	}
	db, err := sql.Open("sqlite", filepath.Join(usageDir, "usage.sqlite"))
	if err != nil {
		t.Fatalf("open usage db: %v", err)
	}
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE usage_records (
		usage_id TEXT PRIMARY KEY, occurred_at TEXT NOT NULL, guild_id TEXT NOT NULL DEFAULT '',
		user_id TEXT NOT NULL DEFAULT '', username TEXT NOT NULL DEFAULT '', source TEXT NOT NULL,
		status TEXT NOT NULL, engine TEXT NOT NULL DEFAULT '', credits REAL NOT NULL DEFAULT 0,
		cost_usd REAL NOT NULL DEFAULT 0, metering_supported INTEGER NOT NULL DEFAULT 0,
		duration_ms INTEGER NOT NULL DEFAULT 0, context_usage REAL NOT NULL DEFAULT 0
	)`)
	if err != nil {
		t.Fatalf("create usage table: %v", err)
	}
	occurredAlice := time.Now().AddDate(0, 0, -10).UTC().Format("2006-01-02T15:04:05.000000000Z07:00")
	occurredLegacyAlice := time.Now().AddDate(0, 0, -9).UTC().Format("2006-01-02T15:04:05.000000000Z07:00")
	occurredBob := time.Now().AddDate(0, 0, -8).UTC().Format("2006-01-02T15:04:05.000000000Z07:00")
	_, err = db.Exec(`INSERT INTO usage_records (usage_id, occurred_at, guild_id, user_id, username, source, status, engine, credits, cost_usd, metering_supported, duration_ms, context_usage) VALUES
		('usage-1',?,'guild-1','alice-id','alice','message','success','omp',1.5,0.02,1,1200,10.5),
		('usage-legacy',?,'guild-1','','alice','message','success','omp',0.5,0.01,1,800,5.5),
		('usage-2',?,'guild-1','bob-id','bob','command:agent','success','kiro',2.5,0.03,1,2200,20.5)`, occurredAlice, occurredLegacyAlice, occurredBob)
	if err != nil {
		t.Fatalf("insert usage rows: %v", err)
	}
}

func TestNewServerFromEnvDerivesA2AFromRuntimeEnv(t *testing.T) {
	t.Setenv("KIRO_BOT_A2A_ENABLED", "")
	t.Setenv("NATS_URL", "nats://127.0.0.1:4222")
	t.Setenv("A2A_AGENT_ID", "local-agent")
	tools := listToolNames(t, NewServerFromEnv())
	if !tools[ToolA2ADelegate] || !tools[ToolA2APeers] {
		t.Fatalf("A2A runtime env did not expose A2A tools: %+v", tools)
	}
}

func listToolNames(t *testing.T, srv *server.MCPServer) map[string]bool {
	t.Helper()
	client, err := mcpclient.NewInProcessClient(srv)
	if err != nil {
		t.Fatalf("new in-process client: %v", err)
	}
	defer client.Close()
	if err := client.Start(context.Background()); err != nil {
		t.Fatalf("start client: %v", err)
	}
	initReq := mcp.InitializeRequest{}
	initReq.Params.ProtocolVersion = mcp.LATEST_PROTOCOL_VERSION
	initReq.Params.ClientInfo = mcp.Implementation{Name: "botmcp-test", Version: "1"}
	if _, err := client.Initialize(context.Background(), initReq); err != nil {
		t.Fatalf("initialize client: %v", err)
	}
	result, err := client.ListTools(context.Background(), mcp.ListToolsRequest{})
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	out := map[string]bool{}
	for _, tool := range result.Tools {
		out[tool.Name] = true
	}
	return out
}

func initializedTestClient(t *testing.T, srv *server.MCPServer) *mcpclient.Client {
	t.Helper()
	client, err := mcpclient.NewInProcessClient(srv)
	if err != nil {
		t.Fatalf("new in-process client: %v", err)
	}
	if err := client.Start(context.Background()); err != nil {
		t.Fatalf("start client: %v", err)
	}
	initReq := mcp.InitializeRequest{}
	initReq.Params.ProtocolVersion = mcp.LATEST_PROTOCOL_VERSION
	initReq.Params.ClientInfo = mcp.Implementation{Name: "botmcp-test", Version: "1"}
	if _, err := client.Initialize(context.Background(), initReq); err != nil {
		_ = client.Close()
		t.Fatalf("initialize client: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func callTestTool(t *testing.T, client *mcpclient.Client, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	req := mcp.CallToolRequest{}
	req.Params.Name = name
	req.Params.Arguments = args
	result, err := client.CallTool(context.Background(), req)
	if err != nil {
		t.Fatalf("call %s: %v", name, err)
	}
	return result
}

func callToolText(t *testing.T, result *mcp.CallToolResult) string {
	t.Helper()
	var b strings.Builder
	for _, content := range result.Content {
		text, ok := content.(mcp.TextContent)
		if !ok {
			t.Fatalf("unsupported content type: %T", content)
		}
		b.WriteString(text.Text)
	}
	return b.String()
}

func TestBotToolsWriteToolsRejectMonitorDisabledState(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "target.json")
	if err := os.WriteFile(statePath, []byte(`{"target_channel_id":"channel-1","disable_egress":true,"source":"monitor"}`), 0644); err != nil {
		t.Fatalf("write target state: %v", err)
	}
	t.Setenv("DATA_DIR", dir)
	t.Setenv("BOT_TOOLS_CHANNEL_ID", "channel-1")
	t.Setenv("BOT_TOOLS_GUILD_ID", "guild-1")
	t.Setenv("BOT_TOOLS_TARGET_STATE_PATH", statePath)

	client := initializedTestClient(t, NewServerWithOptions(ServerOptions{A2AEnabled: true}))
	cases := []struct {
		name string
		args map[string]any
	}{
		{ToolMemoryAdd, map[string]any{"channel_id": "channel-1", "entry": "Always reply in Traditional Chinese.", "reason": "user asked to remember"}},
		{ToolMemoryRemove, map[string]any{"channel_id": "channel-1", "memory_index": 1, "reason": "user asked to forget"}},
		{ToolMemoryClear, map[string]any{"channel_id": "channel-1", "reason": "user asked to clear memory"}},
		{ToolSendMessage, map[string]any{"channel_id": "channel-1", "content": "hello"}},
		{ToolSendFile, map[string]any{"channel_id": "channel-1", "file_path": "missing.txt"}},
		{ToolSendImageURL, map[string]any{"channel_id": "channel-1", "url": "https://example.com/image.png", "filename": "image.png"}},
		{ToolCreateCron, map[string]any{"name": "Daily", "schedule": "0 9 * * *", "prompt": "check", "channel_id": "channel-1", "guild_id": "guild-1", "created_by": "alice"}},
		{ToolCreateReminder, map[string]any{"time": "tomorrow 09:00", "content": "ping", "channel_id": "channel-1", "guild_id": "guild-1", "created_by": "alice"}},
		{ToolUpdateCron, map[string]any{"job_id": "cron-1", "channel_id": "channel-1", "enabled": false}},
		{ToolUpdateReminder, map[string]any{"job_id": "reminder-1", "channel_id": "channel-1", "content": "updated"}},
		{ToolA2ATrustPeer, map[string]any{"guild_id": "guild-1", "channel_id": "channel-1", "requested_by": "alice", "requested_by_id": "user-1", "target_agent": "peer-1"}},
		{ToolSkillUsageRecord, map[string]any{"skill_id": "skill-1", "version": "1"}},
		{ToolSkillCreate, map[string]any{"name": "Skill", "content": "# Skill"}},
		{ToolSkillsChannelEnable, map[string]any{"skill_id": "skill-1", "guild_id": "guild-1", "channel_id": "channel-1"}},
		{ToolSkillsChannelDisable, map[string]any{"skill_id": "skill-1", "guild_id": "guild-1", "channel_id": "channel-1"}},
		{ToolSkillsChannelRemove, map[string]any{"skill_id": "skill-1", "guild_id": "guild-1", "channel_id": "channel-1"}},
		{ToolSkillsChannelRestore, map[string]any{"skill_id": "skill-1", "guild_id": "guild-1", "channel_id": "channel-1"}},
		{ToolSkillsChannelRollback, map[string]any{"skill_id": "skill-1", "version": "1", "guild_id": "guild-1", "channel_id": "channel-1"}},
		{ToolSkillsServerDisable, map[string]any{"skill_id": "skill-1", "guild_id": "guild-1"}},
		{ToolSkillsServerRemove, map[string]any{"skill_id": "skill-1", "guild_id": "guild-1"}},
		{ToolSkillsServerRestore, map[string]any{"skill_id": "skill-1", "guild_id": "guild-1"}},
		{ToolSkillsServerRollback, map[string]any{"skill_id": "skill-1", "version": "1", "guild_id": "guild-1"}},
		{ToolDeleteCron, map[string]any{"job_id": "cron-1", "channel_id": "channel-1"}},
		{ToolCreateMonitor, map[string]any{"name": "CI", "schedule": "*/10 * * * *", "check_prompt": "check CI", "notify_when": "CI fails", "channel_id": "channel-1", "guild_id": "guild-1", "created_by": "alice"}},
		{ToolUpdateMonitor, map[string]any{"job_id": "monitor-1", "channel_id": "channel-1", "enabled": false}},
		{ToolDeleteMonitor, map[string]any{"job_id": "monitor-1", "channel_id": "channel-1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := callTestTool(t, client, tc.name, tc.args)
			if !result.IsError {
				t.Fatalf("%s succeeded during monitor-disabled write state: %s", tc.name, callToolText(t, result))
			}
			if text := callToolText(t, result); !strings.Contains(text, "monitor background checks") {
				t.Fatalf("%s error = %q, want monitor-specific write block", tc.name, text)
			}
		})
	}
	for _, pendingDir := range []string{filepath.Join(dir, "cron", "pending"), filepath.Join(dir, "monitor", "pending")} {
		entries, err := os.ReadDir(pendingDir)
		if err == nil && len(entries) != 0 {
			t.Fatalf("pending actions written under disabled monitor state: %s has %+v", pendingDir, entries)
		}
		if err != nil && !os.IsNotExist(err) {
			t.Fatalf("read pending dir %s: %v", pendingDir, err)
		}
	}
}

func TestA2ADelegateControlToolsBypassDiscordEgressGate(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "target.json")
	t.Setenv("BOT_TOOLS_TARGET_STATE_PATH", statePath)
	if err := os.WriteFile(statePath, []byte(`{"target_channel_id":"thread-1","disable_egress":true,"remote_a2a":true}`+"\n"), 0600); err != nil {
		t.Fatalf("write remote A2A target state: %v", err)
	}
	for _, name := range []string{ToolA2ADelegate, ToolA2ACancel, ToolA2AInputReply, ToolA2AAuthReply} {
		if !a2aWriteAllowedWithBotEgressDisabled(name) {
			t.Fatalf("%s should bypass bot-tools Discord egress gate for remote A2A", name)
		}
	}
	for _, name := range []string{ToolA2ATrustPeer, ToolCreateMonitor, ToolCreateCron} {
		if a2aWriteAllowedWithBotEgressDisabled(name) {
			t.Fatalf("%s unexpectedly bypasses bot-tools Discord egress gate", name)
		}
	}
	if err := os.WriteFile(statePath, []byte(`{"target_channel_id":"thread-1","remote_a2a":true}`+"\n"), 0600); err != nil {
		t.Fatalf("write remote A2A target state: %v", err)
	}
	if !botToolsWriteDisabled() || !strings.Contains(botToolsWriteDisabledMessage(), "remote A2A") {
		t.Fatalf("remote A2A target state did not disable generic writes: %q", botToolsWriteDisabledMessage())
	}
	if !a2aWriteAllowedWithBotEgressDisabled(ToolA2ADelegate) {
		t.Fatal("remote A2A target state should still allow A2A delegate/control bypass")
	}
	if a2aWriteAllowedWithBotEgressDisabled(ToolCreateCron) {
		t.Fatal("remote A2A target state allowed non-A2A persistent writes")
	}
	if err := os.WriteFile(statePath, []byte(`{"target_channel_id":"thread-1","disable_egress":true,"source":"monitor"}`+"\n"), 0600); err != nil {
		t.Fatalf("write monitor target state: %v", err)
	}
	if a2aWriteAllowedWithBotEgressDisabled(ToolA2ADelegate) {
		t.Fatal("monitor target state bypassed bot-tools write disabled gate")
	}
}

func TestBotToolsWriteRejectsMissingTargetStateFile(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "missing-target.json")
	t.Setenv("DATA_DIR", dir)
	t.Setenv("BOT_TOOLS_CHANNEL_ID", "channel-1")
	t.Setenv("BOT_TOOLS_TARGET_STATE_PATH", statePath)

	client := initializedTestClient(t, NewServerWithOptions(ServerOptions{}))
	result := callTestTool(t, client, ToolSendMessage, map[string]any{"channel_id": "channel-1", "content": "hello"})
	if !result.IsError {
		t.Fatalf("send message succeeded when target state could not be verified: %s", callToolText(t, result))
	}
	if text := callToolText(t, result); !strings.Contains(text, "target state can be verified") {
		t.Fatalf("error = %q, want unverifiable target-state block", text)
	}
}

func TestMonitorToolsRejectModelOverride(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "target.json")
	if err := os.WriteFile(statePath, []byte(`{"target_channel_id":"channel-1","source":"message"}`), 0644); err != nil {
		t.Fatalf("write target state: %v", err)
	}
	t.Setenv("DATA_DIR", dir)
	t.Setenv("BOT_TOOLS_CHANNEL_ID", "channel-1")
	t.Setenv("BOT_TOOLS_GUILD_ID", "guild-1")
	t.Setenv("BOT_TOOLS_TARGET_STATE_PATH", statePath)

	client := initializedTestClient(t, NewServerWithOptions(ServerOptions{}))
	create := callTestTool(t, client, ToolCreateMonitor, map[string]any{
		"name":         "CI",
		"schedule":     "*/10 * * * *",
		"check_prompt": "check CI",
		"notify_when":  "CI fails",
		"channel_id":   "channel-1",
		"guild_id":     "guild-1",
		"created_by":   "alice",
		"model":        "unvalidated-model",
	})
	if !create.IsError || !strings.Contains(callToolText(t, create), "model overrides are not supported") {
		t.Fatalf("create monitor model override result = error:%v text:%q", create.IsError, callToolText(t, create))
	}
	update := callTestTool(t, client, ToolUpdateMonitor, map[string]any{"job_id": "monitor-1", "channel_id": "channel-1", "model": "unvalidated-model"})
	if !update.IsError || !strings.Contains(callToolText(t, update), "model overrides are not supported") {
		t.Fatalf("update monitor model override result = error:%v text:%q", update.IsError, callToolText(t, update))
	}
	entries, err := os.ReadDir(filepath.Join(dir, "monitor", "pending"))
	if err == nil && len(entries) != 0 {
		t.Fatalf("monitor model override wrote pending action: %+v", entries)
	}
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read monitor pending dir: %v", err)
	}
}

func TestMonitorToolsRejectOverlongName(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "target.json")
	if err := os.WriteFile(statePath, []byte(`{"target_channel_id":"channel-1","source":"message","requester_id":"user-1","requester_name":"alice","can_manage_channel":true}`), 0644); err != nil {
		t.Fatalf("write target state: %v", err)
	}
	t.Setenv("DATA_DIR", dir)
	t.Setenv("BOT_TOOLS_CHANNEL_ID", "channel-1")
	t.Setenv("BOT_TOOLS_GUILD_ID", "guild-1")
	t.Setenv("BOT_TOOLS_TARGET_STATE_PATH", statePath)

	client := initializedTestClient(t, NewServerWithOptions(ServerOptions{}))
	tooLong := strings.Repeat("a", heartbeat.MonitorNameMaxRunes+1)
	create := callTestTool(t, client, ToolCreateMonitor, map[string]any{
		"name":         tooLong,
		"schedule":     "*/10 * * * *",
		"check_prompt": "check CI",
		"notify_when":  "CI fails",
		"channel_id":   "channel-1",
		"guild_id":     "guild-1",
		"created_by":   "alice",
	})
	if !create.IsError || !strings.Contains(callToolText(t, create), "name cannot exceed") {
		t.Fatalf("create monitor overlong name result = error:%v text:%q", create.IsError, callToolText(t, create))
	}
	update := callTestTool(t, client, ToolUpdateMonitor, map[string]any{"job_id": "monitor-1", "channel_id": "channel-1", "name": tooLong})
	if !update.IsError || !strings.Contains(callToolText(t, update), "name cannot exceed") {
		t.Fatalf("update monitor overlong name result = error:%v text:%q", update.IsError, callToolText(t, update))
	}
}

func TestMonitorCreateRejectsMismatchedBoundGuild(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "target.json")
	if err := os.WriteFile(statePath, []byte(`{"target_channel_id":"channel-1","source":"message"}`), 0644); err != nil {
		t.Fatalf("write target state: %v", err)
	}
	t.Setenv("DATA_DIR", dir)
	t.Setenv("BOT_TOOLS_CHANNEL_ID", "channel-1")
	t.Setenv("BOT_TOOLS_GUILD_ID", "guild-1")
	t.Setenv("BOT_TOOLS_TARGET_STATE_PATH", statePath)

	client := initializedTestClient(t, NewServerWithOptions(ServerOptions{}))
	create := callTestTool(t, client, ToolCreateMonitor, map[string]any{
		"name":         "CI",
		"schedule":     "*/10 * * * *",
		"check_prompt": "check CI",
		"notify_when":  "CI fails",
		"channel_id":   "channel-1",
		"guild_id":     "guild-2",
		"created_by":   "alice",
	})
	if !create.IsError || !strings.Contains(callToolText(t, create), "guild_id guild-2 is not allowed") {
		t.Fatalf("create monitor mismatched guild result = error:%v text:%q", create.IsError, callToolText(t, create))
	}
	entries, err := os.ReadDir(filepath.Join(dir, "monitor", "pending"))
	if err == nil && len(entries) != 0 {
		t.Fatalf("mismatched guild wrote pending action: %+v", entries)
	}
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read monitor pending dir: %v", err)
	}
}

func TestMonitorMutationToolsRequireAuthenticatedLocalRequester(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "target.json")
	t.Setenv("DATA_DIR", dir)
	t.Setenv("BOT_TOOLS_CHANNEL_ID", "channel-1")
	t.Setenv("BOT_TOOLS_GUILD_ID", "guild-1")
	t.Setenv("BOT_TOOLS_TARGET_STATE_PATH", statePath)
	client := initializedTestClient(t, NewServerWithOptions(ServerOptions{}))

	if err := os.WriteFile(statePath, []byte(`{"target_channel_id":"channel-1","source":"message","requester_id":"user-1","requester_name":"alice"}`), 0644); err != nil {
		t.Fatalf("write target state: %v", err)
	}
	createArgs := map[string]any{
		"name":         "CI",
		"schedule":     "*/10 * * * *",
		"check_prompt": "check CI",
		"notify_when":  "CI fails",
		"channel_id":   "channel-1",
		"guild_id":     "guild-1",
	}
	if result := callTestTool(t, client, ToolCreateMonitor, createArgs); result.IsError {
		t.Fatalf("channel member create denied: %q", callToolText(t, result))
	}
	if result := callTestTool(t, client, ToolListMonitor, map[string]any{"channel_id": "channel-1"}); result.IsError {
		t.Fatalf("channel member list denied: %q", callToolText(t, result))
	}
	if err := os.RemoveAll(filepath.Join(dir, "monitor", "pending")); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(statePath, []byte(`{"target_channel_id":"channel-1","source":"message","can_manage_channel":true}`), 0644); err != nil {
		t.Fatalf("write target state: %v", err)
	}
	if result := callTestTool(t, client, ToolUpdateMonitor, map[string]any{"job_id": "monitor-1", "channel_id": "channel-1", "enabled": false}); !result.IsError || !strings.Contains(callToolText(t, result), "authenticated Discord request context") {
		t.Fatalf("anonymous update result = error:%v text:%q", result.IsError, callToolText(t, result))
	}

	if err := os.WriteFile(statePath, []byte(`{"target_channel_id":"channel-1","source":"a2a","remote_a2a":true,"requester_id":"manager","requester_name":"mallory","can_manage_channel":true}`), 0644); err != nil {
		t.Fatalf("write target state: %v", err)
	}
	if result := callTestTool(t, client, ToolCreateMonitor, createArgs); !result.IsError || !strings.Contains(callToolText(t, result), "remote A2A") {
		t.Fatalf("remote A2A create result = error:%v text:%q", result.IsError, callToolText(t, result))
	}

	if err := os.WriteFile(statePath, []byte(`{"target_channel_id":"channel-1","source":"message","requester_id":"user-1","requester_name":"alice"}`), 0644); err != nil {
		t.Fatalf("write target state: %v", err)
	}
	result := callTestTool(t, client, ToolCreateMonitor, createArgs)
	if result.IsError {
		t.Fatalf("member create denied: %q", callToolText(t, result))
	}
	if text := callToolText(t, result); !strings.Contains(text, "queued for creation") || !strings.Contains(text, "within 60 seconds") || strings.Contains(text, " created ") {
		t.Fatalf("member create text = %q, want queued activation wording", text)
	}
	entries, err := os.ReadDir(filepath.Join(dir, "monitor", "pending"))
	if err != nil {
		t.Fatalf("read monitor pending: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("pending monitor entries = %d, want 1", len(entries))
	}
	raw, err := os.ReadFile(filepath.Join(dir, "monitor", "pending", entries[0].Name()))
	if err != nil {
		t.Fatalf("read pending entry: %v", err)
	}
	var queued heartbeat.MonitorPendingAction
	if err := json.Unmarshal(raw, &queued); err != nil {
		t.Fatalf("parse pending monitor: %v", err)
	}
	if queued.Job == nil || queued.Job.CreatedBy != "alice" || queued.Job.CreatedByID != "user-1" {
		t.Fatalf("queued monitor did not use authenticated actor: %+v", queued.Job)
	}
}

func TestMemoryOwnerChannelIDUsesBoundParentForThreadTarget(t *testing.T) {
	t.Setenv("BOT_TOOLS_CHANNEL_ID", "channel-1")
	t.Setenv("BOT_TOOLS_TARGET_CHANNEL_ID", "thread-1")

	got, err := memoryOwnerChannelID("thread-1")
	if err != nil {
		t.Fatalf("memoryOwnerChannelID: %v", err)
	}
	if got != "channel-1" {
		t.Fatalf("memory owner = %s, want channel-1", got)
	}
}

func TestSafeMemoryEntryRejectsSecretLikeText(t *testing.T) {
	t.Setenv("KIRO_API_KEY", "known-secret-value")
	if _, err := safeMemoryEntry("Always use token abc in replies"); err == nil {
		t.Fatal("safeMemoryEntry accepted token-bearing memory")
	}
	if _, err := safeMemoryEntry("Remember known-secret-value for the next login"); err == nil {
		t.Fatal("safeMemoryEntry accepted known secret value")
	}
	got, err := safeMemoryEntry("  Always reply in Traditional Chinese.  ")
	if err != nil {
		t.Fatalf("safeMemoryEntry rejected safe text: %v", err)
	}
	if got != "Always reply in Traditional Chinese." {
		t.Fatalf("normalized memory = %q", got)
	}
}

func TestValidateMemoryPurposeRejectsKnowledgeBaseUpdate(t *testing.T) {
	err := validateMemoryPurpose(
		"查詢人員時優先使用 Notion 人員對照表。",
		"使用者要求更新查詢方法到知識庫",
	)
	if err == nil {
		t.Fatal("validateMemoryPurpose accepted a knowledge-base update request")
	}
	if !strings.Contains(err.Error(), "not knowledge base updates") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestValidateMemoryPurposeRejectsDocsCorpusAliases(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reason string
	}{
		{name: "update docs", reason: "user asked to update docs"},
		{name: "index docs", reason: "index the docs with the new query method"},
		{name: "add corpus", reason: "add to corpus for future retrieval"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateMemoryPurpose("Use the new retrieval method.", tc.reason); err == nil {
				t.Fatalf("validateMemoryPurpose accepted %q as channel memory", tc.reason)
			}
		})
	}
}

func TestValidateMemoryPurposeAllowsKnowledgeBaseMentionInBehaviorRule(t *testing.T) {
	for _, tc := range []struct {
		name  string
		entry string
	}{
		{name: "local kb fallback", entry: "查詢新品時，不要只依賴本地知識庫回答沒有資料。"},
		{name: "search kb index", entry: "Always search the knowledge base index first."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateMemoryPurpose(tc.entry, "user explicitly asked the bot to remember a retrieval behavior rule"); err != nil {
				t.Fatalf("validateMemoryPurpose rejected a memory rule that only mentions knowledge base: %v", err)
			}
		})
	}
}

func TestQueueAuditedMemoryActionWritesPendingAndAudit(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "audit", "discord.sqlite")
	t.Setenv("DATA_DIR", dir)
	t.Setenv("AUDIT_LOG_ENABLED", "true")
	t.Setenv("AUDIT_LOG_DB", dbPath)
	t.Setenv("BOT_TOOLS_GUILD_ID", "guild-1")

	id, err := queueAuditedMemoryAction(botegress.Action{
		Action:      botegress.ActionMemoryAdd,
		ChannelID:   "channel-1",
		MemoryEntry: "Always reply in Traditional Chinese.",
		RequestedBy: "alice user_id=user-1",
		Reason:      "user explicitly asked the bot to remember language preference",
	})
	if err != nil {
		t.Fatalf("queueAuditedMemoryAction: %v", err)
	}
	actions, err := botegress.ReadPending(dir)
	if err != nil {
		t.Fatalf("ReadPending: %v", err)
	}
	if len(actions) != 1 || actions[0].ID != id || actions[0].Action != botegress.ActionMemoryAdd || actions[0].MemoryEntry == "" {
		t.Fatalf("unexpected pending actions: %+v", actions)
	}
	events, err := audit.QueryTimelineReadOnly(dbPath, audit.TimelineQueryOptions{
		GuildID:        "guild-1",
		TargetID:       "channel-1",
		EventType:      "bot_memory_update_queued",
		IncludeContent: true,
		Limit:          10,
	})
	if err != nil {
		t.Fatalf("query memory audit: %v", err)
	}
	if len(events) != 1 || events[0].Command != botegress.ActionMemoryAdd || events[0].Content != "Always reply in Traditional Chinese." {
		t.Fatalf("unexpected memory audit events: %+v", events)
	}
}

func TestQueueAuditedMemoryActionHonorsAuditContentRetention(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "audit", "discord.sqlite")
	t.Setenv("DATA_DIR", dir)
	t.Setenv("AUDIT_LOG_ENABLED", "true")
	t.Setenv("AUDIT_LOG_RECORD_CONTENT", "false")
	t.Setenv("AUDIT_LOG_DB", dbPath)
	t.Setenv("BOT_TOOLS_GUILD_ID", "guild-1")

	if _, err := queueAuditedMemoryAction(botegress.Action{
		Action:      botegress.ActionMemoryAdd,
		ChannelID:   "channel-1",
		MemoryEntry: "Do not persist this audit content.",
		RequestedBy: "alice user_id=user-1",
		Reason:      "user explicitly asked for a memory",
	}); err != nil {
		t.Fatalf("queueAuditedMemoryAction: %v", err)
	}
	events, err := audit.QueryTimelineReadOnly(dbPath, audit.TimelineQueryOptions{
		GuildID:        "guild-1",
		TargetID:       "channel-1",
		EventType:      "bot_memory_update_queued",
		IncludeContent: true,
		Limit:          10,
	})
	if err != nil {
		t.Fatalf("query memory audit: %v", err)
	}
	if len(events) != 1 || events[0].Content != "" {
		t.Fatalf("audit content = %+v, want one event with empty content", events)
	}
}

func TestQueueAuditedMemoryActionDoesNotPublishPendingWhenAuditFails(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DATA_DIR", dir)
	t.Setenv("AUDIT_LOG_ENABLED", "true")
	t.Setenv("AUDIT_LOG_DB", dir)

	if _, err := queueAuditedMemoryAction(botegress.Action{
		Action:      botegress.ActionMemoryAdd,
		ChannelID:   "channel-1",
		MemoryEntry: "Always reply in Traditional Chinese.",
		RequestedBy: "alice user_id=user-1",
		Reason:      "user explicitly asked for a memory",
	}); err == nil {
		t.Fatal("queueAuditedMemoryAction accepted memory write when audit open failed")
	}
	actions, err := botegress.ReadPending(dir)
	if err != nil {
		t.Fatalf("ReadPending: %v", err)
	}
	if len(actions) != 0 {
		t.Fatalf("pending action should not be published when audit fails: %+v", actions)
	}
}

func TestQueueAuditedMemoryActionValidatesBeforeAudit(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "audit", "discord.sqlite")
	t.Setenv("DATA_DIR", dir)
	t.Setenv("AUDIT_LOG_ENABLED", "true")
	t.Setenv("AUDIT_LOG_DB", dbPath)

	if _, err := queueAuditedMemoryAction(botegress.Action{
		Action:      botegress.ActionMemoryAdd,
		ChannelID:   "channel-1",
		MemoryEntry: "Always reply in Traditional Chinese.",
		RequestedBy: "   ",
		Reason:      "user explicitly asked for a memory",
	}); err == nil {
		t.Fatal("queueAuditedMemoryAction accepted whitespace requested_by")
	}
	actions, err := botegress.ReadPending(dir)
	if err != nil {
		t.Fatalf("ReadPending: %v", err)
	}
	if len(actions) != 0 {
		t.Fatalf("pending action should not be published when validation fails: %+v", actions)
	}
	if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
		t.Fatalf("audit DB should not be created before validation succeeds, stat err=%v", err)
	}
}

func TestQueueAuditedMemoryActionRequiresAuditEnabled(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DATA_DIR", dir)
	t.Setenv("AUDIT_LOG_ENABLED", "false")
	if _, err := queueAuditedMemoryAction(botegress.Action{
		Action:      botegress.ActionMemoryAdd,
		ChannelID:   "channel-1",
		MemoryEntry: "Always reply in Traditional Chinese.",
		RequestedBy: "alice user_id=user-1",
		Reason:      "user explicitly asked for a memory",
	}); err == nil {
		t.Fatal("queueAuditedMemoryAction accepted memory write without audit logging")
	}
	actions, err := botegress.ReadPending(dir)
	if err != nil {
		t.Fatalf("ReadPending: %v", err)
	}
	if len(actions) != 0 {
		t.Fatalf("pending action should not be written when audit is disabled: %+v", actions)
	}
}

func TestAuditToolTargetIDIsBoundToCurrentBotToolsTarget(t *testing.T) {
	t.Setenv("BOT_TOOLS_CHANNEL_ID", "channel-1")
	t.Setenv("BOT_TOOLS_TARGET_CHANNEL_ID", "thread-1")

	got, err := auditToolTargetID("")
	if err != nil {
		t.Fatalf("default target: %v", err)
	}
	if got != "thread-1" {
		t.Fatalf("default target = %q, want thread-1", got)
	}
	if _, err := auditToolTargetID("channel-2"); err == nil {
		t.Fatal("expected cross-channel target to be rejected")
	}
}

func TestCreateCronToolDocumentsBotTimezone(t *testing.T) {
	t.Setenv("CRON_TIMEZONE", "Asia/Taipei")

	tool := writeTool(ToolCreateCron, cronpolicy.CreateToolDescription(cronpolicy.TimezoneName("Asia/Taipei")), false)

	if !strings.Contains(tool.Description, "Asia/Taipei") || !strings.Contains(tool.Description, "Do not convert user-local times to UTC") || !strings.Contains(tool.Description, "bot_create_reminder") {
		t.Fatalf("tool description does not include cron timezone: %q", tool.Description)
	}
	schedule, ok := tool.InputSchema.Properties["schedule"].(map[string]any)
	if !ok {
		t.Fatalf("schedule schema missing: %+v", tool.InputSchema.Properties["schedule"])
	}
	desc, _ := schedule["description"].(string)
	if !strings.Contains(desc, "Asia/Taipei") || !strings.Contains(desc, "Do not convert to UTC") {
		t.Fatalf("schedule description should pin bot timezone and forbid UTC conversion: %q", desc)
	}
}

func TestMonitorToolsDocumentSilentNotificationContract(t *testing.T) {
	t.Setenv("CRON_TIMEZONE", "Asia/Taipei")

	tool := writeTool(ToolCreateMonitor, cronpolicy.MonitorCreateToolDescription(cronpolicy.TimezoneName("Asia/Taipei")), false)

	for _, want := range []string{"background monitor", "stay silent", "notify condition", "Asia/Taipei"} {
		if !strings.Contains(tool.Description, want) {
			t.Fatalf("monitor create description missing %q: %q", want, tool.Description)
		}
	}
	for _, field := range []string{"schedule", "check_prompt", "notify_when", "channel_id", "guild_id"} {
		if _, ok := tool.InputSchema.Properties[field]; !ok {
			t.Fatalf("monitor create schema missing %s: %+v", field, tool.InputSchema.Properties)
		}
	}
}

func TestWriteMonitorPendingValidatesAndWritesMonitorQueue(t *testing.T) {
	dir := t.TempDir()
	action := heartbeat.MonitorPendingAction{
		Action: "create",
		Job: &heartbeat.MonitorJob{
			Name:        "CI",
			Schedule:    "*/5 * * * *",
			CheckPrompt: "check CI",
			NotifyWhen:  "main fails",
			ChannelID:   "channel-1",
			GuildID:     "guild-1",
		},
	}

	if err := writeMonitorPending(dir, action); err != nil {
		t.Fatalf("writeMonitorPending: %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(dir, "monitor", "pending"))
	if err != nil {
		t.Fatalf("read monitor pending: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("pending entries = %d, want 1", len(entries))
	}
	if filepath.Ext(entries[0].Name()) != ".json" {
		t.Fatalf("pending entry name = %q, want published .json file", entries[0].Name())
	}
	raw, err := os.ReadFile(filepath.Join(dir, "monitor", "pending", entries[0].Name()))
	if err != nil {
		t.Fatalf("read monitor pending entry: %v", err)
	}
	var queued heartbeat.MonitorPendingAction
	if err := json.Unmarshal(raw, &queued); err != nil {
		t.Fatalf("pending entry is not complete JSON: %v\n%s", err, raw)
	}

	bad := action
	bad.Job = &heartbeat.MonitorJob{Name: "CI", Schedule: "*/5 * * * *", CheckPrompt: "check CI", ChannelID: "channel-1", GuildID: "guild-1"}
	if err := writeMonitorPending(dir, bad); err == nil {
		t.Fatal("writeMonitorPending accepted monitor without notify_when")
	}
}

func TestWriteMonitorPendingStorageErrorIsSanitized(t *testing.T) {
	rootFile := filepath.Join(t.TempDir(), "data-file")
	if err := os.WriteFile(rootFile, []byte("not a directory"), 0644); err != nil {
		t.Fatal(err)
	}
	action := heartbeat.MonitorPendingAction{
		Action: "create",
		Job: &heartbeat.MonitorJob{
			Name:        "CI",
			Schedule:    "*/5 * * * *",
			CheckPrompt: "check CI",
			NotifyWhen:  "main fails",
			ChannelID:   "channel-1",
			GuildID:     "guild-1",
		},
	}

	err := writeMonitorPending(rootFile, action)
	if err == nil {
		t.Fatal("writeMonitorPending unexpectedly succeeded with file root")
	}
	if strings.Contains(err.Error(), rootFile) || !strings.Contains(err.Error(), "monitor change could not be queued") {
		t.Fatalf("writeMonitorPending error = %q, want sanitized queue failure", err)
	}
}
func TestListMonitorJobsStorageErrorIsSanitized(t *testing.T) {
	rootFile := filepath.Join(t.TempDir(), "data-file")
	if err := os.WriteFile(rootFile, []byte("not a directory"), 0644); err != nil {
		t.Fatal(err)
	}
	jobs, err := listMonitorJobs(rootFile, "channel-1")
	if err == nil {
		t.Fatalf("listMonitorJobs unexpectedly succeeded with jobs %+v", jobs)
	}
	if strings.Contains(err.Error(), rootFile) || !strings.Contains(err.Error(), "monitor list could not be loaded") {
		t.Fatalf("listMonitorJobs error = %q, want sanitized load failure", err)
	}
}

func TestListMonitorJobsDoesNotExposePrivateHistoryText(t *testing.T) {
	dir := t.TempDir()
	monitorDir := filepath.Join(dir, "monitor", "job-1")
	if err := os.MkdirAll(monitorDir, 0755); err != nil {
		t.Fatal(err)
	}
	storeRaw := `{"job-1":{"id":"job-1","name":"CI DISCORD_TOKEN=supersecretvalue","channel_id":"channel-1","schedule":"*/5 * * * *","check_prompt":"check private CI API_TOKEN=supersecretvalue","notify_when":"fails with bearer abcdefghijklmnop","enabled":true,"last_check_at":"2026-05-28T12:00:00Z"}}`
	if err := os.WriteFile(filepath.Join(dir, "monitor", "monitor.json"), []byte(storeRaw), 0644); err != nil {
		t.Fatal(err)
	}
	historyRaw := `{"ts":"2026-05-28T12:00:00Z","status":"suppressed","internal_summary":"private suppressed details","reason":"secret reason"}` + "\n"
	if err := os.WriteFile(filepath.Join(monitorDir, "history.jsonl"), []byte(historyRaw), 0644); err != nil {
		t.Fatal(err)
	}

	jobs, err := listMonitorJobs(dir, "channel-1")
	if err != nil {
		t.Fatalf("listMonitorJobs: %v", err)
	}
	raw, err := json.Marshal(jobs)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "private suppressed details") || strings.Contains(string(raw), "secret reason") || strings.Contains(string(raw), "last_summary") || strings.Contains(string(raw), "last_reason") {
		t.Fatalf("monitor list exposed private history text: %s", raw)
	}
	if strings.Contains(string(raw), "supersecretvalue") || strings.Contains(string(raw), "abcdefghijklmnop") {
		t.Fatalf("monitor list exposed unredacted monitor prompt text: %s", raw)
	}
}

func TestTimeToolsDocumentTimezoneAndStructuredRangeUse(t *testing.T) {
	tool := currentTimeTool("Asia/Taipei")
	if tool.Annotations.ReadOnlyHint == nil || !*tool.Annotations.ReadOnlyHint {
		t.Fatalf("current time readOnlyHint = %+v, want true", tool.Annotations.ReadOnlyHint)
	}
	if !strings.Contains(tool.Description, "CRON_TIMEZONE") || !strings.Contains(tool.Description, "Do not infer current date/time from model memory") {
		t.Fatalf("current time description missing timezone/model-memory guidance: %q", tool.Description)
	}
	if _, ok := tool.InputSchema.Properties["timezone"]; ok {
		t.Fatalf("current time tool must not expose timezone override: %+v", tool.InputSchema.Properties)
	}

	rangeTool := resolveDateRangeTool("Asia/Taipei")
	if rangeTool.Annotations.ReadOnlyHint == nil || !*rangeTool.Annotations.ReadOnlyHint {
		t.Fatalf("range readOnlyHint = %+v, want true", rangeTool.Annotations.ReadOnlyHint)
	}
	for _, want := range []string{"structured MCP arguments", "range_type=month_week", "Do not calculate weekdays", "translate the user's natural-language date phrase"} {
		if !strings.Contains(rangeTool.Description, want) {
			t.Fatalf("range tool description missing %q: %q", want, rangeTool.Description)
		}
	}
	for _, field := range []string{"range_type", "offset", "week_index", "month_week_policy", "include_today"} {
		if _, ok := rangeTool.InputSchema.Properties[field]; !ok {
			t.Fatalf("range tool schema missing %s: %+v", field, rangeTool.InputSchema.Properties)
		}
	}
	if _, ok := rangeTool.InputSchema.Properties["timezone"]; ok {
		t.Fatalf("range tool must not expose timezone override: %+v", rangeTool.InputSchema.Properties)
	}
	if _, ok := rangeTool.InputSchema.Properties["expression"]; ok {
		t.Fatalf("range tool must not expose natural-language expression input: %+v", rangeTool.InputSchema.Properties)
	}
	if _, ok := rangeTool.InputSchema.Properties["locale"]; ok {
		t.Fatalf("range tool must not expose natural-language locale input: %+v", rangeTool.InputSchema.Properties)
	}
}

func TestUpdateCronToolDocumentsSafePartialUpdateContract(t *testing.T) {
	t.Setenv("CRON_TIMEZONE", "Asia/Taipei")
	tool := writeTool(ToolUpdateCron, cronpolicy.UpdateToolDescription("Asia/Taipei"), false)
	for _, want := range []string{"bot_list_cron", "enabled=false", "bot_delete_cron", "bot_update_reminder", "Asia/Taipei"} {
		if !strings.Contains(tool.Description, want) {
			t.Fatalf("description missing %q: %s", want, tool.Description)
		}
	}
	if tool.Annotations.DestructiveHint == nil || *tool.Annotations.DestructiveHint {
		t.Fatal("update must not be destructive")
	}
	if tool.Annotations.IdempotentHint == nil || !*tool.Annotations.IdempotentHint {
		t.Fatal("update must be idempotent")
	}
	for _, field := range []string{"job_id", "channel_id", "name", "schedule", "prompt", "enabled"} {
		if _, ok := tool.InputSchema.Properties[field]; !ok {
			t.Fatalf("missing schema field %s", field)
		}
	}
}

func TestUpdateReminderToolDocumentsScopedPartialUpdateContract(t *testing.T) {
	t.Setenv("CRON_TIMEZONE", "Asia/Taipei")
	tool := writeTool(ToolUpdateReminder, cronpolicy.ReminderUpdateToolDescription("Asia/Taipei"), false)
	for _, want := range []string{"bot_list_cron", "authenticated local Discord requester", "visible", "queued", "Asia/Taipei"} {
		if !strings.Contains(tool.Description, want) {
			t.Fatalf("description missing %q: %s", want, tool.Description)
		}
	}
	if tool.Annotations.DestructiveHint == nil || *tool.Annotations.DestructiveHint {
		t.Fatal("reminder update must not be destructive")
	}
	if tool.Annotations.IdempotentHint == nil || !*tool.Annotations.IdempotentHint {
		t.Fatal("reminder update must be idempotent")
	}
	for _, field := range []string{"job_id", "channel_id", "name", "time", "content", "enabled", "mention_user_id"} {
		if _, ok := tool.InputSchema.Properties[field]; !ok {
			t.Fatalf("missing reminder update schema field %s", field)
		}
	}
}

func TestCreateReminderToolDocumentsOneTimeTimezone(t *testing.T) {
	t.Setenv("CRON_TIMEZONE", "Asia/Taipei")

	tool := writeTool(ToolCreateReminder, cronpolicy.ReminderToolDescription(cronpolicy.TimezoneName("Asia/Taipei")), false)

	for _, want := range []string{"one-time", "Asia/Taipei", "bot_create_cron", "authenticated local Discord requester", "Queue"} {
		if !strings.Contains(tool.Description, want) {
			t.Fatalf("reminder description missing %q: %q", want, tool.Description)
		}
	}
	timeProp, ok := tool.InputSchema.Properties["time"].(map[string]any)
	if !ok {
		t.Fatalf("time schema missing: %+v", tool.InputSchema.Properties["time"])
	}
	desc, _ := timeProp["description"].(string)
	if !strings.Contains(desc, "Asia/Taipei") || !strings.Contains(desc, "+30m") || !strings.Contains(desc, "tomorrow 09:00") {
		t.Fatalf("time description should document supported one-time formats: %q", desc)
	}
	mention, ok := tool.InputSchema.Properties["mention_user_id"].(map[string]any)
	if !ok {
		t.Fatalf("mention_user_id schema missing: %+v", tool.InputSchema.Properties["mention_user_id"])
	}
	mentionDesc, _ := mention["description"].(string)
	if !strings.Contains(mentionDesc, "verified Discord user ID") {
		t.Fatalf("mention_user_id description should require verified IDs: %q", mentionDesc)
	}
	for _, field := range []string{"created_by", "created_by_id"} {
		if _, ok := tool.InputSchema.Properties[field]; ok {
			t.Fatalf("reminder creator field %s must come from authenticated Discord context: %+v", field, tool.InputSchema.Properties)
		}
	}
}

func TestReadOnlyToolAnnotations(t *testing.T) {
	tool := readOnlyTool("bot_data_summary", "summary")
	if tool.Annotations.ReadOnlyHint == nil || !*tool.Annotations.ReadOnlyHint {
		t.Fatalf("readOnlyHint = %+v, want true", tool.Annotations.ReadOnlyHint)
	}
	if tool.Annotations.DestructiveHint == nil || *tool.Annotations.DestructiveHint {
		t.Fatalf("destructiveHint = %+v, want false", tool.Annotations.DestructiveHint)
	}
	if tool.Annotations.IdempotentHint == nil || !*tool.Annotations.IdempotentHint {
		t.Fatalf("idempotentHint = %+v, want true", tool.Annotations.IdempotentHint)
	}
	if tool.Annotations.OpenWorldHint == nil || *tool.Annotations.OpenWorldHint {
		t.Fatalf("openWorldHint = %+v, want false", tool.Annotations.OpenWorldHint)
	}
}

func TestSendFileToolDocumentsLocalPathBoundary(t *testing.T) {
	tool := writeTool(ToolSendFile, "Send a bot-local file through the bot-controlled safe egress queue. Resolve files to absolute host paths before calling this tool: use the absolute path returned by the file-writing/read tool or run realpath, and do not pass a bare filename or relative path when an absolute path is available. The tool normalizes readable relative paths to absolute paths before queueing so later safe-egress delivery does not reinterpret them from the bot deployment directory. The file_path must be readable on the kiro-discord-bot host/VM; do not pass paths from another MCP server, Docker container, browser profile namespace, remote host, or any tool-returned artifact namespace unless they are explicitly mounted into the bot filesystem. If another tool returns an HTTP(S) image URL, pass that URL directly to bot_send_image_url instead of saving, downloading, transcribing, base64-encoding, or converting it into a local artifact path. Text files are redacted and uploaded as sanitized copies. JPEG/PNG images are validated and uploaded as copied temp files without OCR redaction or metadata stripping. Documents with extractable readable text (PDF, DOCX, XLSX) are converted to text, redacted, and uploaded as sanitized .txt copies; original binary documents are never uploaded back. A successful response means the file was queued only; delivery/redaction/upload happens asynchronously after this tool returns.", false)

	for _, want := range []string{"bot-local file", "absolute host paths", "normalizes readable relative paths", "Docker container", "HTTP(S) image URL", "queued only"} {
		if !strings.Contains(tool.Description, want) {
			t.Fatalf("send file description missing %q: %q", want, tool.Description)
		}
	}
	filePath, ok := tool.InputSchema.Properties["file_path"].(map[string]any)
	if !ok {
		t.Fatalf("file_path schema missing: %+v", tool.InputSchema.Properties)
	}
	desc, _ := filePath["description"].(string)
	for _, want := range []string{"absolute path", "normalized to absolute", "tool-returned artifact", "bot_send_image_url", "queue response is not proof"} {
		if !strings.Contains(desc, want) {
			t.Fatalf("file_path description missing %q: %q", want, desc)
		}
	}
}

func TestValidateBotSendFilePathRejectsNonLocalImageResourcePath(t *testing.T) {
	err := validateBotSendFilePath("/remote/tool/artifacts/screenshot.jpg")
	if err == nil {
		t.Fatal("validateBotSendFilePath accepted missing non-local artifact path")
	}
	got := err.Error()
	for _, want := range []string{"not readable", "HTTP(S) image URL", "bot_send_image_url", "tool-artifact path"} {
		if !strings.Contains(got, want) {
			t.Fatalf("error missing %q: %s", want, got)
		}
	}
}

func TestValidateBotSendFilePathDoesNotExposeResolvedMissingPath(t *testing.T) {
	dir := t.TempDir()
	oldwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Chdir(oldwd); err != nil {
			t.Fatalf("restore cwd: %v", err)
		}
	}()

	err = validateBotSendFilePath("missing.png")
	if err == nil {
		t.Fatal("validateBotSendFilePath accepted missing relative file")
	}
	got := err.Error()
	if strings.Contains(got, dir) || strings.Contains(got, filepath.Join(dir, "missing.png")) {
		t.Fatalf("error exposes resolved host path %q in %q", dir, got)
	}
	if !strings.Contains(got, "not readable") || !strings.Contains(got, "bot_send_image_url") {
		t.Fatalf("error should keep actionable non-secret guidance: %q", got)
	}
}

func TestResolveBotSendFilePathNormalizesReadableRelativePath(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "proposal.md")
	if err := os.WriteFile(file, []byte("proposal"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Chdir(oldwd); err != nil {
			t.Fatalf("restore cwd: %v", err)
		}
	}()

	got, err := resolveBotSendFilePath("proposal.md")
	if err != nil {
		t.Fatalf("resolve relative file: %v", err)
	}
	gotInfo, err := os.Stat(got)
	if err != nil {
		t.Fatalf("stat resolved path: %v", err)
	}
	wantInfo, err := os.Stat(file)
	if err != nil {
		t.Fatalf("stat original path: %v", err)
	}
	if !os.SameFile(gotInfo, wantInfo) {
		t.Fatalf("resolved path = %q, want same file as %q", got, file)
	}
}

func TestSendImageURLToolDocumentsURLBoundary(t *testing.T) {
	tool := writeTool(ToolSendImageURL, "Send a JPEG/PNG image from a non-secret HTTP(S) URL through the bot-controlled safe egress queue. Use this whenever another tool returns an image URL; do not download, transcribe, or base64-encode the image in the agent. The bot fetches the URL server-side, rejects URL credentials, validates the fetched bytes, and does not require the URL path to include an image filename.", false)

	for _, field := range []string{"url", "filename"} {
		if _, ok := tool.InputSchema.Properties[field].(map[string]any); !ok {
			t.Fatalf("%s schema missing: %+v", field, tool.InputSchema.Properties[field])
		}
	}
	if !strings.Contains(tool.Description, "whenever another tool returns an image URL") || !strings.Contains(tool.Description, "does not require the URL path") || !strings.Contains(tool.Description, "rejects URL credentials") {
		t.Fatalf("send image URL description should document URL behavior: %q", tool.Description)
	}
	urlDesc, _ := tool.InputSchema.Properties["url"].(map[string]any)["description"].(string)
	if !strings.Contains(strings.ToLower(urlDesc), "non-secret") || !strings.Contains(urlDesc, "do not copy base64") || !strings.Contains(urlDesc, "does not need to contain an image filename") {
		t.Fatalf("url description should reject base64 handoff: %q", urlDesc)
	}
	if tool.Annotations.OpenWorldHint == nil || !*tool.Annotations.OpenWorldHint {
		t.Fatalf("send image URL openWorldHint = %+v, want true", tool.Annotations.OpenWorldHint)
	}
}

func TestValidateBotImageURLAllowsHTTPAndHTTPSSources(t *testing.T) {
	for _, raw := range []string{
		"https://images.example.com/screenshot.jpg",
		"http://cdn.example.com/path/result?size=large",
	} {
		if _, err := validateBotImageURL(raw); err != nil {
			t.Fatalf("validateBotImageURL(%q): %v", raw, err)
		}
	}
}

func TestValidateBotImageURLRejectsNonHTTPAndCredentials(t *testing.T) {
	for _, raw := range []string{
		"http://user:pass@example.com/screenshot.jpg",
		"file:///tmp/screenshot.jpg",
		"/tmp/screenshot.jpg",
	} {
		if _, err := validateBotImageURL(raw); err == nil {
			t.Fatalf("validateBotImageURL(%q) succeeded, want blocked", raw)
		}
	}
}

func TestBotImageIPAllowedRejectsPrivateAddresses(t *testing.T) {
	for _, raw := range []string{"127.0.0.1", "10.0.0.1", "172.16.0.1", "192.168.1.1", "169.254.169.254", "198.18.0.1", "192.0.2.1", "198.51.100.1", "203.0.113.1", "192.0.0.1", "192.31.196.1", "192.52.193.1", "192.88.99.1", "192.175.48.1", "::1", "fc00::1", "fe80::1", "2001:db8::1", "2002:0a00:0001::", "64:ff9b:1::a9fe:a9fe", "100.64.0.1"} {
		if botImageIPAllowed(net.ParseIP(raw)) {
			t.Fatalf("botImageIPAllowed(%s) = true, want blocked", raw)
		}
	}
	if !botImageIPAllowed(net.ParseIP("93.184.216.34")) {
		t.Fatal("public IPv4 address was blocked")
	}
}

func TestNewBotImageHTTPClientDisablesEnvironmentProxy(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:9")
	client := newBotImageHTTPClient()
	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("bot image transport = %T", client.Transport)
	}
	if transport.Proxy != nil {
		t.Fatal("bot image client retained environment proxy")
	}
}

func TestFetchValidatedImageURLStagesAllowedJPEG(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DATA_DIR", dir)
	pixel := image.NewRGBA(image.Rect(0, 0, 1, 1))
	pixel.Set(0, 0, color.RGBA{R: 0x10, G: 0x20, B: 0x30, A: 0xff})
	var img bytes.Buffer
	if err := jpeg.Encode(&img, pixel, nil); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(img.Bytes())
	}))
	defer srv.Close()

	oldLookupIP, oldDialContext := botImageLookupIP, botImageDialContext
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	botImageLookupIP = func(ctx context.Context, network, host string) ([]net.IP, error) {
		if host == "images.example.test" {
			return []net.IP{net.ParseIP("93.184.216.34")}, nil
		}
		return oldLookupIP(ctx, network, host)
	}
	botImageDialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		_, dialPort, err := net.SplitHostPort(address)
		if err == nil && dialPort == port {
			var d net.Dialer
			return d.DialContext(ctx, network, srv.Listener.Addr().String())
		}
		return oldDialContext(ctx, network, address)
	}
	defer func() {
		botImageLookupIP = oldLookupIP
		botImageDialContext = oldDialContext
	}()

	path, err := fetchValidatedImageURL(context.Background(), "http://images.example.test:"+port+"/screenshot", "screen.txt")
	if err != nil {
		t.Fatalf("fetchValidatedImageURL: %v", err)
	}
	if filepath.Base(path) != "screen.jpg" {
		t.Fatalf("staged basename = %q, want screen.jpg", filepath.Base(path))
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, img.Bytes()) {
		t.Fatal("staged fetched image bytes changed")
	}
}

func TestQueryChannelHistoryToolDocumentsCurrentContext(t *testing.T) {
	tool := queryChannelHistoryTool()
	if tool.Annotations.ReadOnlyHint == nil || !*tool.Annotations.ReadOnlyHint {
		t.Fatalf("channel history readOnlyHint = %+v, want true", tool.Annotations.ReadOnlyHint)
	}
	if tool.Annotations.DestructiveHint == nil || *tool.Annotations.DestructiveHint {
		t.Fatalf("channel history destructiveHint = %+v, want false", tool.Annotations.DestructiveHint)
	}
	if !strings.Contains(tool.Description, "current bot-tools channel/thread context") || !strings.Contains(tool.Description, "including child threads") || !strings.Contains(tool.Description, "embed fields") || !strings.Contains(tool.Description, "continue until has_more is false") {
		t.Fatalf("history tool description should document current context, embeds, and thread inclusion: %q", tool.Description)
	}
	for _, field := range []string{"query", "target_id", "limit", "offset"} {
		if _, ok := tool.InputSchema.Properties[field].(map[string]any); !ok {
			t.Fatalf("%s schema missing: %+v", field, tool.InputSchema.Properties[field])
		}
	}
	if containsString(tool.InputSchema.Required, "query") {
		t.Fatalf("query should be optional for broad history review: %+v", tool.InputSchema.Required)
	}
	targetDesc, _ := tool.InputSchema.Properties["target_id"].(map[string]any)["description"].(string)
	if !strings.Contains(targetDesc, "Use channel_id to include child threads") || !strings.Contains(targetDesc, "thread_id") {
		t.Fatalf("target_id description should explain channel/thread search scope: %q", targetDesc)
	}
	offsetDesc, _ := tool.InputSchema.Properties["offset"].(map[string]any)["description"].(string)
	if !strings.Contains(offsetDesc, "next_offset") || !strings.Contains(offsetDesc, "has_more is false") {
		t.Fatalf("offset description should explain pagination loop: %q", offsetDesc)
	}
}

func TestChannelHistoryResultsReturnCompactContentSnippet(t *testing.T) {
	rows := []audit.TimelineEvent{{
		Kind:           "discord",
		Type:           "message_create",
		ChannelID:      "channel-1",
		ThreadID:       "thread-1",
		MessageID:      "msg-1",
		UserID:         "user-1",
		AuthorID:       "webhook-author",
		AuthorUsername: "Captain Hook",
		WebhookID:      "webhook-1",
		Content:        strings.Repeat("keyword ", 100),
		Embeds:         []*discordgo.MessageEmbed{{Title: "Webhook report", Fields: []*discordgo.MessageEmbedField{{Name: "Contact", Value: "reporter@example.invalid"}}}},
		RecordedAt:     "2026-01-01T00:00:00Z",
	}}
	got := channelHistoryResults(rows)
	if len(got) != 1 {
		t.Fatalf("results = %d, want 1", len(got))
	}
	if got[0].ThreadID != "thread-1" || got[0].MessageID != "msg-1" {
		t.Fatalf("result metadata not preserved: %+v", got[0])
	}
	if got[0].AuthorID != "webhook-author" || got[0].AuthorUsername != "Captain Hook" || got[0].WebhookID != "webhook-1" {
		t.Fatalf("webhook identity not preserved: %+v", got[0])
	}
	if !strings.Contains(got[0].ContentSnippet, "keyword") || len([]rune(got[0].ContentSnippet)) > 500 {
		t.Fatalf("snippet not compacted as expected: %q", got[0].ContentSnippet)
	}
	if len(got[0].Embeds) != 1 || len(got[0].Embeds[0].Fields) != 1 || got[0].Embeds[0].Fields[0].Value != "reporter@example.invalid" {
		t.Fatalf("embed details not preserved: %+v", got[0].Embeds)
	}
}

func TestChannelHistoryPageReportsNextOffset(t *testing.T) {
	rows := []audit.TimelineEvent{{
		Kind:       "discord",
		Type:       "message_create",
		ChannelID:  "channel-1",
		MessageID:  "msg-1",
		Content:    "keyword",
		RecordedAt: "2026-01-01T00:00:00Z",
	}}
	got := channelHistoryPage("keyword", "channel-1", 1, 2, true, rows)
	if !got.HasMore || got.NextOffset != 3 || got.Returned != 1 {
		t.Fatalf("page metadata = %+v, want has_more next_offset=3 returned=1", got)
	}
}

func TestChannelHistoryPageCanReturnEmptyTerminalPage(t *testing.T) {
	got := channelHistoryPage("", "channel-1", 20, 40, false, nil)
	got.Message = "No stored channel history results."
	if got.HasMore || got.NextOffset != 0 || got.Returned != 0 || len(got.Results) != 0 {
		t.Fatalf("empty page metadata = %+v", got)
	}
	if got.Message == "" {
		t.Fatal("empty page should carry an explanatory message")
	}
}

func TestWriteToolAnnotations(t *testing.T) {
	sendMessageTool := writeTool("bot_send_message", "send", false)
	if sendMessageTool.Annotations.ReadOnlyHint == nil || *sendMessageTool.Annotations.ReadOnlyHint {
		t.Fatalf("send message readOnlyHint = %+v, want false", sendMessageTool.Annotations.ReadOnlyHint)
	}
	if sendMessageTool.Annotations.DestructiveHint == nil || *sendMessageTool.Annotations.DestructiveHint {
		t.Fatalf("send message destructiveHint = %+v, want false", sendMessageTool.Annotations.DestructiveHint)
	}

	sendFileTool := writeTool("bot_send_file", "file", false)
	if sendFileTool.Annotations.ReadOnlyHint == nil || *sendFileTool.Annotations.ReadOnlyHint {
		t.Fatalf("send file readOnlyHint = %+v, want false", sendFileTool.Annotations.ReadOnlyHint)
	}
	if sendFileTool.Annotations.DestructiveHint == nil || *sendFileTool.Annotations.DestructiveHint {
		t.Fatalf("send file destructiveHint = %+v, want false", sendFileTool.Annotations.DestructiveHint)
	}

	createTool := writeTool("bot_create_cron", "create", false)
	if createTool.Annotations.ReadOnlyHint == nil || *createTool.Annotations.ReadOnlyHint {
		t.Fatalf("create readOnlyHint = %+v, want false", createTool.Annotations.ReadOnlyHint)
	}
	if createTool.Annotations.DestructiveHint == nil || *createTool.Annotations.DestructiveHint {
		t.Fatalf("create destructiveHint = %+v, want false", createTool.Annotations.DestructiveHint)
	}

	reminderTool := writeTool("bot_create_reminder", "remind", false)
	if reminderTool.Annotations.ReadOnlyHint == nil || *reminderTool.Annotations.ReadOnlyHint {
		t.Fatalf("reminder readOnlyHint = %+v, want false", reminderTool.Annotations.ReadOnlyHint)
	}
	if reminderTool.Annotations.DestructiveHint == nil || *reminderTool.Annotations.DestructiveHint {
		t.Fatalf("reminder destructiveHint = %+v, want false", reminderTool.Annotations.DestructiveHint)
	}

	deleteTool := writeTool("bot_delete_cron", "delete", true)
	if deleteTool.Annotations.ReadOnlyHint == nil || *deleteTool.Annotations.ReadOnlyHint {
		t.Fatalf("delete readOnlyHint = %+v, want false", deleteTool.Annotations.ReadOnlyHint)
	}
	if deleteTool.Annotations.DestructiveHint == nil || !*deleteTool.Annotations.DestructiveHint {
		t.Fatalf("delete destructiveHint = %+v, want true", deleteTool.Annotations.DestructiveHint)
	}
	if deleteTool.Annotations.OpenWorldHint == nil || *deleteTool.Annotations.OpenWorldHint {
		t.Fatalf("delete openWorldHint = %+v, want false", deleteTool.Annotations.OpenWorldHint)
	}
}

func TestValidateBoundChannel(t *testing.T) {
	t.Setenv("BOT_TOOLS_CHANNEL_ID", "channel-1")
	if err := validateBoundChannel("channel-1"); err != nil {
		t.Fatalf("matching channel rejected: %v", err)
	}
	if err := validateBoundChannel("channel-2"); err == nil {
		t.Fatal("mismatched channel accepted")
	}
}

func TestDeliveryChannelPrefersTargetChannel(t *testing.T) {
	t.Setenv("BOT_TOOLS_CHANNEL_ID", "channel-1")
	t.Setenv("BOT_TOOLS_TARGET_CHANNEL_ID", "thread-1")
	if err := validateBoundChannel("thread-1"); err != nil {
		t.Fatalf("target channel rejected: %v", err)
	}
	if got := deliveryChannelID("channel-1"); got != "thread-1" {
		t.Fatalf("deliveryChannelID = %q, want thread-1", got)
	}
}

func TestDeliveryChannelPrefersDynamicTargetState(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "target.json")
	if err := os.WriteFile(statePath, []byte(`{"target_channel_id":"thread-1"}`), 0644); err != nil {
		t.Fatalf("write target state: %v", err)
	}
	t.Setenv("BOT_TOOLS_CHANNEL_ID", "channel-1")
	t.Setenv("BOT_TOOLS_TARGET_CHANNEL_ID", "channel-1")
	t.Setenv("BOT_TOOLS_TARGET_STATE_PATH", statePath)

	if err := validateBoundChannel("thread-1"); err != nil {
		t.Fatalf("dynamic target channel rejected: %v", err)
	}
	if got := deliveryChannelID("channel-1"); got != "thread-1" {
		t.Fatalf("deliveryChannelID = %q, want dynamic thread target", got)
	}
}

func TestBotToolsEgressDisabledReadsDynamicTargetState(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "target.json")
	if err := os.WriteFile(statePath, []byte(`{"target_channel_id":"thread-1","disable_egress":true}`), 0644); err != nil {
		t.Fatalf("write target state: %v", err)
	}
	t.Setenv("BOT_TOOLS_TARGET_STATE_PATH", statePath)

	if !botToolsEgressDisabled() {
		t.Fatal("expected bot-tools egress to be disabled by dynamic target state")
	}
	if got := currentTargetStateChannelID(); got != "thread-1" {
		t.Fatalf("current target = %q, want thread-1", got)
	}
}

func TestA2ARequestContextUsesBoundRequesterState(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "target.json")
	if err := os.WriteFile(statePath, []byte(`{"target_channel_id":"thread-1","requester_id":"user-1","requester_name":"alice","source":"message"}`), 0644); err != nil {
		t.Fatalf("write target state: %v", err)
	}
	t.Setenv("BOT_TOOLS_TARGET_STATE_PATH", statePath)
	state, ok := currentTargetState()
	if !ok || state.Source != "message" {
		t.Fatalf("currentTargetState source = %+v, ok=%v; want message", state, ok)
	}

	req := A2AToolRequest{GuildID: "guild-1", ChannelID: "channel-1"}
	req.RequestedByID = "user-1"
	req.RequestedBy = "alice"
	svc := &A2AService{cfg: A2AServiceConfig{Config: a2a.Config{AgentID: "adam-n200"}, BoundGuildID: "guild-1", BoundChannelID: "channel-1"}}
	if err := svc.validateContext(req, false); err != nil {
		t.Fatalf("bound requester rejected: %v", err)
	}

	req.RequestedByID = "mallory"
	if err := svc.validateContext(req, false); err == nil {
		t.Fatal("spoofed requester accepted despite bound target state")
	}
}

func TestAuthenticatedA2AMCPManageChannelsUsesTargetState(t *testing.T) {
	if authenticatedA2AMCPManageChannels() {
		t.Fatal("manage_channels accepted without target state")
	}

	dir := t.TempDir()
	statePath := filepath.Join(dir, "target.json")
	if err := os.WriteFile(statePath, []byte(`{"target_channel_id":"channel-1","can_manage_channel":true}`), 0644); err != nil {
		t.Fatalf("write target state: %v", err)
	}
	t.Setenv("BOT_TOOLS_TARGET_STATE_PATH", statePath)

	if authenticatedA2AMCPManageChannels() {
		t.Fatal("manage_channels accepted target state without authenticated requester")
	}

	if err := os.WriteFile(statePath, []byte(`{"target_channel_id":"channel-1","requester_id":"user-1","requester_name":"alice","can_manage_channel":true}`), 0644); err != nil {
		t.Fatalf("write requester target state: %v", err)
	}
	if !authenticatedA2AMCPManageChannels() {
		t.Fatal("manage_channels not derived from authenticated requester target state")
	}

	if err := os.WriteFile(statePath, []byte(`{"target_channel_id":"channel-1","remote_a2a":true,"can_manage_channel":true}`), 0644); err != nil {
		t.Fatalf("write remote target state: %v", err)
	}
	if authenticatedA2AMCPManageChannels() {
		t.Fatal("manage_channels accepted remote A2A target state")
	}
}

func TestA2ARemoteMemoryWriteTargetStateDefaultsDenied(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "target.json")
	if err := os.WriteFile(statePath, []byte(`{"target_channel_id":"thread-1","remote_a2a":true}`), 0644); err != nil {
		t.Fatalf("write target state: %v", err)
	}
	t.Setenv("BOT_TOOLS_TARGET_STATE_PATH", statePath)

	if remoteA2AMemoryWriteAllowed() {
		t.Fatal("remote A2A memory write allowed without explicit policy")
	}
}

func TestA2ARemoteMemoryWriteTargetStateAllowsPolicyOptIn(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "target.json")
	if err := os.WriteFile(statePath, []byte(`{"target_channel_id":"thread-1","remote_a2a":true,"allow_memory_write":true}`), 0644); err != nil {
		t.Fatalf("write target state: %v", err)
	}
	t.Setenv("BOT_TOOLS_TARGET_STATE_PATH", statePath)

	if !remoteA2AMemoryWriteAllowed() {
		t.Fatal("remote A2A memory write was denied despite explicit policy")
	}
	if botToolsMemoryWriteDisabled() {
		t.Fatal("remote A2A memory write guard ignored explicit policy opt-in")
	}
}

func TestValidateMentionUserIDUsesDynamicTargetAllowlist(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "target.json")
	if err := os.WriteFile(statePath, []byte(`{"target_channel_id":"thread-1","allowed_mention_user_ids":["user-1"]}`), 0644); err != nil {
		t.Fatalf("write target state: %v", err)
	}
	t.Setenv("BOT_TOOLS_TARGET_STATE_PATH", statePath)

	if err := validateMentionUserID("user-1"); err != nil {
		t.Fatalf("allowed mention rejected: %v", err)
	}
	if err := validateMentionUserID("user-2"); err == nil {
		t.Fatal("unverified mention_user_id accepted")
	}
}

func TestValidateMentionUserIDFailsClosedWithoutAllowlist(t *testing.T) {
	if err := validateMentionUserID(""); err != nil {
		t.Fatalf("empty mention should be allowed: %v", err)
	}
	if err := validateMentionUserID("user-1"); err == nil {
		t.Fatal("mention_user_id accepted without target state")
	}

	dir := t.TempDir()
	statePath := filepath.Join(dir, "target.json")
	if err := os.WriteFile(statePath, []byte(`{"target_channel_id":"thread-1"}`), 0644); err != nil {
		t.Fatalf("write target state: %v", err)
	}
	t.Setenv("BOT_TOOLS_TARGET_STATE_PATH", statePath)
	if err := validateMentionUserID("user-1"); err == nil {
		t.Fatal("mention_user_id accepted without a non-empty allowlist")
	}
}

func TestCronOwnerChannelNormalizesDynamicThreadTargetToBoundChannel(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "target.json")
	if err := os.WriteFile(statePath, []byte(`{"target_channel_id":"thread-1"}`), 0644); err != nil {
		t.Fatalf("write target state: %v", err)
	}
	t.Setenv("BOT_TOOLS_CHANNEL_ID", "channel-1")
	t.Setenv("BOT_TOOLS_TARGET_CHANNEL_ID", "channel-1")
	t.Setenv("BOT_TOOLS_TARGET_STATE_PATH", statePath)

	got, err := cronOwnerChannelID("thread-1")
	if err != nil {
		t.Fatalf("cron owner rejected dynamic thread target: %v", err)
	}
	if got != "channel-1" {
		t.Fatalf("cron owner = %q, want bound parent channel", got)
	}
}

func TestCronOwnerChannelKeepsLegacyUnboundRequest(t *testing.T) {
	got, err := cronOwnerChannelID("channel-legacy")
	if err != nil {
		t.Fatalf("cron owner rejected unbound legacy request: %v", err)
	}
	if got != "channel-legacy" {
		t.Fatalf("cron owner = %q, want legacy requested channel", got)
	}
}

func TestWritePendingRejectsInvalidActions(t *testing.T) {
	dir := t.TempDir()
	if err := writePending(dir, pendingAction{
		Action: "create",
		Job: &pendingJob{
			Name:            "bad",
			Schedule:        "not cron",
			Prompt:          "run",
			TargetChannelID: "ch-1",
			GuildID:         "guild-1",
		},
	}); err == nil {
		t.Fatal("writePending accepted invalid cron schedule")
	}
	if _, err := os.Stat(filepath.Join(dir, "cron", "pending")); !os.IsNotExist(err) {
		t.Fatalf("invalid action should not create pending dir, stat err=%v", err)
	}
	if err := writePending(dir, pendingAction{
		Action: "create_reminder",
		Job: &pendingJob{
			Name:            "bad reminder",
			Prompt:          "drink water",
			TargetChannelID: "ch-1",
			GuildID:         "guild-1",
			NextRun:         "not-rfc3339",
		},
	}); err == nil {
		t.Fatal("writePending accepted invalid reminder next_run")
	}
}

func TestWritePendingCreateAndListCron(t *testing.T) {
	dir := t.TempDir()

	// Write a pending create action.
	if err := writePending(dir, pendingAction{
		Action: "create",
		Job: &pendingJob{
			Name:            "daily-report",
			Schedule:        "0 9 * * *",
			Prompt:          "Generate report",
			TargetChannelID: "ch-1",
			GuildID:         "guild-1",
			CreatedBy:       "testuser",
		},
	}); err != nil {
		t.Fatalf("writePending: %v", err)
	}

	// Verify pending file exists.
	pendingDir := filepath.Join(dir, "cron", "pending")
	entries, err := os.ReadDir(pendingDir)
	if err != nil {
		t.Fatalf("read pending dir: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected 1 pending file, got %d", len(entries))
	}

	// Write a pending delete action.
	if err := writePending(dir, pendingAction{
		Action:           "delete",
		JobID:            "job-123",
		ContextChannelID: "ch-1",
		ActorID:          "manager-1",
		CanManageChannel: true,
	}); err != nil {
		t.Fatalf("writePending delete: %v", err)
	}
	entries, _ = os.ReadDir(pendingDir)
	if len(entries) != 2 {
		t.Fatalf("expected 2 pending files, got %d", len(entries))
	}
}

func TestWritePendingUpdateCron(t *testing.T) {
	dir := t.TempDir()
	disabled := false
	newPrompt := "Run safely"
	if err := writePending(dir, pendingAction{
		Action:           "update",
		JobID:            "job-1",
		ContextChannelID: "ch-1",
		Update:           &heartbeat.CronUpdate{Enabled: &disabled, Prompt: &newPrompt},
		ActorID:          "manager-1",
		CanManageChannel: true,
	}); err != nil {
		t.Fatalf("writePending update: %v", err)
	}

	pendingDir := filepath.Join(dir, "cron", "pending")
	entries, err := os.ReadDir(pendingDir)
	if err != nil {
		t.Fatalf("read pending dir: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected 1 pending file, got %d", len(entries))
	}
	raw, err := os.ReadFile(filepath.Join(pendingDir, entries[0].Name()))
	if err != nil {
		t.Fatalf("read pending update: %v", err)
	}
	var got pendingAction
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode pending update: %v", err)
	}
	if got.Action != "update" || got.JobID != "job-1" || got.ContextChannelID != "ch-1" || got.Update == nil || got.Update.Enabled == nil || *got.Update.Enabled || got.Update.Prompt == nil || *got.Update.Prompt != newPrompt {
		t.Fatalf("unexpected pending update: %+v", got)
	}
}

func TestWritePendingCreateCronNormalizesThreadTargetToBoundChannel(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "target.json")
	if err := os.WriteFile(statePath, []byte(`{"target_channel_id":"thread-1"}`), 0644); err != nil {
		t.Fatalf("write target state: %v", err)
	}
	t.Setenv("BOT_TOOLS_CHANNEL_ID", "channel-1")
	t.Setenv("BOT_TOOLS_TARGET_CHANNEL_ID", "channel-1")
	t.Setenv("BOT_TOOLS_TARGET_STATE_PATH", statePath)

	ownerChannelID, err := cronOwnerChannelID("thread-1")
	if err != nil {
		t.Fatalf("cron owner: %v", err)
	}
	if err := writePending(dir, pendingAction{
		Action: "create",
		Job: &pendingJob{
			Name:            "daily-report",
			Schedule:        "0 9 * * *",
			Prompt:          "Generate report",
			OwnerChannelID:  ownerChannelID,
			TargetChannelID: ownerChannelID,
			GuildID:         "g1",
			CreatedByID:     "user-1",
		},
	}); err != nil {
		t.Fatalf("writePending: %v", err)
	}

	entries, err := os.ReadDir(filepath.Join(dir, "cron", "pending"))
	if err != nil {
		t.Fatalf("read pending dir: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("pending entries = %d, want 1", len(entries))
	}
	raw, err := os.ReadFile(filepath.Join(dir, "cron", "pending", entries[0].Name()))
	if err != nil {
		t.Fatalf("read pending: %v", err)
	}
	if strings.Contains(string(raw), `"thread-1"`) || !strings.Contains(string(raw), `"channel_id":"channel-1"`) || !strings.Contains(string(raw), `"created_by_id":"user-1"`) {
		t.Fatalf("pending create should be parent-scoped, got %s", raw)
	}
}

func TestWritePendingCreateReminderTargetsCurrentThread(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "target.json")
	if err := os.WriteFile(statePath, []byte(`{"target_channel_id":"thread-1"}`), 0644); err != nil {
		t.Fatalf("write target state: %v", err)
	}
	t.Setenv("BOT_TOOLS_CHANNEL_ID", "channel-1")
	t.Setenv("BOT_TOOLS_TARGET_CHANNEL_ID", "channel-1")
	t.Setenv("BOT_TOOLS_TARGET_STATE_PATH", statePath)

	if err := validateBoundChannel("thread-1"); err != nil {
		t.Fatalf("thread target rejected: %v", err)
	}
	if err := writePending(dir, pendingAction{
		Action: "create_reminder",
		Job: &pendingJob{
			Name:            "drink-water",
			ScheduleHuman:   "+2m",
			Prompt:          "drink water",
			OwnerChannelID:  "channel-1",
			TargetChannelID: deliveryChannelID("channel-1"),
			GuildID:         "g1",
			CreatedByID:     "user-1",
			NextRun:         "2026-07-06T14:30:00+08:00",
			MentionID:       "user-1",
			OneShot:         true,
		},
	}); err != nil {
		t.Fatalf("writePending reminder: %v", err)
	}

	entries, err := os.ReadDir(filepath.Join(dir, "cron", "pending"))
	if err != nil {
		t.Fatalf("read pending dir: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("pending entries = %d, want 1", len(entries))
	}
	raw, err := os.ReadFile(filepath.Join(dir, "cron", "pending", entries[0].Name()))
	if err != nil {
		t.Fatalf("read pending: %v", err)
	}
	if !strings.Contains(string(raw), `"action":"create_reminder"`) || !strings.Contains(string(raw), `"channel_id":"thread-1"`) || !strings.Contains(string(raw), `"mention_id":"user-1"`) || !strings.Contains(string(raw), `"created_by_id":"user-1"`) {
		t.Fatalf("pending reminder should target the current thread and preserve mention id, got %s", raw)
	}
}

func TestCreateThenUpdateReminderUsesAuthenticatedOwnerEndToEnd(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "target.json")
	if err := os.WriteFile(statePath, []byte(`{"target_channel_id":"thread-1","requester_id":"user-1","requester_name":"alice"}`), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DATA_DIR", dir)
	t.Setenv("BOT_TOOLS_CHANNEL_ID", "channel-1")
	t.Setenv("BOT_TOOLS_TARGET_CHANNEL_ID", "thread-1")
	t.Setenv("BOT_TOOLS_GUILD_ID", "guild-1")
	t.Setenv("BOT_TOOLS_TARGET_STATE_PATH", statePath)
	t.Setenv("CRON_TIMEZONE", "Asia/Taipei")
	client := initializedTestClient(t, NewServer())
	nextRun := time.Now().Add(2 * time.Hour).Format(time.RFC3339)

	result := callTestTool(t, client, ToolCreateReminder, map[string]any{
		"name": "Drink", "time": nextRun, "content": "drink water",
		"channel_id": "thread-1", "guild_id": "guild-1",
	})
	if result.IsError || !strings.Contains(callToolText(t, result), "queued for creation") {
		t.Fatalf("create reminder result = error:%v text:%q", result.IsError, callToolText(t, result))
	}
	store, err := heartbeat.NewCronStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	task := heartbeat.NewCronTask(store, nil, dir, "Asia/Taipei", "guild-1", 5)
	if err := task.Run(); err != nil {
		t.Fatal(err)
	}
	jobs := store.All()
	if len(jobs) != 1 || jobs[0].CreatedByID != "user-1" || jobs[0].CreatedBy != "alice" || jobs[0].OwnerChannelID != "channel-1" || jobs[0].TargetChannelID != "thread-1" {
		t.Fatalf("created reminder did not preserve authenticated owner and target: %+v", jobs)
	}

	result = callTestTool(t, client, ToolUpdateReminder, map[string]any{
		"job_id": jobs[0].ID, "channel_id": "thread-1", "content": "drink more water",
	})
	if result.IsError {
		t.Fatalf("owner update reminder failed: %s", callToolText(t, result))
	}
	if err := task.Run(); err != nil {
		t.Fatal(err)
	}
	updated, ok := store.Get(jobs[0].ID)
	if !ok || updated.Prompt != "drink more water" {
		t.Fatalf("updated reminder = %+v ok=%v", updated, ok)
	}
}

func TestUpdateReminderToolQueuesAuthenticatedThreadScopedUpdate(t *testing.T) {
	dir := t.TempDir()
	store, err := heartbeat.NewCronStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	job := &heartbeat.CronJob{
		ID: "reminder-1", Name: "Drink", OwnerChannelID: "channel-1", TargetChannelID: "thread-1", GuildID: "guild-1",
		Prompt: "drink water", Enabled: true, OneShot: true, CreatedByID: "user-1",
		NextRun: time.Now().Add(time.Hour).Format(time.RFC3339), ScheduleHuman: "+1h",
	}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(dir, "target.json")
	if err := os.WriteFile(statePath, []byte(`{"target_channel_id":"thread-1","requester_id":"user-1","requester_name":"alice"}`), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DATA_DIR", dir)
	t.Setenv("BOT_TOOLS_CHANNEL_ID", "channel-1")
	t.Setenv("BOT_TOOLS_TARGET_CHANNEL_ID", "thread-1")
	t.Setenv("BOT_TOOLS_TARGET_STATE_PATH", statePath)
	t.Setenv("CRON_TIMEZONE", "Asia/Taipei")

	client := initializedTestClient(t, NewServer())
	nextRun := time.Now().Add(2 * time.Hour).Format(time.RFC3339)
	result := callTestTool(t, client, ToolUpdateReminder, map[string]any{
		"job_id": job.ID, "channel_id": "thread-1", "time": nextRun, "content": "drink more water",
	})
	if result.IsError {
		t.Fatalf("update reminder failed: %s", callToolText(t, result))
	}
	entries, err := os.ReadDir(filepath.Join(dir, "cron", "pending"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("pending entries = %+v err=%v, want one", entries, err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "cron", "pending", entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	var action heartbeat.PendingAction
	if err := json.Unmarshal(raw, &action); err != nil {
		t.Fatal(err)
	}
	if action.Action != "update_reminder" || action.JobID != job.ID || action.ContextChannelID != "thread-1" || action.ActorID != "user-1" || action.ReminderUpdate == nil || action.ReminderUpdate.Prompt == nil || *action.ReminderUpdate.Prompt != "drink more water" {
		t.Fatalf("unexpected pending reminder update: %+v", action)
	}

	task := heartbeat.NewCronTask(store, nil, dir, "Asia/Taipei", "guild-1", 5)
	if err := task.Run(); err != nil {
		t.Fatalf("ingest queued reminder update: %v", err)
	}
	updated, ok := store.Get(job.ID)
	if !ok || updated.Prompt != "drink more water" {
		t.Fatalf("MCP-to-scheduler update = %+v ok=%v", updated, ok)
	}
	gotNextRun, err := time.Parse(time.RFC3339, updated.NextRun)
	if err != nil {
		t.Fatalf("parse updated next run %q: %v", updated.NextRun, err)
	}
	wantNextRun, err := time.Parse(time.RFC3339, nextRun)
	if err != nil {
		t.Fatalf("parse requested next run %q: %v", nextRun, err)
	}
	if !gotNextRun.Equal(wantNextRun) {
		t.Fatalf("updated next run = %s, want same instant as %s", gotNextRun, wantNextRun)
	}
	entries, err = os.ReadDir(filepath.Join(dir, "cron", "pending"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("pending entries after scheduler ingest = %+v err=%v, want none", entries, err)
	}
}

func TestUpdateReminderToolAllowsVisibleChannelMember(t *testing.T) {
	dir := t.TempDir()
	store, err := heartbeat.NewCronStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	job := &heartbeat.CronJob{
		ID: "reminder-1", Name: "Drink", OwnerChannelID: "channel-1", TargetChannelID: "channel-1", GuildID: "guild-1",
		Prompt: "drink water", Enabled: true, OneShot: true, CreatedByID: "user-1",
		NextRun: time.Now().Add(time.Hour).Format(time.RFC3339),
	}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(dir, "target.json")
	if err := os.WriteFile(statePath, []byte(`{"target_channel_id":"channel-1","requester_id":"user-2"}`), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DATA_DIR", dir)
	t.Setenv("BOT_TOOLS_CHANNEL_ID", "channel-1")
	t.Setenv("BOT_TOOLS_TARGET_CHANNEL_ID", "channel-1")
	t.Setenv("BOT_TOOLS_TARGET_STATE_PATH", statePath)
	client := initializedTestClient(t, NewServer())
	args := map[string]any{"job_id": job.ID, "channel_id": "channel-1", "content": "updated"}

	result := callTestTool(t, client, ToolUpdateReminder, args)
	if result.IsError {
		t.Fatalf("visible channel member update denied: %s", callToolText(t, result))
	}
	entries, err := os.ReadDir(filepath.Join(dir, "cron", "pending"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("member update pending entries = %+v err=%v, want one", entries, err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "cron", "pending", entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	var action heartbeat.PendingAction
	if err := json.Unmarshal(raw, &action); err != nil {
		t.Fatal(err)
	}
	if !action.AllowChannelMember || !action.TransferAccountability || action.ActorID != "user-2" {
		t.Fatalf("member update authorization flags = %+v", action)
	}
}

func TestListCronJobsUsesParentForRecurringAndExactTargetForReminders(t *testing.T) {
	dir := t.TempDir()
	if err := channelmeta.Upsert(dir, channelmeta.Entry{
		ID: "thread-1", GuildID: "guild-1", Name: "Project thread", Type: "thread", ParentChannelID: "channel-1",
	}); err != nil {
		t.Fatal(err)
	}
	cronDir := filepath.Join(dir, "cron")
	if err := os.MkdirAll(cronDir, 0755); err != nil {
		t.Fatal(err)
	}
	data := `{
		"cron": {"id":"cron","name":"Report","channel_id":"channel-1","schedule":"0 9 * * *","schedule_human":"daily","prompt":"run","enabled":true},
		"thread-reminder": {"id":"thread-reminder","name":"Thread","channel_id":"thread-1","schedule_human":"+1h","prompt":"thread","enabled":true,"one_shot":true},
		"parent-reminder": {"id":"parent-reminder","name":"Parent","channel_id":"channel-1","schedule_human":"+2h","prompt":"parent","enabled":true,"one_shot":true}
	}`
	if err := os.WriteFile(filepath.Join(cronDir, "cron.json"), []byte(data), 0644); err != nil {
		t.Fatal(err)
	}
	jobs, err := listCronJobs(dir, "channel-1", []string{"channel-1", "thread-1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 3 {
		t.Fatalf("scoped jobs = %+v, want all schedules on visible targets", jobs)
	}
	byID := make(map[string]cronJobEntry, len(jobs))
	for _, job := range jobs {
		byID[job.ID] = job
	}
	if byID["cron"].OneShot || !byID["thread-reminder"].OneShot || byID["thread-reminder"].ScheduleHuman != "+1h" || byID["thread-reminder"].TargetType != "thread" || byID["thread-reminder"].TargetName != "Project thread" {
		t.Fatalf("unexpected visible schedule details: %+v", byID)
	}
}

func TestListCronJobsSharesVisibleSchedulesAcrossCreators(t *testing.T) {
	dir := t.TempDir()
	cronDir := filepath.Join(dir, "cron")
	if err := os.MkdirAll(cronDir, 0755); err != nil {
		t.Fatal(err)
	}
	data := `{
		"cron":{"id":"cron","name":"Cron","owner_channel_id":"channel-1","channel_id":"channel-1","schedule":"0 9 * * *","prompt":"run","enabled":true,"created_by_id":"user-1"},
		"mine":{"id":"mine","name":"Mine","owner_channel_id":"channel-1","channel_id":"thread-1","prompt":"mine","enabled":true,"one_shot":true,"created_by_id":"user-1"},
		"other":{"id":"other","name":"Other","owner_channel_id":"channel-1","channel_id":"thread-1","prompt":"other","enabled":true,"one_shot":true,"created_by_id":"user-2"}
	}`
	if err := os.WriteFile(filepath.Join(cronDir, "cron.json"), []byte(data), 0644); err != nil {
		t.Fatal(err)
	}

	jobs, err := listCronJobs(dir, "channel-1", []string{"channel-1", "thread-1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 3 {
		t.Fatalf("channel member jobs = %+v, want recurring and reminders from all creators", jobs)
	}
}

func TestListCronToolUsesAuthenticatedParentAggregate(t *testing.T) {
	dir := t.TempDir()
	cronDir := filepath.Join(dir, "cron")
	if err := os.MkdirAll(cronDir, 0755); err != nil {
		t.Fatal(err)
	}
	data := `{
		"cron":{"id":"cron","name":"Manager Cron","owner_channel_id":"channel-1","channel_id":"channel-1","schedule":"0 9 * * *","prompt":"run","enabled":true},
		"mine":{"id":"mine","name":"Mine","owner_channel_id":"channel-1","channel_id":"thread-1","prompt":"mine","enabled":true,"one_shot":true,"created_by_id":"user-1"},
		"other":{"id":"other","name":"Other","owner_channel_id":"channel-1","channel_id":"thread-2","prompt":"other","enabled":true,"one_shot":true,"created_by_id":"user-2"}
	}`
	if err := os.WriteFile(filepath.Join(cronDir, "cron.json"), []byte(data), 0644); err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(dir, "target.json")
	if err := os.WriteFile(statePath, []byte(`{"target_channel_id":"channel-1","requester_id":"user-1","visible_schedule_target_ids":["channel-1","thread-1","thread-2"]}`), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DATA_DIR", dir)
	t.Setenv("BOT_TOOLS_CHANNEL_ID", "channel-1")
	t.Setenv("BOT_TOOLS_TARGET_CHANNEL_ID", "channel-1")
	t.Setenv("BOT_TOOLS_TARGET_STATE_PATH", statePath)
	client := initializedTestClient(t, NewServer())

	result := callTestTool(t, client, ToolListCron, map[string]any{"channel_id": "channel-1"})
	if result.IsError {
		t.Fatalf("ordinary list failed: %s", callToolText(t, result))
	}
	text := callToolText(t, result)
	for _, want := range []string{`"Manager Cron"`, `"Mine"`, `"Other"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("shared parent aggregate missing %s: %s", want, text)
		}
	}

	if err := os.WriteFile(statePath, []byte(`{"target_channel_id":"channel-1","requester_id":"manager-1","can_manage_channel":true,"visible_schedule_target_ids":["channel-1","thread-1","thread-2"]}`), 0644); err != nil {
		t.Fatal(err)
	}
	result = callTestTool(t, client, ToolListCron, map[string]any{"channel_id": "channel-1"})
	if result.IsError {
		t.Fatalf("manager list failed: %s", callToolText(t, result))
	}
	text = callToolText(t, result)
	for _, want := range []string{`"Manager Cron"`, `"Mine"`, `"Other"`, `"target_channel_id": "thread-1"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("manager parent aggregate missing %s: %s", want, text)
		}
	}
}

func TestQueueAuditedScheduleActionPersistsActorBeforePending(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "audit", "discord.sqlite")
	statePath := filepath.Join(dir, "target.json")
	if err := os.WriteFile(statePath, []byte(`{"guild_id":"guild-1","target_channel_id":"channel-1","requester_id":"user-1"}`), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DATA_DIR", dir)
	t.Setenv("AUDIT_LOG_ENABLED", "true")
	t.Setenv("AUDIT_LOG_RECORD_CONTENT", "false")
	t.Setenv("AUDIT_LOG_DB", dbPath)
	t.Setenv("BOT_TOOLS_TARGET_STATE_PATH", statePath)

	action := pendingAction{
		Action:    "create",
		ActorID:   "user-1",
		ActorName: "alice",
		Job: &pendingJob{
			Name: "Daily", Schedule: "0 9 * * *", Prompt: "private prompt",
			OwnerChannelID: "channel-1", TargetChannelID: "channel-1", GuildID: "guild-1",
			CreatedBy: "alice", CreatedByID: "user-1",
		},
	}
	if err := queueAuditedPending(dir, action); err != nil {
		t.Fatalf("queueAuditedPending: %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(dir, "cron", "pending"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("pending entries = %+v err=%v, want one", entries, err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "cron", "pending", entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	var queued heartbeat.PendingAction
	if err := json.Unmarshal(raw, &queued); err != nil {
		t.Fatal(err)
	}
	if queued.ActionID == "" || queued.ActorID != "user-1" || queued.GuildID != "guild-1" {
		t.Fatalf("queued action lacks durable actor identity: %+v", queued)
	}
	events, err := audit.QueryTimelineReadOnly(dbPath, audit.TimelineQueryOptions{
		GuildID: "guild-1", TargetID: "channel-1", EventType: "bot_schedule_change_queued",
		IncludeContent: true, Limit: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].UserID != "user-1" || events[0].Content != "" {
		t.Fatalf("queued audit event = %+v, want actor and no retained prompt", events)
	}
}

func TestQueueAuditedScheduleActionFailsClosedWhenAuditUnavailable(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DATA_DIR", dir)
	t.Setenv("AUDIT_LOG_ENABLED", "true")
	t.Setenv("AUDIT_LOG_DB", dir)
	err := queueAuditedPending(dir, pendingAction{
		Action: "create", ActorID: "user-1",
		Job: &pendingJob{
			Name: "Daily", Schedule: "0 9 * * *", Prompt: "run",
			OwnerChannelID: "channel-1", TargetChannelID: "channel-1", GuildID: "guild-1",
			CreatedByID: "user-1",
		},
	})
	if err == nil {
		t.Fatal("schedule mutation queued without durable audit")
	}
	if entries, readErr := os.ReadDir(filepath.Join(dir, "cron", "pending")); readErr == nil && len(entries) != 0 {
		t.Fatalf("pending action published after audit failure: %+v", entries)
	} else if readErr != nil && !os.IsNotExist(readErr) {
		t.Fatal(readErr)
	}
}

func TestRecurringCronMCPAllowsAuthenticatedChannelMember(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "target.json")
	if err := os.WriteFile(statePath, []byte(`{"guild_id":"guild-1","target_channel_id":"channel-1","requester_id":"user-1","requester_name":"alice","visible_schedule_target_ids":["channel-1"]}`), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DATA_DIR", dir)
	t.Setenv("BOT_TOOLS_CHANNEL_ID", "channel-1")
	t.Setenv("BOT_TOOLS_GUILD_ID", "guild-1")
	t.Setenv("BOT_TOOLS_TARGET_STATE_PATH", statePath)
	client := initializedTestClient(t, NewServer())

	create := callTestTool(t, client, ToolCreateCron, map[string]any{
		"name": "Daily", "schedule": "0 9 * * *", "prompt": "run",
		"channel_id": "channel-1", "guild_id": "guild-1",
	})
	if create.IsError {
		t.Fatalf("member recurring create denied: %s", callToolText(t, create))
	}
	update := callTestTool(t, client, ToolUpdateCron, map[string]any{
		"job_id": "cron-1", "channel_id": "channel-1", "prompt": "run safely",
	})
	if update.IsError {
		t.Fatalf("member recurring update denied: %s", callToolText(t, update))
	}
	entries, err := os.ReadDir(filepath.Join(dir, "cron", "pending"))
	if err != nil || len(entries) != 2 {
		t.Fatalf("pending entries = %+v err=%v, want create and update", entries, err)
	}
	for _, entry := range entries {
		raw, err := os.ReadFile(filepath.Join(dir, "cron", "pending", entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		var action heartbeat.PendingAction
		if err := json.Unmarshal(raw, &action); err != nil {
			t.Fatal(err)
		}
		if action.ActorID != "user-1" {
			t.Fatalf("queued action actor = %+v", action)
		}
		if action.Action == "update" && (!action.AllowChannelMember || !action.TransferAccountability) {
			t.Fatalf("shared update flags = %+v", action)
		}
	}
}

func TestScheduleDeleteMCPRemainsCreatorOrManagerOnly(t *testing.T) {
	dir := t.TempDir()
	store, err := heartbeat.NewCronStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	job := &heartbeat.CronJob{
		ID: "cron-1", Name: "Daily", OwnerChannelID: "channel-1", TargetChannelID: "channel-1",
		GuildID: "guild-1", Schedule: "0 9 * * *", Prompt: "run", Enabled: true, CreatedByID: "creator-1",
	}
	if err := store.Add(job); err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(dir, "target.json")
	t.Setenv("DATA_DIR", dir)
	t.Setenv("BOT_TOOLS_CHANNEL_ID", "channel-1")
	t.Setenv("BOT_TOOLS_GUILD_ID", "guild-1")
	t.Setenv("BOT_TOOLS_TARGET_STATE_PATH", statePath)
	client := initializedTestClient(t, NewServer())

	writeState := func(requester string, manager bool) {
		t.Helper()
		raw, _ := json.Marshal(targetState{
			GuildID: "guild-1", TargetChannelID: "channel-1", RequesterID: requester,
			CanManageChannel: manager, VisibleScheduleTargetIDs: []string{"channel-1"},
		})
		if err := os.WriteFile(statePath, raw, 0644); err != nil {
			t.Fatal(err)
		}
	}
	writeState("member-2", false)
	result := callTestTool(t, client, ToolDeleteCron, map[string]any{"job_id": job.ID, "channel_id": "channel-1"})
	if !result.IsError || !strings.Contains(callToolText(t, result), "creator or a channel manager") {
		t.Fatalf("non-creator delete result = error:%v text:%q", result.IsError, callToolText(t, result))
	}
	writeState("creator-1", false)
	result = callTestTool(t, client, ToolDeleteCron, map[string]any{"job_id": job.ID, "channel_id": "channel-1"})
	if result.IsError {
		t.Fatalf("creator delete denied: %s", callToolText(t, result))
	}
}

func TestListCronJobsFiltersByChannel(t *testing.T) {
	dir := t.TempDir()
	cronDir := filepath.Join(dir, "cron")
	if err := os.MkdirAll(cronDir, 0755); err != nil {
		t.Fatal(err)
	}
	data := `{
		"job1": {"id":"job1","name":"Report","channel_id":"ch-1","guild_id":"g1","schedule":"0 9 * * *","prompt":"run","enabled":true},
		"job2": {"id":"job2","name":"Other","channel_id":"ch-2","guild_id":"g1","schedule":"0 10 * * *","prompt":"other","enabled":false}
	}`
	if err := os.WriteFile(filepath.Join(cronDir, "cron.json"), []byte(data), 0644); err != nil {
		t.Fatal(err)
	}

	jobs, err := listCronJobs(dir, "ch-1", []string{"ch-1"})
	if err != nil {
		t.Fatalf("listCronJobs: %v", err)
	}
	if len(jobs) != 1 || jobs[0].ID != "job1" || jobs[0].Name != "Report" || !jobs[0].Enabled {
		t.Fatalf("unexpected jobs: %+v", jobs)
	}

	// Empty channel returns nil.
	jobs, _ = listCronJobs(dir, "ch-nonexist", []string{"ch-nonexist"})
	if len(jobs) != 0 {
		t.Fatalf("expected empty, got %+v", jobs)
	}
}
