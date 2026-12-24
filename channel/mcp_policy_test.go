package channel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nczz/kiro-discord-bot/acp"
	"github.com/nczz/kiro-discord-bot/internal/botmcp"
	L "github.com/nczz/kiro-discord-bot/locale"
	_ "modernc.org/sqlite"
)

func mcpServerConfigsContain(servers []acp.MCPServerConfig, name string) bool {
	for _, server := range servers {
		if server.Name == name {
			return true
		}
	}
	return false
}

func agentEnvContainsPrefix(env []string, prefix string) bool {
	for _, item := range env {
		if strings.HasPrefix(item, prefix) {
			return true
		}
	}
	return false
}

func containsString(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

func TestMCPPolicyDefaultsToDisabled(t *testing.T) {
	s, err := OpenMCPPolicyStore(t.TempDir())
	if err != nil {
		t.Fatalf("open policy store: %v", err)
	}
	defer s.Close()

	p, err := s.GetPolicy(context.Background(), "guild-1", "channel-1", "generic-tools")
	if err != nil {
		t.Fatalf("get policy: %v", err)
	}
	if p.Enabled || !p.ReadOnly || p.AllowDestructive {
		t.Fatalf("unexpected default policy: %+v", p)
	}
}

func TestMCPPolicyStoreMigratesOlderPolicySchema(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "mcp", "policy.sqlite")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0755); err != nil {
		t.Fatalf("mkdir db dir: %v", err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open legacy db: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE channel_mcp_policies (
		guild_id TEXT NOT NULL,
		channel_id TEXT NOT NULL,
		server_name TEXT NOT NULL,
		enabled INTEGER NOT NULL DEFAULT 0,
		allowed_tools_json TEXT NOT NULL DEFAULT '[]',
		PRIMARY KEY (guild_id, channel_id, server_name)
	)`); err != nil {
		t.Fatalf("create legacy policy table: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close legacy db: %v", err)
	}

	s, err := OpenMCPPolicyStore(dir)
	if err != nil {
		t.Fatalf("open policy store should migrate legacy schema: %v", err)
	}
	defer s.Close()

	p := defaultMCPPolicy("guild-1", "channel-1", "generic-tools").ApplyPreset("full")
	p.Enabled = true
	p.UpdatedBy = "user-1"
	if err := s.SetPolicy(context.Background(), p); err != nil {
		t.Fatalf("set policy after schema migration: %v", err)
	}
	got, err := s.GetPolicy(context.Background(), "guild-1", "channel-1", "generic-tools")
	if err != nil {
		t.Fatalf("get policy after schema migration: %v", err)
	}
	if !got.Enabled || !got.AllowAllTools || got.UpdatedBy != "user-1" {
		t.Fatalf("unexpected migrated policy: %+v", got)
	}
}

func TestMCPPolicySafeWritePresetIsGenericFailClosed(t *testing.T) {
	p := defaultMCPPolicy("guild-1", "channel-1", "generic-tools").ApplyPreset("safe-write")
	if !p.ReadOnly || p.AllowAllTools || p.AllowDestructive {
		t.Fatalf("safe-write should remain fail-closed without server-specific adapters: %+v", p)
	}
	if tools := p.EffectiveTools(); len(tools) != 0 {
		t.Fatalf("safe-write leaked tools: %+v", tools)
	}
}

func TestMCPPolicyToACPServerPreservesCatalogEnvOnly(t *testing.T) {
	p := defaultMCPPolicy("guild-1", "channel-1", "generic-tools").ApplyPreset("full")
	entry := MCPCatalogEntry{Name: "generic-tools", Command: "/bin/echo", Env: map[string]string{"TOKEN": "secret"}}
	cfg := p.ToACPServer(entry, "/tmp/bot", "guild-1", "channel-1", "channel-1")

	if cfg.Name != "generic-tools" || cfg.Command != "/tmp/bot" || len(cfg.Args) != 1 || cfg.Args[0] != "mcp-proxy" {
		t.Fatalf("unexpected acp config: %+v", cfg)
	}
	var targetEnv map[string]string
	if err := json.Unmarshal([]byte(cfg.Env["MCP_PROXY_ENV_JSON"]), &targetEnv); err != nil {
		t.Fatalf("proxy target env json: %v", err)
	}
	if targetEnv["TOKEN"] != "secret" {
		t.Fatalf("catalog env missing: %+v", targetEnv)
	}
	if len(targetEnv) != 1 {
		t.Fatalf("bot policy should preserve only catalog env, got %+v", targetEnv)
	}
}

func TestMCPPolicyToACPServerKeepsMCPDiscordPure(t *testing.T) {
	p := MCPChannelPolicy{GuildID: "guild-1", ChannelID: "channel-1", ServerName: mcpDiscordServerName, Enabled: true, ReadOnly: false, AllowDestructive: false, AllowedTools: []string{"discord_read_messages", "discord_send_message"}}
	entry := MCPCatalogEntry{Name: mcpDiscordServerName, Command: "mcp-discord", Env: map[string]string{"DATA_DIR": t.TempDir()}}
	cfg := p.ToACPServer(entry, "/tmp/bot", "guild-1", "channel-1", "thread-1")
	targetEnv := proxyTargetEnv(t, cfg.Env)
	for _, key := range []string{
		"BOT_TOOLS_CHANNEL_ID",
		"BOT_TOOLS_TARGET_CHANNEL_ID",
		"BOT_TOOLS_GUILD_ID",
		"BOT_TOOLS_TARGET_STATE_PATH",
		"MCP_DISCORD_READ_ONLY",
		"MCP_DISCORD_ALLOWED_WRITE_TOOLS",
		"MCP_DISCORD_ALLOW_DESTRUCTIVE",
	} {
		if _, ok := targetEnv[key]; ok {
			t.Fatalf("mcp-discord target env includes bot binding or removed local policy key %s: %+v", key, targetEnv)
		}
	}
	var allowed []string
	if err := json.Unmarshal([]byte(cfg.Env["MCP_PROXY_ALLOWED_TOOLS_JSON"]), &allowed); err != nil {
		t.Fatalf("allowed tools json: %v", err)
	}
	if !containsString(allowed, "discord_read_messages") || !containsString(allowed, "discord_send_message") {
		t.Fatalf("proxy allowed tools = %+v, want policy-selected tools", allowed)
	}
}

func TestManagerMCPDiscordIgnoresLegacyDeploymentWriteCap(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("MCP_DISCORD_ALLOWED_WRITE_TOOLS", "discord_send_message")
	t.Setenv("MCP_DISCORD_ALLOW_DESTRUCTIVE", "false")
	m := NewManager(ManagerConfig{DataDir: dir, GuildID: "guild-1"})
	defer m.StopAll()
	m.RegisterBuiltinMCP(mcpDiscordServerName, []string{"mcp-discord"}, map[string]string{"DATA_DIR": dir})

	readOnly := true
	write := false
	if err := m.mcpPolicies.replaceTools(context.Background(), mcpDiscordServerName, []MCPToolInfo{
		{ServerName: mcpDiscordServerName, Name: "discord_read_messages", ReadOnlyHint: &readOnly},
		{ServerName: mcpDiscordServerName, Name: "discord_send_message", ReadOnlyHint: &write},
		{ServerName: mcpDiscordServerName, Name: "discord_send_file", ReadOnlyHint: &write},
	}, time.Now().UTC()); err != nil {
		t.Fatalf("seed tools: %v", err)
	}
	if err := m.SetMCPPolicy("channel-1", "user-1", mcpDiscordServerName, true, "full"); err != nil {
		t.Fatalf("enable full mcp-discord policy: %v", err)
	}

	opts := m.agentOptsForChannel("channel-1")
	if len(opts.MCPServers) != 1 {
		t.Fatalf("mcp servers = %+v, want one mcp-discord server", opts.MCPServers)
	}
	if opts.MCPServers[0].Env["MCP_PROXY_ALLOW_ALL_TOOLS"] != "true" {
		t.Fatalf("mcp-discord proxy should expose policy full despite legacy cap env: %+v", opts.MCPServers[0].Env)
	}
	targetEnv := proxyTargetEnv(t, opts.MCPServers[0].Env)
	if _, ok := targetEnv["MCP_DISCORD_ALLOWED_WRITE_TOOLS"]; ok {
		t.Fatalf("target env includes legacy write cap: %+v", targetEnv)
	}

	views, err := m.MCPToolViews("channel-1", mcpDiscordServerName)
	if err != nil {
		t.Fatalf("tool views: %v", err)
	}
	if len(views) != 3 {
		t.Fatalf("visible tools = %+v, want legacy cap ignored", views)
	}
	if err := m.SetMCPTool("channel-1", "user-1", mcpDiscordServerName, "discord_send_file", true); err != nil {
		t.Fatalf("legacy cap should not deny write tool selection: %v", err)
	}
}

func TestRedactedCatalogEntryDoesNotPersistEnvSecrets(t *testing.T) {
	entry := MCPCatalogEntry{
		Name:    "generic-tools",
		Command: "/tmp/generic-tools",
		URL:     "https://user:pass@example.com/mcp?token=secret#frag",
		Env:     map[string]string{"TOKEN": "secret-token"},
		Headers: map[string]string{"Authorization": "Bearer secret-token"},
	}
	got := redactedCatalogEntry(entry)
	if got.Env["TOKEN"] == "secret-token" {
		t.Fatalf("catalog redaction leaked env value")
	}
	if got.Headers["Authorization"] == "Bearer secret-token" {
		t.Fatalf("catalog redaction leaked header value")
	}
	if strings.Contains(got.URL, "user") || strings.Contains(got.URL, "pass") || strings.Contains(got.URL, "token=secret") || strings.Contains(got.URL, "frag") {
		t.Fatalf("catalog redaction leaked URL secret: %q", got.URL)
	}
	if got.URL != "https://example.com/mcp" {
		t.Fatalf("catalog redaction URL = %q, want sanitized URL", got.URL)
	}
	if entry.Env["TOKEN"] != "secret-token" {
		t.Fatalf("redaction should not mutate runtime catalog")
	}
	if entry.Headers["Authorization"] != "Bearer secret-token" {
		t.Fatalf("redaction should not mutate runtime catalog headers")
	}
}

func TestMCPPolicyStorePersistsRedactedHeaderSecrets(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "mcp.json")
	if err := os.WriteFile(cfgPath, []byte(`{"mcpServers":{"url-tools":{"url":"http://127.0.0.1:9999/sse","headers":{"Authorization":"Bearer secret-token"}}}}`), 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	t.Setenv("KIRO_MCP_CONFIG", cfgPath)
	store, err := OpenMCPPolicyStore(dir)
	if err != nil {
		t.Fatalf("open policy store: %v", err)
	}
	defer store.Close()

	var raw string
	if err := store.db.QueryRowContext(context.Background(), `SELECT config_json FROM mcp_catalog WHERE server_name=?`, "url-tools").Scan(&raw); err != nil {
		t.Fatalf("read catalog config: %v", err)
	}
	if strings.Contains(raw, "secret-token") {
		t.Fatalf("persisted catalog config leaked header secret: %s", raw)
	}
	var persisted MCPCatalogEntry
	if err := json.Unmarshal([]byte(raw), &persisted); err != nil {
		t.Fatalf("decode persisted catalog config: %v", err)
	}
	if persisted.Headers["Authorization"] != "<redacted>" {
		t.Fatalf("persisted catalog config did not redact header value: %+v", persisted.Headers)
	}

	entry, ok := store.CatalogEntry("url-tools")
	if !ok {
		t.Fatal("runtime catalog entry missing")
	}
	if entry.Headers["Authorization"] != "Bearer secret-token" {
		t.Fatalf("runtime catalog header should remain available for proxy: %+v", entry.Headers)
	}
}

func TestReadMCPConfigCatalog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mcp.json")
	if err := os.WriteFile(path, []byte(`{"mcpServers":{"generic-tools":{"command":"/tmp/generic-tools","args":["--stdio"],"env":{"A":"B"}}}}`), 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	entries, err := readMCPConfig(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	entry, ok := entries["generic-tools"]
	if !ok {
		t.Fatalf("missing generic entry: %+v", entries)
	}
	if entry.Command != "/tmp/generic-tools" || len(entry.Args) != 1 || entry.Env["A"] != "B" {
		t.Fatalf("unexpected entry: %+v", entry)
	}
}

func TestReadMCPConfigURLType(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mcp.json")
	if err := os.WriteFile(path, []byte(`{"mcpServers":{"meta-ads":{"url":"http://127.0.0.1:18900","headers":{"Authorization":"Bearer token"}},"cli-tool":{"command":"/bin/echo"}}}`), 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	entries, err := readMCPConfig(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 entries, got %d: %+v", len(entries), entries)
	}
	meta, ok := entries["meta-ads"]
	if !ok {
		t.Fatalf("missing meta-ads entry")
	}
	if meta.URL != "http://127.0.0.1:18900" || meta.Command != "" || meta.Headers["Authorization"] != "Bearer token" {
		t.Fatalf("unexpected meta-ads entry: %+v", meta)
	}
	cli, ok := entries["cli-tool"]
	if !ok {
		t.Fatalf("missing cli-tool entry")
	}
	if cli.Command != "/bin/echo" || cli.URL != "" {
		t.Fatalf("unexpected cli-tool entry: %+v", cli)
	}
}

func TestToACPServerURLType(t *testing.T) {
	p := defaultMCPPolicy("guild-1", "channel-1", "meta-ads").ApplyPreset("full")
	entry := MCPCatalogEntry{Name: "meta-ads", URL: "http://127.0.0.1:18900", Headers: map[string]string{"Authorization": "Bearer token"}}
	cfg := p.ToACPServer(entry, "/tmp/bot", "guild-1", "channel-1", "thread-1")

	if cfg.Name != "meta-ads" || cfg.Command != "/tmp/bot" || len(cfg.Args) != 1 || cfg.Args[0] != "mcp-proxy" {
		t.Fatalf("URL type should still use proxy: %+v", cfg)
	}
	if cfg.Env["MCP_PROXY_URL"] != "http://127.0.0.1:18900" {
		t.Fatalf("expected MCP_PROXY_URL env, got %+v", cfg.Env)
	}
	if _, hasCommand := cfg.Env["MCP_PROXY_COMMAND"]; hasCommand {
		t.Fatalf("URL type should not have MCP_PROXY_COMMAND: %+v", cfg.Env)
	}
	var headers map[string]string
	if err := json.Unmarshal([]byte(cfg.Env["MCP_PROXY_HEADERS_JSON"]), &headers); err != nil {
		t.Fatalf("proxy headers json: %v", err)
	}
	if headers["Authorization"] != "Bearer token" {
		t.Fatalf("expected proxy headers to preserve auth, got %+v", headers)
	}
}

func TestManagerAllowsURLMCPDiscordServers(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(ManagerConfig{DataDir: dir, GuildID: "guild-1"})
	defer m.StopAll()
	m.RegisterBuiltinMCP("bot-tools", []string{"mcp-bot"}, map[string]string{"DATA_DIR": dir})
	m.mcpPolicies.RegisterBuiltin(MCPCatalogEntry{Name: mcpDiscordServerName, URL: "http://127.0.0.1:18900"})

	if err := m.SetMCPTool("channel-1", "user-1", "bot-tools", botmcp.ToolCurrentTime, true); err != nil {
		t.Fatalf("set bot-tools policy: %v", err)
	}
	if err := m.SetMCPPolicy("channel-1", "user-1", mcpDiscordServerName, true, "full"); err != nil {
		t.Fatalf("set URL mcp-discord policy: %v", err)
	}
	got := m.agentOptsForChannel("channel-1").MCPServers
	if len(got) != 2 {
		t.Fatalf("URL mcp-discord should be included with bot-tools: %+v", got)
	}
	var foundDiscord bool
	for _, server := range got {
		if server.Name == mcpDiscordServerName {
			foundDiscord = true
			if server.Env["MCP_PROXY_URL"] != "http://127.0.0.1:18900" {
				t.Fatalf("URL mcp-discord proxy env = %+v", server.Env)
			}
		}
	}
	if !foundDiscord {
		t.Fatalf("URL mcp-discord missing from servers: %+v", got)
	}
}

func TestManagerAgentOptionsApplyChannelMCPPolicy(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "mcp.json")
	if err := os.WriteFile(cfgPath, []byte(`{"mcpServers":{"generic-tools":{"command":"/tmp/generic-tools","env":{"TOKEN":"token"}}}}`), 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	t.Setenv("KIRO_MCP_CONFIG", cfgPath)
	m := NewManager(ManagerConfig{DataDir: dir, GuildID: "guild-1"})
	defer m.StopAll()

	opts := m.agentOptsForChannel("channel-1")
	if len(opts.MCPServers) != 0 {
		t.Fatalf("default policy should not inject MCP servers: %+v", opts.MCPServers)
	}
	if err := m.SetMCPPolicy("channel-1", "user-1", "generic-tools", true, "full"); err != nil {
		t.Fatalf("set policy: %v", err)
	}
	opts = m.agentOptsForChannel("channel-1")
	if len(opts.MCPServers) != 1 || opts.MCPServers[0].Name != "generic-tools" {
		t.Fatalf("expected generic MCP injection: %+v", opts.MCPServers)
	}
	var injectedEnv map[string]string
	if err := json.Unmarshal([]byte(opts.MCPServers[0].Env["MCP_PROXY_ENV_JSON"]), &injectedEnv); err != nil {
		t.Fatalf("proxy target env json: %v", err)
	}
	if injectedEnv["TOKEN"] != "token" {
		t.Fatalf("catalog env missing: %+v", injectedEnv)
	}
	if len(injectedEnv) != 1 {
		t.Fatalf("agent options should preserve only catalog env, got %+v", injectedEnv)
	}
	if !agentEnvContainsPrefix(opts.Env, "KIRO_HOME="+filepath.Join(dir, "kiro-agent-runtime")) {
		t.Fatalf("isolated KIRO_HOME missing: %+v", opts.Env)
	}
	if !agentEnvContainsPrefix(opts.Env, "KIRO_MCP_CONFIG="+filepath.Join(dir, "kiro-agent-runtime", "settings", "mcp.json")) {
		t.Fatalf("isolated KIRO_MCP_CONFIG missing: %+v", opts.Env)
	}
}

func TestManagerBuiltinMCPRequiresExplicitPolicy(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(ManagerConfig{DataDir: dir, GuildID: "guild-1"})
	defer m.StopAll()

	m.RegisterBuiltinMCP("bot-tools", []string{"mcp-bot"}, map[string]string{
		"DATA_DIR":       dir,
		"CRON_TIMEZONE":  "Asia/Taipei",
		"USAGE_TIMEZONE": "Asia/Taipei",
	})
	m.RegisterBuiltinMCP("mcp-discord", []string{"mcp-discord-server"}, map[string]string{
		"DATA_DIR": dir,
	})

	opts := m.agentOptsForChannel("channel-1")
	if len(opts.MCPServers) != 0 {
		t.Fatalf("builtin MCP must not be injected without explicit policy: %+v", opts.MCPServers)
	}

	views, err := m.MCPServerViews("channel-1")
	if err != nil {
		t.Fatalf("server views: %v", err)
	}
	var botTools *MCPServerView
	for i := range views {
		if views[i].Name == "bot-tools" {
			botTools = &views[i]
			break
		}
	}
	if botTools == nil || botTools.Policy.Enabled {
		t.Fatalf("builtin should be visible but disabled by default: %+v", views)
	}

	if err := m.SetMCPPolicy("channel-1", "user-1", "bot-tools", true, "full"); err != nil {
		t.Fatalf("enable builtin policy: %v", err)
	}
	if err := m.SetMCPPolicy("channel-1", "user-1", "mcp-discord", true, "full"); err != nil {
		t.Fatalf("enable mcp-discord policy: %v", err)
	}
	opts = m.agentOptsForChannel("channel-1")
	if len(opts.MCPServers) != 2 {
		t.Fatalf("explicitly enabled builtin should be injected: %+v", opts.MCPServers)
	}
	var botToolsEnv, discordEnv map[string]string
	for _, server := range opts.MCPServers {
		switch server.Name {
		case "bot-tools":
			botToolsEnv = proxyTargetEnv(t, server.Env)
		case "mcp-discord":
			discordEnv = proxyTargetEnv(t, server.Env)
		}
	}
	if botToolsEnv == nil || discordEnv == nil {
		t.Fatalf("expected bot-tools and mcp-discord envs, got %+v", opts.MCPServers)
	}
	targetEnv := botToolsEnv
	if targetEnv["DATA_DIR"] != dir {
		t.Fatalf("builtin env missing data dir: %+v", targetEnv)
	}
	if targetEnv["CRON_TIMEZONE"] != "Asia/Taipei" || targetEnv["USAGE_TIMEZONE"] != "Asia/Taipei" {
		t.Fatalf("builtin env missing timezones: %+v", targetEnv)
	}
	if targetEnv["BOT_TOOLS_CHANNEL_ID"] != "channel-1" || targetEnv["BOT_TOOLS_TARGET_CHANNEL_ID"] != "channel-1" || targetEnv["BOT_TOOLS_GUILD_ID"] != "guild-1" {
		t.Fatalf("builtin env missing channel binding: %+v", targetEnv)
	}
	if targetEnv["BOT_TOOLS_TARGET_STATE_PATH"] != filepath.Join(dir, "bot-tools-targets", "channel-1.json") {
		t.Fatalf("builtin env missing dynamic target state path: %+v", targetEnv)
	}
	for _, key := range []string{"BOT_TOOLS_CHANNEL_ID", "BOT_TOOLS_TARGET_CHANNEL_ID", "BOT_TOOLS_GUILD_ID", "BOT_TOOLS_TARGET_STATE_PATH"} {
		if _, ok := discordEnv[key]; ok {
			t.Fatalf("mcp-discord env includes bot-tools binding key %s: %+v", key, discordEnv)
		}
	}
	if err := m.SetBotToolsTargetState("channel-1", "thread-1"); err != nil {
		t.Fatalf("set target state: %v", err)
	}
	raw, err := os.ReadFile(targetEnv["BOT_TOOLS_TARGET_STATE_PATH"])
	if err != nil {
		t.Fatalf("read target state: %v", err)
	}
	if !strings.Contains(string(raw), `"target_channel_id":"thread-1"`) {
		t.Fatalf("target state = %s, want thread-1", raw)
	}
	m.ClearBotToolsTargetState("channel-1")
	if _, err := os.Stat(targetEnv["BOT_TOOLS_TARGET_STATE_PATH"]); !os.IsNotExist(err) {
		t.Fatalf("target state should be cleared, stat err=%v", err)
	}

	tempOpts := m.agentOptsForTempChannel("cron-job-1", "channel-1")
	var tempEnv, tempDiscordEnv map[string]string
	for _, server := range tempOpts.MCPServers {
		switch server.Name {
		case "bot-tools":
			tempEnv = proxyTargetEnv(t, server.Env)
		case "mcp-discord":
			tempDiscordEnv = proxyTargetEnv(t, server.Env)
		}
	}
	if tempEnv == nil || tempDiscordEnv == nil {
		t.Fatalf("expected temp bot-tools and mcp-discord envs, got %+v", tempOpts.MCPServers)
	}
	if tempEnv["BOT_TOOLS_CHANNEL_ID"] != "channel-1" || tempEnv["BOT_TOOLS_TARGET_CHANNEL_ID"] != "channel-1" {
		t.Fatalf("temp builtin env missing channel binding: %+v", tempEnv)
	}
	if tempEnv["BOT_TOOLS_TARGET_STATE_PATH"] != filepath.Join(dir, "bot-tools-targets", "cron-job-1.json") {
		t.Fatalf("temp target state path = %q, want cron-specific path", tempEnv["BOT_TOOLS_TARGET_STATE_PATH"])
	}
	for _, key := range []string{"BOT_TOOLS_CHANNEL_ID", "BOT_TOOLS_TARGET_CHANNEL_ID", "BOT_TOOLS_GUILD_ID", "BOT_TOOLS_TARGET_STATE_PATH"} {
		if _, ok := tempDiscordEnv[key]; ok {
			t.Fatalf("temp mcp-discord env includes bot-tools binding key %s: %+v", key, tempDiscordEnv)
		}
	}

	threadOpts := m.agentOptsForTarget("channel-1", "thread-1")
	var threadEnv map[string]string
	var threadDiscordEnv map[string]string
	for _, server := range threadOpts.MCPServers {
		switch server.Name {
		case "bot-tools":
			threadEnv = proxyTargetEnv(t, server.Env)
		case "mcp-discord":
			threadDiscordEnv = proxyTargetEnv(t, server.Env)
		}
	}
	if threadEnv == nil || threadDiscordEnv == nil {
		t.Fatalf("expected thread bot-tools and mcp-discord envs, got %+v", threadOpts.MCPServers)
	}
	if threadEnv["BOT_TOOLS_CHANNEL_ID"] != "channel-1" || threadEnv["BOT_TOOLS_TARGET_CHANNEL_ID"] != "thread-1" {
		t.Fatalf("builtin env missing thread target binding: %+v", threadEnv)
	}
	if threadEnv["CRON_TIMEZONE"] != "Asia/Taipei" || threadEnv["USAGE_TIMEZONE"] != "Asia/Taipei" {
		t.Fatalf("thread builtin env missing timezones: %+v", threadEnv)
	}
	if threadEnv["BOT_TOOLS_TARGET_STATE_PATH"] != filepath.Join(dir, "bot-tools-targets", "thread-1.json") {
		t.Fatalf("thread target state path = %q, want target-scoped thread state path", threadEnv["BOT_TOOLS_TARGET_STATE_PATH"])
	}
	for _, key := range []string{"BOT_TOOLS_CHANNEL_ID", "BOT_TOOLS_TARGET_CHANNEL_ID", "BOT_TOOLS_GUILD_ID", "BOT_TOOLS_TARGET_STATE_PATH"} {
		if _, ok := threadDiscordEnv[key]; ok {
			t.Fatalf("thread mcp-discord env includes bot-tools binding key %s: %+v", key, threadDiscordEnv)
		}
	}

	if err := m.SetMCPPolicy("channel-1", "user-1", "bot-tools", false, "full"); err != nil {
		t.Fatalf("disable builtin policy: %v", err)
	}
	if err := m.SetMCPPolicy("channel-1", "user-1", "mcp-discord", false, "full"); err != nil {
		t.Fatalf("disable mcp-discord policy: %v", err)
	}
	if got := m.agentOptsForChannel("channel-1").MCPServers; len(got) != 0 {
		t.Fatalf("explicit disabled builtin must not be injected: %+v", got)
	}
}

func TestManagerEnableDefaultBotToolsUsesSafeAllowlist(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(ManagerConfig{DataDir: dir, GuildID: "guild-1"})
	defer m.StopAll()

	m.RegisterBuiltinMCP("bot-tools", []string{"mcp-bot"}, map[string]string{"DATA_DIR": dir})
	if err := m.EnableDefaultBotTools("channel-1", "user-1"); err != nil {
		t.Fatalf("enable default bot tools: %v", err)
	}
	p, err := m.mcpPolicies.GetPolicy(context.Background(), "guild-1", "channel-1", "bot-tools")
	if err != nil {
		t.Fatalf("get policy: %v", err)
	}
	if !p.Enabled || p.AllowAllTools || p.ReadOnly || p.AllowDestructive {
		t.Fatalf("default bot-tools policy is not safe-write allowlist: %+v", p)
	}
	if tools := strings.Join(p.EffectiveTools(), ","); strings.Contains(tools, "bot_delete_cron") || strings.Contains(tools, "bot_delete_monitor") || strings.Contains(tools, "bot_send_message") || strings.Contains(tools, "bot_query_audit") || strings.Contains(tools, "bot_send_image_base64") || !strings.Contains(tools, "bot_send_file") || !strings.Contains(tools, "bot_send_image_url") || !strings.Contains(tools, "bot_query_channel_history") || !strings.Contains(tools, "bot_create_cron") || !strings.Contains(tools, "bot_update_cron") || !strings.Contains(tools, "bot_create_reminder") || !strings.Contains(tools, "bot_update_reminder") || !strings.Contains(tools, "bot_list_monitor") || !strings.Contains(tools, "bot_create_monitor") || !strings.Contains(tools, "bot_update_monitor") {
		t.Fatalf("unexpected default tools: %q", tools)
	}
	if !containsString(p.EffectiveTools(), botmcp.ToolResolveMentions) {
		t.Fatalf("bot-tools-only setup missing %s: %+v", botmcp.ToolResolveMentions, p.EffectiveTools())
	}
	servers := m.agentOptsForChannel("channel-1").MCPServers
	if len(servers) != 1 || servers[0].Name != "bot-tools" {
		t.Fatalf("bot-tools-only setup injected unexpected MCP servers: %+v", servers)
	}
}

func TestManagerEnableDefaultBotToolsKeepsMentionResolverInBotTools(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(ManagerConfig{DataDir: dir, GuildID: "guild-1"})
	defer m.StopAll()

	m.RegisterBuiltinMCP("bot-tools", []string{"mcp-bot"}, map[string]string{"DATA_DIR": dir})
	m.RegisterBuiltinMCP(mcpDiscordServerName, []string{"mcp-discord"}, map[string]string{"DATA_DIR": dir})
	if err := m.EnableDefaultBotTools("channel-1", "user-1"); err != nil {
		t.Fatalf("enable default bot tools: %v", err)
	}
	botPolicy, err := m.mcpPolicies.GetPolicy(context.Background(), "guild-1", "channel-1", "bot-tools")
	if err != nil {
		t.Fatalf("get bot-tools policy: %v", err)
	}
	if !containsString(botPolicy.EffectiveTools(), botmcp.ToolResolveMentions) {
		t.Fatalf("bot-tools default tools missing %s: %+v", botmcp.ToolResolveMentions, botPolicy.EffectiveTools())
	}
	discordPolicy, err := m.mcpPolicies.GetPolicy(context.Background(), "guild-1", "channel-1", mcpDiscordServerName)
	if err != nil {
		t.Fatalf("get mcp-discord policy: %v", err)
	}
	if discordPolicy.Enabled {
		t.Fatalf("default bot-tools setup unexpectedly enabled mcp-discord: %+v", discordPolicy)
	}
}

func TestManagerEnableDefaultBotToolsPreservesExistingMCPDiscordTools(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(ManagerConfig{DataDir: dir, GuildID: "guild-1"})
	defer m.StopAll()

	m.RegisterBuiltinMCP("bot-tools", []string{"mcp-bot"}, map[string]string{"DATA_DIR": dir})
	m.RegisterBuiltinMCP(mcpDiscordServerName, []string{"mcp-discord"}, map[string]string{"DATA_DIR": dir})
	if err := m.SetMCPTool("channel-1", "user-1", mcpDiscordServerName, "discord_read_messages", true); err != nil {
		t.Fatalf("enable existing mcp-discord tool: %v", err)
	}
	if err := m.EnableDefaultBotTools("channel-1", "user-2"); err != nil {
		t.Fatalf("enable default bot tools: %v", err)
	}
	p, err := m.mcpPolicies.GetPolicy(context.Background(), "guild-1", "channel-1", mcpDiscordServerName)
	if err != nil {
		t.Fatalf("get mcp-discord policy: %v", err)
	}
	if tools := p.EffectiveTools(); len(tools) != 1 || tools[0] != "discord_read_messages" {
		t.Fatalf("default bot-tools setup changed mcp-discord tools: %+v", tools)
	}
}

func TestManagerEnableDefaultBotToolsPreservesFullMCPDiscordPolicy(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(ManagerConfig{DataDir: dir, GuildID: "guild-1"})
	defer m.StopAll()

	m.RegisterBuiltinMCP("bot-tools", []string{"mcp-bot"}, map[string]string{"DATA_DIR": dir})
	m.RegisterBuiltinMCP(mcpDiscordServerName, []string{"mcp-discord"}, map[string]string{"DATA_DIR": dir})
	if err := m.SetMCPPolicy("channel-1", "user-1", mcpDiscordServerName, true, "full"); err != nil {
		t.Fatalf("enable full mcp-discord policy: %v", err)
	}
	if err := m.EnableDefaultBotTools("channel-1", "user-2"); err != nil {
		t.Fatalf("enable default bot tools: %v", err)
	}
	p, err := m.mcpPolicies.GetPolicy(context.Background(), "guild-1", "channel-1", mcpDiscordServerName)
	if err != nil {
		t.Fatalf("get mcp-discord policy: %v", err)
	}
	if !p.Enabled || !p.AllowAllTools || p.ReadOnly || !p.AllowDestructive || p.Preset != "full" {
		t.Fatalf("full mcp-discord policy was not preserved: %+v", p)
	}
}

func TestManagerAuditPromptMCPServersBypassChannelPolicyWithScopedAuditToolOnly(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(ManagerConfig{DataDir: dir, GuildID: "guild-1"})
	defer m.StopAll()

	m.RegisterBuiltinMCP("bot-tools", []string{"mcp-bot"}, map[string]string{"DATA_DIR": dir})
	if got := m.agentOptsForChannel("channel-1").MCPServers; len(got) != 0 {
		t.Fatalf("ordinary channel agent should not get bot-tools by default: %+v", got)
	}

	servers, err := m.auditPromptMCPServers("channel-1", "thread-1")
	if err != nil {
		t.Fatalf("audit prompt mcp servers: %v", err)
	}
	if len(servers) != 1 || servers[0].Name != "bot-tools" {
		t.Fatalf("audit prompt servers = %+v, want only bot-tools", servers)
	}
	var allowed []string
	if err := json.Unmarshal([]byte(servers[0].Env["MCP_PROXY_ALLOWED_TOOLS_JSON"]), &allowed); err != nil {
		t.Fatalf("allowed tools json: %v", err)
	}
	if len(allowed) != 1 || allowed[0] != botmcp.ToolQueryAudit {
		t.Fatalf("allowed tools = %+v, want only %s", allowed, botmcp.ToolQueryAudit)
	}
	targetEnv := proxyTargetEnv(t, servers[0].Env)
	if targetEnv["BOT_TOOLS_CHANNEL_ID"] != "channel-1" || targetEnv["BOT_TOOLS_TARGET_CHANNEL_ID"] != "thread-1" || targetEnv["BOT_TOOLS_GUILD_ID"] != "guild-1" {
		t.Fatalf("audit prompt target binding = %+v", targetEnv)
	}
	if targetEnv["BOT_TOOLS_TARGET_STATE_PATH"] != filepath.Join(dir, "bot-tools-targets", "thread-1.json") {
		t.Fatalf("audit prompt target state path = %q, want target-scoped thread state path", targetEnv["BOT_TOOLS_TARGET_STATE_PATH"])
	}
}

func TestLegacyDefaultBotToolsPolicyDropsEgressTools(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenMCPPolicyStore(dir)
	if err != nil {
		t.Fatalf("open policy store: %v", err)
	}
	defer store.Close()

	legacy := defaultMCPPolicy("guild-1", "channel-1", "bot-tools")
	legacy.Enabled = true
	legacy.Preset = "safe-write"
	legacy.ReadOnly = false
	legacy.AllowAllTools = false
	legacy.AllowDestructive = false
	legacy.AllowedTools = []string{
		"bot_data_summary",
		"bot_list_channel_data",
		"bot_list_cron",
		"bot_query_audit",
		"bot_send_message",
		"bot_send_file",
		"bot_create_cron",
	}
	if err := store.SetPolicy(context.Background(), legacy); err != nil {
		t.Fatalf("set legacy policy: %v", err)
	}

	got, err := store.GetPolicy(context.Background(), "guild-1", "channel-1", "bot-tools")
	if err != nil {
		t.Fatalf("get policy: %v", err)
	}
	tools := strings.Join(got.EffectiveTools(), ",")
	if strings.Contains(tools, "bot_send_message") {
		t.Fatalf("legacy default message egress tool was not removed: %+v", got.EffectiveTools())
	}
	if strings.Contains(tools, "bot_query_audit") {
		t.Fatalf("legacy default audit query tool was not removed: %+v", got.EffectiveTools())
	}
	if !strings.Contains(tools, "bot_create_cron") || !strings.Contains(tools, "bot_create_reminder") || !strings.Contains(tools, "bot_send_file") || !strings.Contains(tools, "bot_send_image_url") || !strings.Contains(tools, "bot_query_channel_history") || !strings.Contains(tools, "bot_list_monitor") || !strings.Contains(tools, "bot_create_monitor") || !strings.Contains(tools, "bot_update_monitor") || strings.Contains(tools, "bot_send_image_base64") {
		t.Fatalf("legacy normalization removed allowed default tools: %+v", got.EffectiveTools())
	}
}

func TestLegacySafeDefaultBotToolsPolicyAddsReminderTool(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenMCPPolicyStore(dir)
	if err != nil {
		t.Fatalf("open policy store: %v", err)
	}
	defer store.Close()

	legacy := defaultMCPPolicy("guild-1", "channel-1", "bot-tools")
	legacy.Enabled = true
	legacy.Preset = "safe-write"
	legacy.ReadOnly = false
	legacy.AllowAllTools = false
	legacy.AllowDestructive = false
	legacy.AllowedTools = []string{
		"bot_data_summary",
		"bot_list_channel_data",
		"bot_list_cron",
		"bot_send_file",
		"bot_create_cron",
	}
	if err := store.SetPolicy(context.Background(), legacy); err != nil {
		t.Fatalf("set legacy policy: %v", err)
	}

	got, err := store.GetPolicy(context.Background(), "guild-1", "channel-1", "bot-tools")
	if err != nil {
		t.Fatalf("get policy: %v", err)
	}
	if !containsString(got.EffectiveTools(), "bot_create_reminder") {
		t.Fatalf("legacy safe default policy did not gain reminder tool: %+v", got.EffectiveTools())
	}
}

func TestLegacySafeDefaultBotToolsPolicyAddsUpdateTool(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenMCPPolicyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	legacy := defaultMCPPolicy("guild-1", "channel-1", "bot-tools")
	legacy.Enabled, legacy.Preset, legacy.ReadOnly = true, "safe-write", false
	legacy.AllowAllTools, legacy.AllowDestructive = false, false
	legacy.AllowedTools = []string{"bot_data_summary", "bot_list_channel_data", "bot_list_cron", "bot_send_file", "bot_create_cron", "bot_create_reminder"}
	if err := store.SetPolicy(context.Background(), legacy); err != nil {
		t.Fatal(err)
	}
	got, err := store.GetPolicy(context.Background(), "guild-1", "channel-1", "bot-tools")
	if err != nil {
		t.Fatal(err)
	}
	if !containsString(got.EffectiveTools(), "bot_update_cron") {
		t.Fatalf("legacy safe default policy did not gain update tool: %+v", got.EffectiveTools())
	}
	if !containsString(got.EffectiveTools(), "bot_send_image_url") {
		t.Fatalf("legacy safe default policy did not gain URL image egress tool: %+v", got.EffectiveTools())
	}
	if !containsString(got.EffectiveTools(), "bot_query_channel_history") {
		t.Fatalf("legacy safe default policy did not gain channel history query tool: %+v", got.EffectiveTools())
	}
}

func TestPreviousSafeDefaultBotToolsPolicyAddsNewHistoryTool(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenMCPPolicyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	previous := defaultMCPPolicy("guild-1", "channel-1", "bot-tools")
	previous.Enabled, previous.Preset, previous.ReadOnly = true, "safe-write", false
	previous.AllowAllTools, previous.AllowDestructive = false, false
	previous.AllowedTools = []string{"bot_data_summary", "bot_list_channel_data", "bot_list_cron", "bot_send_file", "bot_create_cron", "bot_create_reminder", "bot_update_cron"}
	if err := store.SetPolicy(context.Background(), previous); err != nil {
		t.Fatal(err)
	}
	got, err := store.GetPolicy(context.Background(), "guild-1", "channel-1", "bot-tools")
	if err != nil {
		t.Fatal(err)
	}
	if !containsString(got.EffectiveTools(), "bot_send_image_url") || !containsString(got.EffectiveTools(), "bot_query_channel_history") || !containsString(got.EffectiveTools(), "bot_list_monitor") || !containsString(got.EffectiveTools(), "bot_create_monitor") || !containsString(got.EffectiveTools(), "bot_update_monitor") || containsString(got.EffectiveTools(), "bot_send_image_base64") {
		t.Fatalf("previous safe default policy did not gain current safe tools: %+v", got.EffectiveTools())
	}
}

func TestImmediatePreviousSafeDefaultBotToolsPolicyReplacesBase64ImageTool(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenMCPPolicyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	previous := defaultMCPPolicy("guild-1", "channel-1", "bot-tools")
	previous.Enabled, previous.Preset, previous.ReadOnly = true, "safe-write", false
	previous.AllowAllTools, previous.AllowDestructive = false, false
	previous.AllowedTools = []string{
		"bot_data_summary",
		"bot_list_channel_data",
		"bot_list_cron",
		"bot_send_file",
		"bot_create_cron",
		"bot_create_reminder",
		"bot_update_cron",
		"bot_send_image_base64",
		"bot_query_channel_history",
	}
	if err := store.SetPolicy(context.Background(), previous); err != nil {
		t.Fatal(err)
	}
	got, err := store.GetPolicy(context.Background(), "guild-1", "channel-1", "bot-tools")
	if err != nil {
		t.Fatal(err)
	}
	if !containsString(got.EffectiveTools(), "bot_send_image_url") || !containsString(got.EffectiveTools(), "bot_list_monitor") || !containsString(got.EffectiveTools(), "bot_create_monitor") || !containsString(got.EffectiveTools(), "bot_update_monitor") || containsString(got.EffectiveTools(), "bot_send_image_base64") {
		t.Fatalf("immediate previous safe default policy did not replace base64 image egress: %+v", got.EffectiveTools())
	}
}

func TestPreviousSafeDefaultBotToolsPolicyAddsMonitorTools(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenMCPPolicyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	previous := defaultMCPPolicy("guild-1", "channel-1", "bot-tools")
	previous.Enabled, previous.Preset, previous.ReadOnly = true, "safe-write", false
	previous.AllowAllTools, previous.AllowDestructive = false, false
	previous.AllowedTools = []string{
		"bot_data_summary",
		"bot_list_channel_data",
		"bot_list_cron",
		"bot_send_file",
		"bot_create_cron",
		"bot_create_reminder",
		"bot_update_cron",
		"bot_send_image_url",
		"bot_query_channel_history",
	}
	if err := store.SetPolicy(context.Background(), previous); err != nil {
		t.Fatal(err)
	}
	got, err := store.GetPolicy(context.Background(), "guild-1", "channel-1", "bot-tools")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"bot_list_monitor", "bot_create_monitor", "bot_update_monitor"} {
		if !containsString(got.EffectiveTools(), want) {
			t.Fatalf("previous safe default policy did not gain %s: %+v", want, got.EffectiveTools())
		}
	}
	if containsString(got.EffectiveTools(), "bot_delete_monitor") {
		t.Fatalf("previous safe default policy gained destructive monitor delete: %+v", got.EffectiveTools())
	}
}

func TestImmediatePreviousFullSafeDefaultBotToolsPolicyAddsMonitorTools(t *testing.T) {
	p := defaultMCPPolicy("guild-1", "channel-1", "bot-tools")
	p.Enabled, p.Preset, p.ReadOnly = true, "safe-write", false
	p.AllowAllTools, p.AllowDestructive = false, false
	p.AllowedTools = removeStringSet(append([]string(nil), botmcp.DefaultSafeToolNamesForA2A(false)...), monitorBotToolNames())

	got := normalizeLegacyDefaultBotToolsPolicy(p)
	if !sameStringSet(got.EffectiveTools(), botmcp.DefaultSafeToolNamesForA2A(false)) {
		t.Fatalf("immediate previous full safe default = %+v, want %+v", got.EffectiveTools(), botmcp.DefaultSafeToolNamesForA2A(false))
	}
}

func TestImmediatePreviousFullA2ASafeDefaultBotToolsPolicyAddsMonitorTools(t *testing.T) {
	p := defaultMCPPolicy("guild-1", "channel-1", "bot-tools")
	p.Enabled, p.Preset, p.ReadOnly = true, "safe-write", false
	p.AllowAllTools, p.AllowDestructive = false, false
	p.AllowedTools = removeStringSet(append([]string(nil), botmcp.DefaultSafeToolNamesForA2A(true)...), monitorBotToolNames())

	got := normalizeLegacyDefaultBotToolsPolicy(p)
	if !sameStringSet(got.EffectiveTools(), botmcp.DefaultSafeToolNamesForA2A(true)) {
		t.Fatalf("immediate previous full A2A safe default = %+v, want %+v", got.EffectiveTools(), botmcp.DefaultSafeToolNamesForA2A(true))
	}
}

func TestImmediatePreviousSafeDefaultBotToolsPolicyAddsReminderUpdate(t *testing.T) {
	for _, a2aEnabled := range []bool{false, true} {
		p := defaultMCPPolicy("guild-1", "channel-1", "bot-tools")
		p.Enabled, p.Preset, p.ReadOnly = true, "safe-write", false
		p.AllowAllTools, p.AllowDestructive = false, false
		p.AllowedTools = removeStringSet(append([]string(nil), botmcp.DefaultSafeToolNamesForA2A(a2aEnabled)...), []string{botmcp.ToolUpdateReminder})

		got := normalizeLegacyDefaultBotToolsPolicy(p)
		if !sameStringSet(got.EffectiveTools(), botmcp.DefaultSafeToolNamesForA2A(a2aEnabled)) {
			t.Fatalf("a2a=%v previous safe default = %+v, want %+v", a2aEnabled, got.EffectiveTools(), botmcp.DefaultSafeToolNamesForA2A(a2aEnabled))
		}
	}
}

func TestCustomPartialBotToolsPolicyWithImageDoesNotGainHistoryTool(t *testing.T) {
	p := defaultMCPPolicy("guild-1", "channel-1", "bot-tools")
	p.Enabled = true
	p.Preset = "safe-write"
	p.ReadOnly = false
	p.AllowAllTools = false
	p.AllowDestructive = false
	p.AllowedTools = []string{"bot_data_summary", "bot_list_channel_data", "bot_list_cron", "bot_send_file", "bot_create_cron", "bot_send_image_base64"}

	got := normalizeLegacyDefaultBotToolsPolicy(p)
	if containsString(got.EffectiveTools(), "bot_query_channel_history") {
		t.Fatalf("custom partial allowlist gained channel history query tool: %+v", got.EffectiveTools())
	}
	if containsString(got.EffectiveTools(), "bot_update_cron") || containsString(got.EffectiveTools(), "bot_update_reminder") || containsString(got.EffectiveTools(), "bot_create_reminder") || containsString(got.EffectiveTools(), "bot_send_image_url") {
		t.Fatalf("custom partial allowlist gained unrelated default tools: %+v", got.EffectiveTools())
	}
}

func TestCustomBotToolsPolicyWithA2ADelegateGainsA2AControlTools(t *testing.T) {
	p := defaultMCPPolicy("guild-1", "channel-1", "bot-tools")
	p.Enabled = true
	p.Preset = "safe-write"
	p.ReadOnly = false
	p.AllowAllTools = false
	p.AllowDestructive = false
	p.AllowedTools = []string{
		botmcp.ToolA2ADelegate,
		botmcp.ToolA2ACancel,
		botmcp.ToolA2AInputReply,
		botmcp.ToolA2APolicyPlan,
		botmcp.ToolA2APolicyApply,
	}

	got := normalizeLegacyDefaultBotToolsPolicy(p)
	for _, want := range []string{
		botmcp.ToolA2APeers,
		botmcp.ToolA2ATaskStatus,
		botmcp.ToolA2ATrustPeer,
		botmcp.ToolA2ADelegate,
		botmcp.ToolA2ACancel,
		botmcp.ToolA2AInputReply,
		botmcp.ToolA2AAuthReply,
	} {
		if !containsString(got.EffectiveTools(), want) {
			t.Fatalf("custom A2A allowlist did not gain %s: %+v", want, got.EffectiveTools())
		}
	}
	for _, retired := range []string{botmcp.ToolA2APolicyGet, botmcp.ToolA2ARuntimePreflight, botmcp.ToolA2APolicyPlan, botmcp.ToolA2APolicyApply} {
		if containsString(got.EffectiveTools(), retired) {
			t.Fatalf("custom A2A allowlist retained retired tool %s: %+v", retired, got.EffectiveTools())
		}
	}
	if containsString(got.EffectiveTools(), botmcp.ToolSendMessage) || containsString(got.EffectiveTools(), botmcp.ToolQueryAudit) {
		t.Fatalf("custom A2A allowlist gained unrelated sensitive tools: %+v", got.EffectiveTools())
	}
}

func TestCustomBotToolsPolicyWithReadOnlyA2ADoesNotGainWriteTools(t *testing.T) {
	p := defaultMCPPolicy("guild-1", "channel-1", "bot-tools")
	p.Enabled = true
	p.Preset = "safe-write"
	p.ReadOnly = false
	p.AllowAllTools = false
	p.AllowDestructive = false
	p.AllowedTools = []string{botmcp.ToolA2APeers, botmcp.ToolA2ATaskStatus}

	got := normalizeLegacyDefaultBotToolsPolicy(p)
	for _, want := range []string{botmcp.ToolA2APeers, botmcp.ToolA2ATaskStatus} {
		if !containsString(got.EffectiveTools(), want) {
			t.Fatalf("custom read-only A2A allowlist lost %s: %+v", want, got.EffectiveTools())
		}
	}
	for _, blocked := range []string{botmcp.ToolA2ATrustPeer, botmcp.ToolA2ADelegate, botmcp.ToolA2ACancel, botmcp.ToolA2AInputReply, botmcp.ToolA2AAuthReply} {
		if containsString(got.EffectiveTools(), blocked) {
			t.Fatalf("custom read-only A2A allowlist gained write tool %s: %+v", blocked, got.EffectiveTools())
		}
	}
}

func TestCustomBotToolsPolicyWithoutA2AStaysNarrow(t *testing.T) {
	p := defaultMCPPolicy("guild-1", "channel-1", "bot-tools")
	p.Enabled = true
	p.Preset = "safe-write"
	p.ReadOnly = false
	p.AllowAllTools = false
	p.AllowDestructive = false
	p.AllowedTools = []string{botmcp.ToolDataSummary}

	got := normalizeLegacyDefaultBotToolsPolicy(p)
	if len(got.EffectiveTools()) != 1 || !containsString(got.EffectiveTools(), botmcp.ToolDataSummary) {
		t.Fatalf("custom non-A2A allowlist changed: %+v", got.EffectiveTools())
	}
}

func TestCustomBotToolsPolicyKeepsExplicitSensitiveTools(t *testing.T) {
	p := defaultMCPPolicy("guild-1", "channel-1", "bot-tools")
	p.Enabled = true
	p.Preset = "safe-write"
	p.ReadOnly = false
	p.AllowAllTools = false
	p.AllowDestructive = false
	p.AllowedTools = []string{"bot_send_message", "bot_query_audit"}

	got := normalizeLegacyDefaultBotToolsPolicy(p)
	if !containsString(got.EffectiveTools(), "bot_send_message") {
		t.Fatalf("custom explicit egress tool should be preserved: %+v", got.EffectiveTools())
	}
	if !containsString(got.EffectiveTools(), "bot_query_audit") {
		t.Fatalf("custom explicit audit query tool should be preserved: %+v", got.EffectiveTools())
	}
}

func TestManagerEnableDefaultBotToolsOverwritesExistingFullPolicy(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(ManagerConfig{DataDir: dir, GuildID: "guild-1"})
	defer m.StopAll()

	m.RegisterBuiltinMCP("bot-tools", []string{"mcp-bot"}, map[string]string{"DATA_DIR": dir})
	if err := m.SetMCPPolicy("channel-1", "user-1", "bot-tools", true, "full"); err != nil {
		t.Fatalf("set full policy: %v", err)
	}
	if err := m.EnableDefaultBotTools("channel-1", "user-2"); err != nil {
		t.Fatalf("enable default bot tools: %v", err)
	}
	p, err := m.mcpPolicies.GetPolicy(context.Background(), "guild-1", "channel-1", "bot-tools")
	if err != nil {
		t.Fatalf("get policy: %v", err)
	}
	if !p.Enabled || p.AllowAllTools || p.ReadOnly || p.AllowDestructive || p.Preset != "safe-write" {
		t.Fatalf("default bot-tools should overwrite full access with safe allowlist: %+v", p)
	}
	for _, want := range botmcp.DefaultSafeToolNames() {
		if !containsString(p.EffectiveTools(), want) {
			t.Fatalf("default tools missing %q: %+v", want, p.EffectiveTools())
		}
	}
	if len(p.EffectiveTools()) != len(botmcp.DefaultSafeToolNames()) {
		t.Fatalf("default tools = %+v, want exactly %+v", p.EffectiveTools(), botmcp.DefaultSafeToolNames())
	}
}

func TestMentionBridgeMigrationMovesResolverIntoBotTools(t *testing.T) {
	dir := t.TempDir()
	sink := &recordingAuditSink{}
	m := NewManager(ManagerConfig{DataDir: dir, GuildID: "guild-1", Audit: sink})
	defer m.StopAll()

	ctx := context.Background()
	if err := m.mcpPolicies.SetPolicy(ctx, MCPChannelPolicy{
		GuildID:      "guild-1",
		ChannelID:    "channel-1",
		ServerName:   "bot-tools",
		Enabled:      true,
		ReadOnly:     false,
		AllowedTools: []string{botmcp.ToolCurrentTime},
		UpdatedBy:    "user-1",
	}); err != nil {
		t.Fatalf("seed bot-tools policy: %v", err)
	}
	if err := m.mcpPolicies.SetPolicy(ctx, MCPChannelPolicy{
		GuildID:      "guild-1",
		ChannelID:    "channel-1",
		ServerName:   mcpDiscordServerName,
		Enabled:      true,
		ReadOnly:     false,
		Preset:       "safe-write",
		AllowedTools: []string{retiredDiscordResolveMentions},
		UpdatedBy:    "user-1",
	}); err != nil {
		t.Fatalf("seed mcp-discord policy: %v", err)
	}

	m.SetBotID("bot-1")
	discordPolicy, err := m.mcpPolicies.GetPolicy(ctx, "guild-1", "channel-1", mcpDiscordServerName)
	if err != nil {
		t.Fatalf("get migrated mcp-discord policy: %v", err)
	}
	if discordPolicy.Enabled || !discordPolicy.ReadOnly || len(discordPolicy.AllowedTools) != 0 {
		t.Fatalf("retired mcp-discord resolver policy remains active: %+v", discordPolicy)
	}
	botPolicy, err := m.mcpPolicies.GetPolicy(ctx, "guild-1", "channel-1", "bot-tools")
	if err != nil {
		t.Fatalf("get migrated bot-tools policy: %v", err)
	}
	if !containsString(botPolicy.AllowedTools, botmcp.ToolCurrentTime) || !containsString(botPolicy.AllowedTools, botmcp.ToolResolveMentions) {
		t.Fatalf("bot-tools mention resolver migration = %+v", botPolicy.AllowedTools)
	}
	applied, err := m.mcpPolicies.MigrationApplied(ctx, mcpMentionBridgeMigrationV2)
	if err != nil || !applied {
		t.Fatalf("mention migration applied = %v, %v", applied, err)
	}
	events := sink.Snapshot()
	if len(events) != 2 {
		t.Fatalf("mention migration audit events = %+v, want two policy updates", events)
	}
	for _, event := range events {
		if event.Type != "mcp_policy_updated" || event.ChannelID != "channel-1" ||
			event.UserID != "system:migration:"+mcpMentionBridgeMigrationV2 ||
			event.Source != "migration" || event.Status != "updated" {
			t.Fatalf("unexpected mention migration audit event: %+v", event)
		}
		if event.Metadata["action"] != "mention_bridge_migration" ||
			event.Metadata["migration_key"] != mcpMentionBridgeMigrationV2 {
			t.Fatalf("unexpected mention migration audit metadata: %+v", event.Metadata)
		}
	}
	if events[0].Metadata["server_name"] != "bot-tools" ||
		events[0].Metadata["added_tool"] != botmcp.ToolResolveMentions {
		t.Fatalf("unexpected bot-tools migration audit metadata: %+v", events[0].Metadata)
	}
	if events[1].Metadata["server_name"] != mcpDiscordServerName ||
		events[1].Metadata["removed_tool"] != retiredDiscordResolveMentions {
		t.Fatalf("unexpected mcp-discord migration audit metadata: %+v", events[1].Metadata)
	}
}

func TestMentionBridgeMigrationMovesResolverFromAllowAllDiscordPolicy(t *testing.T) {
	dir := t.TempDir()
	sink := &recordingAuditSink{}
	m := NewManager(ManagerConfig{DataDir: dir, GuildID: "guild-1", Audit: sink})
	defer m.StopAll()

	ctx := context.Background()
	if err := m.mcpPolicies.SetPolicy(ctx, MCPChannelPolicy{
		GuildID:      "guild-1",
		ChannelID:    "channel-1",
		ServerName:   "bot-tools",
		Enabled:      true,
		AllowedTools: []string{botmcp.ToolCurrentTime},
		UpdatedBy:    "user-1",
	}); err != nil {
		t.Fatalf("seed bot-tools policy: %v", err)
	}
	if err := m.mcpPolicies.SetPolicy(ctx, MCPChannelPolicy{
		GuildID:          "guild-1",
		ChannelID:        "channel-1",
		ServerName:       mcpDiscordServerName,
		Enabled:          true,
		AllowAllTools:    true,
		AllowDestructive: true,
		Preset:           "full",
		UpdatedBy:        "user-1",
	}); err != nil {
		t.Fatalf("seed full mcp-discord policy: %v", err)
	}

	m.SetBotID("bot-1")

	botPolicy, err := m.mcpPolicies.getStoredPolicy(ctx, "guild-1", "channel-1", "bot-tools")
	if err != nil {
		t.Fatalf("get stored bot-tools policy: %v", err)
	}
	if !containsString(botPolicy.AllowedTools, botmcp.ToolResolveMentions) {
		t.Fatalf("allow-all resolver migration missing bot resolver: %+v", botPolicy.AllowedTools)
	}
	discordPolicy, err := m.mcpPolicies.getStoredPolicy(ctx, "guild-1", "channel-1", mcpDiscordServerName)
	if err != nil {
		t.Fatalf("get stored mcp-discord policy: %v", err)
	}
	if !discordPolicy.Enabled || !discordPolicy.AllowAllTools || discordPolicy.UpdatedBy != "user-1" {
		t.Fatalf("allow-all mcp-discord policy changed unexpectedly: %+v", discordPolicy)
	}
	events := sink.Snapshot()
	if len(events) != 1 || events[0].Metadata["server_name"] != "bot-tools" ||
		events[0].Metadata["added_tool"] != botmcp.ToolResolveMentions {
		t.Fatalf("allow-all resolver migration audit events = %+v", events)
	}
}

func TestMentionBridgeMigrationPersistsAndAuditsLegacyDefaultResolver(t *testing.T) {
	dir := t.TempDir()
	sink := &recordingAuditSink{}
	m := NewManager(ManagerConfig{DataDir: dir, GuildID: "guild-1", Audit: sink})
	defer m.StopAll()

	ctx := context.Background()
	if err := m.mcpPolicies.SetPolicy(ctx, MCPChannelPolicy{
		GuildID:    "guild-1",
		ChannelID:  "channel-1",
		ServerName: "bot-tools",
		Enabled:    true,
		Preset:     "safe-write",
		AllowedTools: []string{
			"bot_create_cron",
			"bot_data_summary",
			"bot_list_channel_data",
			"bot_list_cron",
			"bot_send_file",
		},
		UpdatedBy: "user-1",
	}); err != nil {
		t.Fatalf("seed legacy bot-tools policy: %v", err)
	}
	if err := m.mcpPolicies.SetPolicy(ctx, MCPChannelPolicy{
		GuildID:      "guild-1",
		ChannelID:    "channel-1",
		ServerName:   mcpDiscordServerName,
		Enabled:      true,
		AllowedTools: []string{retiredDiscordResolveMentions},
		UpdatedBy:    "user-1",
	}); err != nil {
		t.Fatalf("seed mcp-discord policy: %v", err)
	}

	m.SetBotID("bot-1")

	stored, err := m.mcpPolicies.getStoredPolicy(ctx, "guild-1", "channel-1", "bot-tools")
	if err != nil {
		t.Fatalf("get stored bot-tools policy: %v", err)
	}
	if !containsString(stored.AllowedTools, botmcp.ToolResolveMentions) {
		t.Fatalf("stored bot-tools policy missing migrated resolver: %+v", stored.AllowedTools)
	}
	events := sink.Snapshot()
	if len(events) != 2 || events[0].Metadata["server_name"] != "bot-tools" ||
		events[0].Metadata["added_tool"] != botmcp.ToolResolveMentions {
		t.Fatalf("legacy default resolver migration audit events = %+v", events)
	}
}

func TestMentionBridgeMigrationDoesNotGrantResolverFromInactiveDiscordPolicy(t *testing.T) {
	tests := []struct {
		name     string
		enabled  bool
		readOnly bool
	}{
		{name: "disabled", enabled: false},
		{name: "read-only", enabled: true, readOnly: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			sink := &recordingAuditSink{}
			m := NewManager(ManagerConfig{DataDir: dir, GuildID: "guild-1", Audit: sink})
			defer m.StopAll()

			ctx := context.Background()
			if err := m.mcpPolicies.SetPolicy(ctx, MCPChannelPolicy{
				GuildID:    "guild-1",
				ChannelID:  "channel-1",
				ServerName: "bot-tools",
				Enabled:    true,
				Preset:     "safe-write",
				AllowedTools: []string{
					"bot_create_cron",
					"bot_data_summary",
					"bot_list_channel_data",
					"bot_list_cron",
					"bot_send_file",
				},
				UpdatedBy: "user-1",
			}); err != nil {
				t.Fatalf("seed bot-tools policy: %v", err)
			}
			if err := m.mcpPolicies.SetPolicy(ctx, MCPChannelPolicy{
				GuildID:      "guild-1",
				ChannelID:    "channel-1",
				ServerName:   mcpDiscordServerName,
				Enabled:      tt.enabled,
				ReadOnly:     tt.readOnly,
				AllowedTools: []string{retiredDiscordResolveMentions},
				UpdatedBy:    "user-1",
			}); err != nil {
				t.Fatalf("seed inactive mcp-discord policy: %v", err)
			}

			m.SetBotID("bot-1")

			botPolicy, err := m.mcpPolicies.getStoredPolicy(ctx, "guild-1", "channel-1", "bot-tools")
			if err != nil {
				t.Fatalf("get stored bot-tools policy: %v", err)
			}
			if containsString(botPolicy.AllowedTools, botmcp.ToolResolveMentions) {
				t.Fatalf("inactive mcp-discord policy granted bot resolver: %+v", botPolicy.AllowedTools)
			}
			effectiveBotPolicy, err := m.mcpPolicies.GetPolicy(ctx, "guild-1", "channel-1", "bot-tools")
			if err != nil {
				t.Fatalf("get effective bot-tools policy: %v", err)
			}
			if containsString(effectiveBotPolicy.AllowedTools, botmcp.ToolResolveMentions) ||
				containsString(effectiveBotPolicy.EffectiveTools(), botmcp.ToolResolveMentions) {
				t.Fatalf("inactive mcp-discord policy gained effective bot resolver: %+v", effectiveBotPolicy.AllowedTools)
			}
			discordPolicy, err := m.mcpPolicies.getStoredPolicy(ctx, "guild-1", "channel-1", mcpDiscordServerName)
			if err != nil {
				t.Fatalf("get stored mcp-discord policy: %v", err)
			}
			if containsString(discordPolicy.AllowedTools, retiredDiscordResolveMentions) {
				t.Fatalf("inactive mcp-discord policy retained retired resolver: %+v", discordPolicy.AllowedTools)
			}
			events := sink.Snapshot()
			if len(events) != 1 || events[0].Metadata["server_name"] != mcpDiscordServerName ||
				events[0].Metadata["removed_tool"] != retiredDiscordResolveMentions {
				t.Fatalf("inactive resolver migration audit events = %+v", events)
			}
		})
	}
}

func TestLegacyMCPMigrationDoesNotEnableFreshInstall(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "mcp.json")
	if err := os.WriteFile(cfgPath, []byte(`{"mcpServers":{"legacy-tools":{"command":"/tmp/legacy-mcp"}}}`), 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	t.Setenv("KIRO_MCP_CONFIG", cfgPath)
	store, err := NewSessionStore(dir)
	if err != nil {
		t.Fatalf("session store: %v", err)
	}
	m := NewManager(ManagerConfig{DataDir: dir, Store: store, GuildID: "guild-1", BotID: "bot-1"})
	defer m.StopAll()

	if got := m.agentOptsForChannel("channel-1").MCPServers; len(got) != 0 {
		t.Fatalf("fresh install must not auto-enable MCP servers: %+v", got)
	}

	applied, err := m.mcpPolicies.MigrationApplied(context.Background(), mcpLegacyMigrationV1)
	if err != nil {
		t.Fatalf("migration applied check: %v", err)
	}
	if !applied {
		t.Fatal("fresh install should still mark legacy migration complete")
	}
}

func TestLegacyMCPMigrationEnablesCatalogForKnownChannels(t *testing.T) {
	dir := t.TempDir()
	sink := &recordingAuditSink{}
	cfgPath := filepath.Join(dir, "mcp.json")
	if err := os.WriteFile(cfgPath, []byte(`{"mcpServers":{"legacy-tools":{"command":"/tmp/legacy-mcp"}}}`), 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	t.Setenv("KIRO_MCP_CONFIG", cfgPath)
	store, err := NewSessionStore(dir)
	if err != nil {
		t.Fatalf("session store: %v", err)
	}
	if err := store.Set("channel-1", &Session{SessionID: "legacy-session"}); err != nil {
		t.Fatalf("write legacy session: %v", err)
	}

	m := NewManager(ManagerConfig{DataDir: dir, Store: store, GuildID: "guild-1", BotID: "bot-1", Audit: sink})
	defer m.StopAll()

	opts := m.agentOptsForChannel("channel-1")
	if !mcpServerConfigsContain(opts.MCPServers, "legacy-tools") {
		t.Fatalf("legacy channel should get full catalog access for legacy-tools: %+v", opts.MCPServers)
	}
	p, err := m.mcpPolicies.GetPolicy(context.Background(), "guild-1", "channel-1", "legacy-tools")
	if err != nil {
		t.Fatalf("get migrated policy: %v", err)
	}
	if !p.Enabled || !p.AllowAllTools || p.UpdatedBy != "system:migration:"+mcpLegacyMigrationV1 {
		t.Fatalf("unexpected migrated policy: %+v", p)
	}
	events := sink.Snapshot()
	if len(events) != len(m.mcpPolicies.Catalog()) {
		t.Fatalf("legacy migration audit event count = %d, want one per catalog policy (%d)", len(events), len(m.mcpPolicies.Catalog()))
	}
	foundLegacyTools := false
	for _, event := range events {
		if event.Type != "mcp_policy_updated" || event.ChannelID != "channel-1" ||
			event.UserID != "system:migration:"+mcpLegacyMigrationV1 ||
			event.Source != "migration" || event.Status != "updated" ||
			event.Metadata["action"] != "legacy_catalog_migration" ||
			event.Metadata["migration_key"] != mcpLegacyMigrationV1 {
			t.Fatalf("unexpected legacy migration audit event: %+v", event)
		}
		if event.Metadata["server_name"] == "legacy-tools" {
			foundLegacyTools = true
		}
	}
	if !foundLegacyTools {
		t.Fatalf("legacy-tools policy audit event missing: %+v", events)
	}

	if got := m.agentOptsForChannel("new-channel").MCPServers; len(got) != 0 {
		t.Fatalf("new channel must remain disabled after migration: %+v", got)
	}
}

func TestLegacyMCPMigrationRunsAfterBotIDIsKnown(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "mcp.json")
	if err := os.WriteFile(cfgPath, []byte(`{"mcpServers":{"legacy-tools":{"command":"/tmp/legacy-mcp"}}}`), 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	t.Setenv("KIRO_MCP_CONFIG", cfgPath)
	store, err := NewSessionStore(dir)
	if err != nil {
		t.Fatalf("session store: %v", err)
	}
	if err := store.Set("channel-1", &Session{SessionID: "legacy-session"}); err != nil {
		t.Fatalf("write legacy session: %v", err)
	}

	m := NewManager(ManagerConfig{DataDir: dir, Store: store, GuildID: "guild-1"})
	defer m.StopAll()

	if got := m.agentOptsForChannel("channel-1").MCPServers; len(got) != 0 {
		t.Fatalf("migration should wait for bot id, got %+v", got)
	}
	m.SetBotID("bot-1")
	if got := m.agentOptsForChannel("channel-1").MCPServers; !mcpServerConfigsContain(got, "legacy-tools") {
		t.Fatalf("legacy migration should run after bot id is known: %+v", got)
	}
}

func TestLegacyMCPMigrationSkipsSessionsForOtherBots(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "mcp.json")
	if err := os.WriteFile(cfgPath, []byte(`{"mcpServers":{"legacy-tools":{"command":"/tmp/legacy-mcp"}}}`), 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	t.Setenv("KIRO_MCP_CONFIG", cfgPath)
	store, err := NewSessionStore(dir)
	if err != nil {
		t.Fatalf("session store: %v", err)
	}
	if err := store.Set("g:guild-1:b:bot-other:channel:channel-other", &Session{
		SessionID:  "other-session",
		GuildID:    "guild-1",
		BotID:      "bot-other",
		TargetType: sessionTargetChannel,
		TargetID:   "channel-other",
	}); err != nil {
		t.Fatalf("write other bot session: %v", err)
	}

	m := NewManager(ManagerConfig{DataDir: dir, Store: store, GuildID: "guild-1", BotID: "bot-1"})
	defer m.StopAll()

	if got := m.agentOptsForChannel("channel-other").MCPServers; len(got) != 0 {
		t.Fatalf("other bot session must not get migrated MCP access: %+v", got)
	}
}

func TestLegacyMCPMigrationUsesThreadParentChannel(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "mcp.json")
	if err := os.WriteFile(cfgPath, []byte(`{"mcpServers":{"legacy-tools":{"command":"/tmp/legacy-mcp"}}}`), 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	t.Setenv("KIRO_MCP_CONFIG", cfgPath)
	store, err := NewSessionStore(dir)
	if err != nil {
		t.Fatalf("session store: %v", err)
	}
	if err := store.Set("thread:thread-1", &Session{SessionID: "thread-session", TargetType: sessionTargetThread, TargetID: "thread-1", ParentChannelID: "channel-1"}); err != nil {
		t.Fatalf("write thread session: %v", err)
	}

	m := NewManager(ManagerConfig{DataDir: dir, Store: store, GuildID: "guild-1", BotID: "bot-1"})
	defer m.StopAll()

	if got := m.agentOptsForChannel("channel-1").MCPServers; !mcpServerConfigsContain(got, "legacy-tools") {
		t.Fatalf("thread parent should get migrated MCP access: %+v", got)
	}
}

func TestLegacyMCPMigrationDoesNotAutoEnableNewCatalogServersLater(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "mcp.json")
	if err := os.WriteFile(cfgPath, []byte(`{"mcpServers":{"legacy-tools":{"command":"/tmp/legacy-mcp"}}}`), 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	t.Setenv("KIRO_MCP_CONFIG", cfgPath)
	store, err := NewSessionStore(dir)
	if err != nil {
		t.Fatalf("session store: %v", err)
	}
	if err := store.Set("channel-1", &Session{SessionID: "legacy-session"}); err != nil {
		t.Fatalf("write legacy session: %v", err)
	}
	m := NewManager(ManagerConfig{DataDir: dir, Store: store, GuildID: "guild-1", BotID: "bot-1"})
	m.StopAll()

	if err := os.WriteFile(cfgPath, []byte(`{"mcpServers":{"legacy-tools":{"command":"/tmp/legacy-mcp"},"new-tools":{"command":"/tmp/new-mcp"}}}`), 0644); err != nil {
		t.Fatalf("rewrite config: %v", err)
	}
	m = NewManager(ManagerConfig{DataDir: dir, Store: store, GuildID: "guild-1", BotID: "bot-1"})
	defer m.StopAll()

	servers := m.agentOptsForChannel("channel-1").MCPServers
	if !mcpServerConfigsContain(servers, "legacy-tools") || mcpServerConfigsContain(servers, "new-tools") {
		t.Fatalf("new catalog server must remain disabled after migration: %+v", servers)
	}
}

func TestLegacyMCPMigrationDoesNotOverrideExplicitPolicy(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "mcp.json")
	if err := os.WriteFile(cfgPath, []byte(`{"mcpServers":{"legacy-tools":{"command":"/tmp/legacy-mcp"}}}`), 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	t.Setenv("KIRO_MCP_CONFIG", cfgPath)
	store, err := NewSessionStore(dir)
	if err != nil {
		t.Fatalf("session store: %v", err)
	}
	if err := store.Set("channel-1", &Session{SessionID: "legacy-session"}); err != nil {
		t.Fatalf("write legacy session: %v", err)
	}
	policies, err := OpenMCPPolicyStore(dir)
	if err != nil {
		t.Fatalf("policy store: %v", err)
	}
	if err := policies.SetPolicy(context.Background(), MCPChannelPolicy{
		GuildID:    "guild-1",
		ChannelID:  "channel-1",
		ServerName: "legacy-tools",
		Enabled:    false,
		ReadOnly:   true,
		UpdatedBy:  "user-1",
	}); err != nil {
		t.Fatalf("seed explicit disabled policy: %v", err)
	}
	_ = policies.Close()

	m := NewManager(ManagerConfig{DataDir: dir, Store: store, GuildID: "guild-1", BotID: "bot-1"})
	defer m.StopAll()

	if got := m.agentOptsForChannel("channel-1").MCPServers; mcpServerConfigsContain(got, "legacy-tools") {
		t.Fatalf("explicit disabled policy must not be overridden: %+v", got)
	}
	p, err := m.mcpPolicies.GetPolicy(context.Background(), "guild-1", "channel-1", "legacy-tools")
	if err != nil {
		t.Fatalf("get policy: %v", err)
	}
	if p.Enabled || p.UpdatedBy != "user-1" {
		t.Fatalf("explicit policy was overwritten: %+v", p)
	}
}

func TestManagerPreflightOptionsUseIsolatedKiroHomeWithoutMCP(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "mcp.json")
	if err := os.WriteFile(cfgPath, []byte(`{"mcpServers":{"generic-tools":{"command":"/tmp/generic-mcp"}}}`), 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	t.Setenv("KIRO_MCP_CONFIG", cfgPath)
	m := NewManager(ManagerConfig{
		DataDir:         dir,
		GuildID:         "guild-1",
		KiroAgentEngine: acp.KiroAgentEngineV3,
		KiroModel:       "claude-sonnet",
		TrustAllTools:   false,
		TrustTools:      "read,grep",
	})
	defer m.StopAll()

	opts := m.preflightAgentOptions()
	if len(opts.MCPServers) != 0 {
		t.Fatalf("preflight must not inject catalog MCP servers by default: %+v", opts.MCPServers)
	}
	if !agentEnvContainsPrefix(opts.Env, "KIRO_HOME="+filepath.Join(dir, "kiro-agent-runtime")) {
		t.Fatalf("preflight isolated KIRO_HOME missing: %+v", opts.Env)
	}
	if !agentEnvContainsPrefix(opts.Env, "KIRO_MCP_CONFIG="+filepath.Join(dir, "kiro-agent-runtime", "settings", "mcp.json")) {
		t.Fatalf("preflight isolated KIRO_MCP_CONFIG missing: %+v", opts.Env)
	}
	if opts.TrustAllTools || opts.TrustTools != "read,grep" || opts.LoadSessionID != "" {
		t.Fatalf("preflight permission policy diverged from runtime: %+v", opts)
	}
	if opts.KiroAgentEngine != acp.KiroAgentEngineV3 || opts.InitialModel != "claude-sonnet" {
		t.Fatalf("preflight Kiro harness/model diverged from runtime: %+v", opts)
	}
}

func TestManagerSeparatesCatalogSourceFromAgentRuntimeMCPConfig(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "catalog-mcp.json")
	if err := os.WriteFile(cfgPath, []byte(`{"mcpServers":{"catalog-tools":{"command":"/tmp/catalog-mcp","args":["--stdio"]}}}`), 0644); err != nil {
		t.Fatalf("write catalog config: %v", err)
	}
	t.Setenv("KIRO_MCP_CONFIG", cfgPath)
	m := NewManager(ManagerConfig{DataDir: dir, GuildID: "guild-1"})
	defer m.StopAll()

	views, err := m.MCPServerViews("channel-1")
	if err != nil {
		t.Fatalf("server views: %v", err)
	}
	var sawCatalog bool
	for _, view := range views {
		if view.Name == "catalog-tools" {
			sawCatalog = true
		}
	}
	if !sawCatalog {
		t.Fatalf("catalog server not discovered from bot catalog source: %+v", views)
	}

	opts := m.agentOptsForChannel("channel-1")
	if len(opts.MCPServers) != 0 {
		t.Fatalf("catalog server must not be injected without policy: %+v", opts.MCPServers)
	}
	runtimeMCP := filepath.Join(dir, "kiro-agent-runtime", "settings", "mcp.json")
	raw, err := os.ReadFile(runtimeMCP)
	if err != nil {
		t.Fatalf("read runtime mcp config: %v", err)
	}
	if string(raw) != "{\"mcpServers\":{}}\n" {
		t.Fatalf("runtime mcp config should stay empty, got %q", raw)
	}

	if err := m.SetMCPPolicy("channel-1", "user-1", "catalog-tools", true, "full"); err != nil {
		t.Fatalf("enable catalog tools: %v", err)
	}
	opts = m.agentOptsForChannel("channel-1")
	if len(opts.MCPServers) != 1 || opts.MCPServers[0].Name != "catalog-tools" {
		t.Fatalf("enabled catalog server should be injected through ACP options: %+v", opts.MCPServers)
	}
	raw, err = os.ReadFile(runtimeMCP)
	if err != nil {
		t.Fatalf("read runtime mcp config after policy: %v", err)
	}
	if string(raw) != "{\"mcpServers\":{}}\n" {
		t.Fatalf("runtime mcp config should remain empty after policy injection, got %q", raw)
	}
}

func TestManagerAgentOptionsApplyGenericMCPPolicy(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "mcp.json")
	if err := os.WriteFile(cfgPath, []byte(`{"mcpServers":{"generic-tools":{"command":"/tmp/generic-mcp","args":["--stdio"],"env":{"TOKEN":"secret"}}}}`), 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	t.Setenv("KIRO_MCP_CONFIG", cfgPath)
	m := NewManager(ManagerConfig{DataDir: dir, GuildID: "guild-1"})
	defer m.StopAll()

	if err := m.SetMCPTool("channel-1", "user-1", "generic-tools", "search", true); err != nil {
		t.Fatalf("allow generic tool: %v", err)
	}
	opts := m.agentOptsForChannel("channel-1")
	if len(opts.MCPServers) != 1 || opts.MCPServers[0].Name != "generic-tools" {
		t.Fatalf("expected generic MCP injection: %+v", opts.MCPServers)
	}
	if opts.MCPServers[0].Command != m.mcpProxyCommand || len(opts.MCPServers[0].Args) != 1 || opts.MCPServers[0].Args[0] != "mcp-proxy" {
		t.Fatalf("generic MCP should be proxied: %+v", opts.MCPServers[0])
	}
	var allowed []string
	if err := json.Unmarshal([]byte(opts.MCPServers[0].Env["MCP_PROXY_ALLOWED_TOOLS_JSON"]), &allowed); err != nil {
		t.Fatalf("allowed tools json: %v", err)
	}
	if len(allowed) != 1 || allowed[0] != "search" {
		t.Fatalf("allowed tools = %+v", allowed)
	}
	targetEnv := proxyTargetEnv(t, opts.MCPServers[0].Env)
	if targetEnv["TOKEN"] != "secret" {
		t.Fatalf("target env not preserved: %+v", targetEnv)
	}
}

func TestManagerRejectsGenericReadPresetThatExposesNoTools(t *testing.T) {
	L.Load("en")
	t.Cleanup(func() { L.Load("en") })

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "mcp.json")
	if err := os.WriteFile(cfgPath, []byte(`{"mcpServers":{"context7":{"command":"npx","args":["-y","@upstash/context7-mcp"]}}}`), 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	t.Setenv("KIRO_MCP_CONFIG", cfgPath)
	m := NewManager(ManagerConfig{DataDir: dir, GuildID: "guild-1"})
	defer m.StopAll()

	err := m.SetMCPPolicy("channel-1", "user-1", "context7", true, "read")
	if err == nil || !strings.Contains(err.Error(), "no tools") {
		t.Fatalf("expected no-tools validation error, got %v", err)
	}
	opts := m.agentOptsForChannel("channel-1")
	if len(opts.MCPServers) != 0 {
		t.Fatalf("rejected no-op policy must not inject MCP server: %+v", opts.MCPServers)
	}

	if err := m.SetMCPPolicy("channel-1", "user-1", "context7", true, "full"); err != nil {
		t.Fatalf("full preset should allow generic server: %v", err)
	}
	opts = m.agentOptsForChannel("channel-1")
	if len(opts.MCPServers) != 1 || opts.MCPServers[0].Name != "context7" {
		t.Fatalf("expected generic full policy injection: %+v", opts.MCPServers)
	}
}

func TestManagerDiscoversAndCachesMCPTools(t *testing.T) {
	dir := t.TempDir()
	modCacheRaw, err := exec.Command("go", "env", "GOMODCACHE").Output()
	if err != nil {
		t.Fatalf("go env GOMODCACHE: %v", err)
	}
	mockServer := filepath.Join(strings.TrimSpace(string(modCacheRaw)), "github.com/mark3labs/mcp-go@v0.45.0", "testdata", "mockstdio_server.go")
	mockBin := filepath.Join(dir, "mockstdio-server")
	buildMock := exec.Command("go", "build", "-o", mockBin, mockServer)
	if out, err := buildMock.CombinedOutput(); err != nil {
		t.Fatalf("build mock MCP server: %v\n%s", err, out)
	}
	cfgPath := filepath.Join(dir, "mcp.json")
	if err := os.WriteFile(cfgPath, []byte(`{"mcpServers":{"mock-tools":{"command":"`+mockBin+`"}}}`), 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	t.Setenv("KIRO_MCP_CONFIG", cfgPath)
	m := NewManager(ManagerConfig{DataDir: dir, GuildID: "guild-1"})
	defer m.StopAll()

	tools, err := m.DiscoverMCPTools(context.Background(), "mock-tools")
	if err != nil {
		t.Fatalf("discover tools: %v", err)
	}
	if len(tools) != 1 || tools[0].Name != "test-tool" {
		t.Fatalf("tools = %+v", tools)
	}
	cached, err := m.MCPToolViews("channel-1", "mock-tools")
	if err != nil {
		t.Fatalf("cached tools: %v", err)
	}
	if len(cached) != 1 || cached[0].Name != "test-tool" || cached[0].Allowed {
		t.Fatalf("cached = %+v", cached)
	}
	if err := m.SetMCPTool("channel-1", "user-1", "mock-tools", "test-tool", true); err != nil {
		t.Fatalf("allow discovered tool: %v", err)
	}
	cached, err = m.MCPToolViews("channel-1", "mock-tools")
	if err != nil {
		t.Fatalf("cached tools after allow: %v", err)
	}
	if !cached[0].Allowed {
		t.Fatalf("tool should be allowed: %+v", cached)
	}
}

func TestMCPPolicyStoreDiscoversURLServerThroughProxyCommand(t *testing.T) {
	dir := t.TempDir()
	proxyBin := filepath.Join(dir, "fake-mcp-proxy")
	proxySrc := filepath.Join(dir, "fake-mcp-proxy.go")
	if err := os.WriteFile(proxySrc, []byte(`package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
)

func main() {
	if len(os.Args) != 2 || os.Args[1] != "mcp-proxy" {
		fmt.Fprintf(os.Stderr, "unexpected args: %v\n", os.Args[1:])
		os.Exit(2)
	}
	if os.Getenv("MCP_PROXY_URL") != "http://127.0.0.1:9999/mcp" {
		fmt.Fprintf(os.Stderr, "unexpected url: %s\n", os.Getenv("MCP_PROXY_URL"))
		os.Exit(3)
	}
	var headers map[string]string
	_ = json.Unmarshal([]byte(os.Getenv("MCP_PROXY_HEADERS_JSON")), &headers)
	if headers["Authorization"] != "Bearer test-token" {
		fmt.Fprintf(os.Stderr, "unexpected headers: %v\n", headers)
		os.Exit(4)
	}
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var req map[string]any
		_ = json.Unmarshal(scanner.Bytes(), &req)
		switch req["method"] {
		case "initialize":
			fmt.Printf("{\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"protocolVersion\":\"2024-11-05\",\"capabilities\":{\"tools\":{}},\"serverInfo\":{\"name\":\"fake\",\"version\":\"1\"}}}\n", mustJSON(req["id"]))
		case "tools/list":
			fmt.Printf("{\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"tools\":[{\"name\":\"from-proxy\",\"description\":\"via proxy\",\"inputSchema\":{\"type\":\"object\"}}]}}\n", mustJSON(req["id"]))
		}
	}
}

func mustJSON(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}
`), 0644); err != nil {
		t.Fatalf("write fake proxy: %v", err)
	}
	build := exec.Command("go", "build", "-o", proxyBin, proxySrc)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build fake proxy: %v\n%s", err, out)
	}
	cfgPath := filepath.Join(dir, "mcp.json")
	if err := os.WriteFile(cfgPath, []byte(`{"mcpServers":{"url-tools":{"url":"http://127.0.0.1:9999/mcp","headers":{"Authorization":"Bearer test-token"}}}}`), 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	t.Setenv("KIRO_MCP_CONFIG", cfgPath)
	store, err := OpenMCPPolicyStore(dir)
	if err != nil {
		t.Fatalf("open policy store: %v", err)
	}
	defer store.Close()
	store.SetDiscoveryProxyCommand(proxyBin)

	tools, err := store.DiscoverTools(context.Background(), "url-tools")
	if err != nil {
		t.Fatalf("discover URL tools through proxy: %v", err)
	}
	if len(tools) != 1 || tools[0].Name != "from-proxy" {
		t.Fatalf("tools = %+v", tools)
	}
}

func TestMCPPolicyStoreDiscoveryErrorCapturesStderr(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "mcp.json")
	cfg := `{"mcpServers":{"broken-media":{"command":"/bin/sh","args":["-c","echo '[mcp-media] no providers configured — set GEMINI_API_KEY or OPENAI_API_KEY' >&2; exit 1"]}}}`
	if err := os.WriteFile(cfgPath, []byte(cfg), 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	t.Setenv("KIRO_MCP_CONFIG", cfgPath)
	store, err := OpenMCPPolicyStore(dir)
	if err != nil {
		t.Fatalf("open policy store: %v", err)
	}
	defer store.Close()

	_, err = store.DiscoverTools(context.Background(), "broken-media")
	if err == nil {
		t.Fatal("DiscoverTools succeeded for a server that exits during initialize")
	}
	var discoveryErr *MCPDiscoveryError
	if !errors.As(err, &discoveryErr) {
		t.Fatalf("error type = %T, want *MCPDiscoveryError: %v", err, err)
	}
	if discoveryErr.ServerName != "broken-media" || discoveryErr.Stage != "initialize" {
		t.Fatalf("discovery error context = server %q stage %q", discoveryErr.ServerName, discoveryErr.Stage)
	}
	if !strings.Contains(discoveryErr.Stderr, "no providers configured") {
		t.Fatalf("stderr was not captured: %q", discoveryErr.Stderr)
	}
}

func TestManagerRefreshesMCPCatalogForStatusAndInjection(t *testing.T) {
	dir := t.TempDir()
	L.Load("en")
	t.Cleanup(func() { L.Load("en") })
	cfgPath := filepath.Join(dir, "mcp.json")
	if err := os.WriteFile(cfgPath, []byte(`{"mcpServers":{"generic-tools":{"command":"/tmp/generic-mcp"}}}`), 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	t.Setenv("KIRO_MCP_CONFIG", cfgPath)
	m := NewManager(ManagerConfig{DataDir: dir, GuildID: "guild-1"})
	defer m.StopAll()

	if err := m.SetMCPTool("channel-1", "user-1", "generic-tools", "search", true); err != nil {
		t.Fatalf("allow generic tool: %v", err)
	}
	if len(m.agentOptsForChannel("channel-1").MCPServers) != 1 {
		t.Fatalf("expected enabled generic server to be injected")
	}

	if err := os.WriteFile(cfgPath, []byte(`{"mcpServers":{"new-tools":{"command":"/tmp/new-mcp"}}}`), 0644); err != nil {
		t.Fatalf("rewrite config: %v", err)
	}
	if got := m.MCPStatusChecklist("channel-1"); !strings.Contains(got, "new-tools") || strings.Contains(got, "generic-tools") {
		t.Fatalf("catalog status did not refresh: %s", got)
	}
	if servers := m.agentOptsForChannel("channel-1").MCPServers; len(servers) != 0 {
		t.Fatalf("removed catalog server must not be injected: %+v", servers)
	}
}

func TestManagerMCPStatusUsesLocale(t *testing.T) {
	L.Load("zh-TW")
	t.Cleanup(func() { L.Load("en") })

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "mcp.json")
	if err := os.WriteFile(cfgPath, []byte(`{"mcpServers":{"generic-tools":{"command":"/tmp/generic-mcp","args":["--stdio"]}}}`), 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	t.Setenv("KIRO_MCP_CONFIG", cfgPath)
	m := NewManager(ManagerConfig{DataDir: dir, GuildID: "guild-1"})
	defer m.StopAll()

	checklist := m.MCPStatusChecklist("channel-1")
	if !strings.Contains(checklist, "MCP 檢查清單") || !strings.Contains(checklist, "未勾選") || strings.Contains(checklist, "Unchecked") {
		t.Fatalf("checklist was not localized:\n%s", checklist)
	}
	if !strings.Contains(checklist, "已停用") || !strings.Contains(checklist, "未開放工具") || strings.Contains(checklist, "read-only tools") {
		t.Fatalf("checklist status was not localized:\n%s", checklist)
	}

	status := m.MCPStatus("channel-1", "generic-tools")
	if !strings.Contains(status, "已停用") || !strings.Contains(status, "未開放工具") || strings.Contains(status, "allow all tools") {
		t.Fatalf("status was not localized:\n%s", status)
	}
}

func TestManagerGenericMCPToolPolicy(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "mcp.json")
	if err := os.WriteFile(cfgPath, []byte(`{"mcpServers":{"generic-tools":{"command":"/tmp/generic-tools"}}}`), 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	t.Setenv("KIRO_MCP_CONFIG", cfgPath)
	m := NewManager(ManagerConfig{DataDir: dir, GuildID: "guild-1"})
	defer m.StopAll()

	if err := m.SetMCPTool("channel-1", "user-1", "generic-tools", "search", true); err != nil {
		t.Fatalf("allow tool: %v", err)
	}
	opts := m.agentOptsForChannel("channel-1")
	var allowed []string
	if err := json.Unmarshal([]byte(opts.MCPServers[0].Env["MCP_PROXY_ALLOWED_TOOLS_JSON"]), &allowed); err != nil {
		t.Fatalf("allowed tools json: %v", err)
	}
	if len(allowed) != 1 || allowed[0] != "search" {
		t.Fatalf("allowed tools = %+v", allowed)
	}
	if err := m.SetMCPTool("channel-1", "user-1", "generic-tools", "search", false); err != nil {
		t.Fatalf("deny tool: %v", err)
	}
	opts = m.agentOptsForChannel("channel-1")
	if len(opts.MCPServers) != 0 {
		t.Fatalf("empty custom allowlist should stop injecting MCP server: %+v", opts.MCPServers)
	}
}

func proxyTargetEnv(t *testing.T, env map[string]string) map[string]string {
	t.Helper()
	var out map[string]string
	if err := json.Unmarshal([]byte(env["MCP_PROXY_ENV_JSON"]), &out); err != nil {
		t.Fatalf("proxy target env json: %v", err)
	}
	return out
}

func TestManagerMCPPolicyUpdateRecordsAuditEvent(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "mcp.json")
	if err := os.WriteFile(cfgPath, []byte(`{"mcpServers":{"generic-tools":{"command":"/tmp/generic-tools"}}}`), 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	t.Setenv("KIRO_MCP_CONFIG", cfgPath)
	sink := &recordingAuditSink{}
	m := NewManager(ManagerConfig{DataDir: dir, GuildID: "guild-1", Audit: sink})
	defer m.StopAll()

	if err := m.SetMCPPolicy("channel-1", "user-1", "generic-tools", true, "full"); err != nil {
		t.Fatalf("set policy: %v", err)
	}
	events := sink.Snapshot()
	if len(events) != 1 {
		t.Fatalf("expected one audit event, got %+v", events)
	}
	evt := events[0]
	if evt.Type != "mcp_policy_updated" || evt.ChannelID != "channel-1" || evt.UserID != "user-1" {
		t.Fatalf("unexpected audit event: %+v", evt)
	}
	if evt.Metadata["server_name"] != "generic-tools" || evt.Metadata["enabled"] != true || evt.Metadata["read_only"] != false {
		t.Fatalf("unexpected audit metadata: %+v", evt.Metadata)
	}
}
