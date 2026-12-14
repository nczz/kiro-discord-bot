package audit

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/nczz/kiro-discord-bot/a2a"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
	_ "modernc.org/sqlite"
)

func TestStoreRecordsMessageProjection(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(Config{
		Enabled:       true,
		DBPath:        filepath.Join(dir, "discord.sqlite"),
		RecordContent: true,
	})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	created := time.Date(2026, 6, 7, 10, 0, 0, 0, time.UTC)
	msg := &discordgo.Message{
		ID:        "m1",
		GuildID:   "g1",
		ChannelID: "c1",
		Content:   "hello",
		Timestamp: created,
		Author:    &discordgo.User{ID: "u1", Username: "alice"},
		Attachments: []*discordgo.MessageAttachment{{
			ID:          "a1",
			Filename:    "trace.log",
			ContentType: "text/plain",
			Size:        42,
			URL:         "https://cdn.discordapp.com/attachments/a1",
		}},
		Embeds: []*discordgo.MessageEmbed{{
			Title:       "Webhook report",
			Description: "Reported detail",
			Fields:      []*discordgo.MessageEmbedField{{Name: "Contact", Value: "reporter@example.invalid"}},
		}},
	}
	payload := &discordgo.MessageCreate{Message: msg}
	evt := EventFromPayload("message_create", payload, func(string) string { return "" })
	if err := store.Record(context.Background(), evt, payload); err != nil {
		t.Fatalf("record: %v", err)
	}

	db := openTestDB(t, filepath.Join(dir, "discord.sqlite"))
	defer db.Close()

	var content, authorID, embedsJSON string
	if err := db.QueryRow(`SELECT content, author_id, embeds_json FROM discord_messages WHERE message_id='m1'`).Scan(&content, &authorID, &embedsJSON); err != nil {
		t.Fatalf("query message: %v", err)
	}
	if content != "hello" || authorID != "u1" {
		t.Fatalf("message projection = content %q author %q", content, authorID)
	}
	var embeds []*discordgo.MessageEmbed
	if err := json.Unmarshal([]byte(embedsJSON), &embeds); err != nil {
		t.Fatalf("decode embeds: %v", err)
	}
	if len(embeds) != 1 || len(embeds[0].Fields) != 1 || embeds[0].Fields[0].Value != "reporter@example.invalid" {
		t.Fatalf("stored embeds = %#v", embeds)
	}

	var filename string
	if err := db.QueryRow(`SELECT filename FROM discord_attachments WHERE message_id='m1' AND attachment_id='a1'`).Scan(&filename); err != nil {
		t.Fatalf("query attachment: %v", err)
	}
	if filename != "trace.log" {
		t.Fatalf("attachment filename = %q", filename)
	}

	var eventCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM discord_events WHERE event_type='message_create'`).Scan(&eventCount); err != nil {
		t.Fatalf("query events: %v", err)
	}
	if eventCount != 1 {
		t.Fatalf("event count = %d", eventCount)
	}
}

func TestStoreRedactsProjectedContent(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(Config{
		Enabled:       true,
		DBPath:        filepath.Join(dir, "discord.sqlite"),
		RecordContent: false,
	})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	payload := &discordgo.MessageCreate{Message: &discordgo.Message{
		ID:        "m1",
		GuildID:   "g1",
		ChannelID: "c1",
		Content:   "secret",
		Timestamp: time.Now(),
		Author:    &discordgo.User{ID: "u1", Username: "alice"},
		Embeds: []*discordgo.MessageEmbed{{
			Title:       "private embed",
			Description: "private description",
			Fields:      []*discordgo.MessageEmbedField{{Name: "Contact", Value: "private@example.invalid"}},
		}},
	}}
	evt := EventFromPayload("message_create", payload, func(string) string { return "" })
	if err := store.Record(context.Background(), evt, payload); err != nil {
		t.Fatalf("record: %v", err)
	}

	db := openTestDB(t, filepath.Join(dir, "discord.sqlite"))
	defer db.Close()
	var content, embedsJSON sql.NullString
	var raw string
	if err := db.QueryRow(`SELECT content, embeds_json, raw_json FROM discord_messages WHERE message_id='m1'`).Scan(&content, &embedsJSON, &raw); err != nil {
		t.Fatalf("query message: %v", err)
	}
	if content.Valid || embedsJSON.Valid {
		t.Fatalf("expected redacted projected content and embeds, got content=%q embeds=%q", content.String, embedsJSON.String)
	}
	for _, secret := range []string{"secret", "private embed", "private description", "private@example.invalid"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("raw_json retained %q: %s", secret, raw)
		}
	}

	content = sql.NullString{}
	embedsJSON = sql.NullString{}
	if err := db.QueryRow(`SELECT content, embeds_json, raw_json FROM discord_events WHERE message_id='m1'`).Scan(&content, &embedsJSON, &raw); err != nil {
		t.Fatalf("query event: %v", err)
	}
	if content.Valid || embedsJSON.Valid {
		t.Fatalf("expected redacted event content and embeds, got content=%q embeds=%q", content.String, embedsJSON.String)
	}
	for _, secret := range []string{"secret", "private embed", "private description", "private@example.invalid"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("event raw_json retained %q: %s", secret, raw)
		}
	}
}

func TestStoreMessageUpdatePreservesOmittedEmbedsAndClearsExplicitEmptyEmbeds(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "discord.sqlite")
	store, err := Open(Config{Enabled: true, DBPath: dbPath, RecordContent: true})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	create := &discordgo.MessageCreate{Message: &discordgo.Message{
		ID:        "m1",
		GuildID:   "g1",
		ChannelID: "c1",
		Timestamp: time.Now(),
		Embeds:    []*discordgo.MessageEmbed{{Title: "Initial report"}},
	}}
	if err := store.Record(context.Background(), EventFromPayload("message_create", create, func(string) string { return "" }), create); err != nil {
		t.Fatalf("record create: %v", err)
	}
	omitted := &discordgo.MessageUpdate{Message: &discordgo.Message{ID: "m1", GuildID: "g1", ChannelID: "c1", Content: "edited"}}
	if err := store.Record(context.Background(), EventFromPayload("message_update", omitted, func(string) string { return "" }), omitted); err != nil {
		t.Fatalf("record update with omitted embeds: %v", err)
	}

	db := openTestDB(t, dbPath)
	defer db.Close()
	var embedsJSON string
	if err := db.QueryRow(`SELECT embeds_json FROM discord_messages WHERE message_id='m1'`).Scan(&embedsJSON); err != nil {
		t.Fatalf("query preserved embeds: %v", err)
	}
	if !strings.Contains(embedsJSON, "Initial report") {
		t.Fatalf("omitted update replaced embeds: %s", embedsJSON)
	}

	cleared := &discordgo.MessageUpdate{Message: &discordgo.Message{ID: "m1", GuildID: "g1", ChannelID: "c1", Embeds: []*discordgo.MessageEmbed{}}}
	if err := store.Record(context.Background(), EventFromPayload("message_update", cleared, func(string) string { return "" }), cleared); err != nil {
		t.Fatalf("record update clearing embeds: %v", err)
	}
	if err := db.QueryRow(`SELECT embeds_json FROM discord_messages WHERE message_id='m1'`).Scan(&embedsJSON); err != nil {
		t.Fatalf("query cleared embeds: %v", err)
	}
	if embedsJSON != "[]" {
		t.Fatalf("explicit empty embeds stored as %q, want []", embedsJSON)
	}
}

func TestEnsureColumnMigratesExistingAuditTable(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "audit.sqlite"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE discord_events (id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatalf("create legacy table: %v", err)
	}
	if err := ensureColumn(db, "discord_events", "embeds_json", "TEXT"); err != nil {
		t.Fatalf("ensure embeds column: %v", err)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('discord_events') WHERE name='embeds_json'`).Scan(&count); err != nil {
		t.Fatalf("query migrated column: %v", err)
	}
	if count != 1 {
		t.Fatalf("embeds_json columns = %d, want 1", count)
	}
}

func TestStoreUpdatesDeleteAndReactionProjection(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(Config{Enabled: true, DBPath: filepath.Join(dir, "discord.sqlite"), RecordContent: true})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	msg := &discordgo.Message{ID: "m1", GuildID: "g1", ChannelID: "c1", Content: "before", Timestamp: time.Now()}
	if err := store.Record(context.Background(), EventFromPayload("message_create", &discordgo.MessageCreate{Message: msg}, func(string) string { return "" }), &discordgo.MessageCreate{Message: msg}); err != nil {
		t.Fatalf("record message: %v", err)
	}
	msg.Content = "after"
	if err := store.Record(context.Background(), EventFromPayload("message_update", &discordgo.MessageUpdate{Message: msg}, func(string) string { return "" }), &discordgo.MessageUpdate{Message: msg}); err != nil {
		t.Fatalf("record update: %v", err)
	}
	reaction := &discordgo.MessageReaction{MessageID: "m1", ChannelID: "c1", GuildID: "g1", UserID: "u2", Emoji: discordgo.Emoji{Name: "✅"}}
	if err := store.Record(context.Background(), EventFromPayload("reaction_add", &discordgo.MessageReactionAdd{MessageReaction: reaction}, func(string) string { return "" }), &discordgo.MessageReactionAdd{MessageReaction: reaction}); err != nil {
		t.Fatalf("record reaction: %v", err)
	}
	if err := store.Record(context.Background(), EventFromPayload("message_delete", &discordgo.MessageDelete{Message: msg}, func(string) string { return "" }), &discordgo.MessageDelete{Message: msg}); err != nil {
		t.Fatalf("record delete: %v", err)
	}

	db := openTestDB(t, filepath.Join(dir, "discord.sqlite"))
	defer db.Close()
	var content string
	var deletedAt sql.NullString
	if err := db.QueryRow(`SELECT content, deleted_at FROM discord_messages WHERE message_id='m1'`).Scan(&content, &deletedAt); err != nil {
		t.Fatalf("query message: %v", err)
	}
	if content != "after" || !deletedAt.Valid {
		t.Fatalf("message projection content=%q deleted_at=%v", content, deletedAt)
	}

	var addedAt sql.NullString
	if err := db.QueryRow(`SELECT added_at FROM discord_reactions WHERE message_id='m1' AND user_id='u2'`).Scan(&addedAt); err != nil {
		t.Fatalf("query reaction: %v", err)
	}
	if !addedAt.Valid {
		t.Fatal("expected reaction added_at")
	}
}

func TestStoreRecordsBotAuditEvent(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(Config{Enabled: true, DBPath: filepath.Join(dir, "discord.sqlite"), RecordContent: true})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	if err := store.RecordBotEvent(context.Background(), BotEvent{
		Type:      "bot_command_invoked",
		GuildID:   "g1",
		ChannelID: "c1",
		TargetID:  "c1",
		UserID:    "u1",
		Username:  "alice",
		Command:   "status",
		Source:    "slash",
		Status:    "started",
		Content:   "secret arg",
		Metadata:  map[string]any{"kind": "test"},
	}); err != nil {
		t.Fatalf("record bot event: %v", err)
	}

	db := openTestDB(t, filepath.Join(dir, "discord.sqlite"))
	defer db.Close()
	var command, content, metadata string
	if err := db.QueryRow(`SELECT command, content, metadata_json FROM bot_audit_events WHERE event_type='bot_command_invoked'`).Scan(&command, &content, &metadata); err != nil {
		t.Fatalf("query bot event: %v", err)
	}
	if command != "status" || content != "secret arg" || !strings.Contains(metadata, "test") {
		t.Fatalf("bot event command=%q content=%q metadata=%q", command, content, metadata)
	}
}

func TestStoreRedactsBotAuditEventContent(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(Config{Enabled: true, DBPath: filepath.Join(dir, "discord.sqlite"), RecordContent: false})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	if err := store.RecordBotEvent(context.Background(), BotEvent{
		Type:    "agent_response_sent",
		Content: "secret output",
	}); err != nil {
		t.Fatalf("record bot event: %v", err)
	}

	db := openTestDB(t, filepath.Join(dir, "discord.sqlite"))
	defer db.Close()
	var content sql.NullString
	var raw string
	if err := db.QueryRow(`SELECT content, raw_json FROM bot_audit_events WHERE event_type='agent_response_sent'`).Scan(&content, &raw); err != nil {
		t.Fatalf("query bot event: %v", err)
	}
	if content.Valid {
		t.Fatalf("expected redacted content, got %q", content.String)
	}
	if strings.Contains(raw, "secret output") {
		t.Fatalf("expected redacted raw json, got %q", raw)
	}
}

func TestStoreRecordsA2AAuditMetadataWithoutContent(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(Config{Enabled: true, DBPath: filepath.Join(dir, "discord.sqlite"), RecordContent: false})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()
	metadata := a2a.AuditMetadata(a2a.AuditMetadataInput{TaskID: "task_audit", ClientTaskRef: "client-1", MessageID: "msg_audit", ContextID: "ctx", FromAgent: "eve-local", ToAgent: "adam-n200", ExecutorAgent: "adam-n200", ChannelID: "c1", GuildID: "g1", ChannelRef: "case", SkillID: "review", State: a2a.TaskStateCompleted, Revision: 4, ResultVisibility: "transparent", DiscordTranscriptMode: "delegator", DiscordMessageID: "discord-msg", ActorAgentID: "eve-local", ActorDiscordUserID: "u1", TranscriptDeliveryKind: "result", SourceEventRevision: 4, SourceEventID: "evt-1", ErrorCode: a2a.ErrorNATSPublishFailed, PayloadSize: 123, ArtifactCount: 2})
	if err := store.RecordBotEvent(context.Background(), BotEvent{Type: a2a.AuditTranscriptPosted, GuildID: "g1", ChannelID: "c1", Content: "do not keep", Metadata: metadata}); err != nil {
		t.Fatalf("record bot event: %v", err)
	}
	db := openTestDB(t, filepath.Join(dir, "discord.sqlite"))
	defer db.Close()
	var content sql.NullString
	var raw, metadataJSON string
	if err := db.QueryRow(`SELECT content, raw_json, metadata_json FROM bot_audit_events WHERE event_type='a2a_transcript_posted'`).Scan(&content, &raw, &metadataJSON); err != nil {
		t.Fatalf("query bot event: %v", err)
	}
	if content.Valid || strings.Contains(raw, "do not keep") {
		t.Fatalf("A2A content was retained content=%q raw=%q", content.String, raw)
	}
	for _, key := range []string{"task_id", "client_task_ref", "message_id", "from_agent", "to_agent", "executor_agent", "channel_ref", "discord_transcript_mode", "source_event_revision", "artifact_count"} {
		if !strings.Contains(metadataJSON, key) {
			t.Fatalf("metadata key %s missing from %s", key, metadataJSON)
		}
	}
}

func TestStoreRecentTimelineMergesDiscordAndBotEvents(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(Config{Enabled: true, DBPath: filepath.Join(dir, "discord.sqlite"), RecordContent: true})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	msg := &discordgo.Message{
		ID:        "m1",
		GuildID:   "g1",
		ChannelID: "c1",
		Content:   "hello",
		Timestamp: time.Date(2026, 6, 7, 10, 0, 0, 0, time.UTC),
		Author:    &discordgo.User{ID: "u1", Username: "alice"},
	}
	payload := &discordgo.MessageCreate{Message: msg}
	if err := store.Record(context.Background(), EventFromPayload("message_create", payload, func(string) string { return "" }), payload); err != nil {
		t.Fatalf("record message: %v", err)
	}
	if err := store.RecordBotEvent(context.Background(), BotEvent{
		Type:      "bot_command_invoked",
		GuildID:   "g1",
		ChannelID: "c1",
		TargetID:  "c1",
		UserID:    "u1",
		Command:   "audit",
		Status:    "started",
		Content:   "20",
	}); err != nil {
		t.Fatalf("record bot event: %v", err)
	}

	events, err := store.RecentTimeline(context.Background(), "c1", 10)
	if err != nil {
		t.Fatalf("recent timeline: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("timeline event count = %d, want 2", len(events))
	}

	var sawDiscord, sawBot bool
	for _, evt := range events {
		switch evt.Kind {
		case "discord":
			sawDiscord = evt.Type == "message_create" && evt.MessageID == "m1" && evt.Content == "hello"
		case "bot":
			sawBot = evt.Type == "bot_command_invoked" && evt.Command == "audit" && evt.Status == "started"
		}
	}
	if !sawDiscord || !sawBot {
		t.Fatalf("timeline did not include expected discord=%v bot=%v events: %+v", sawDiscord, sawBot, events)
	}
}

func TestQueryTimelineReadOnlyScopesTargetAndGuild(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "discord.sqlite")
	store, err := Open(Config{Enabled: true, DBPath: dbPath, RecordContent: true})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	for _, msg := range []*discordgo.Message{
		{ID: "m1", GuildID: "g1", ChannelID: "c1", Content: "visible created_at message_create", Timestamp: time.Now(), Author: &discordgo.User{ID: "u1", Username: "alice"}},
		{ID: "m2", GuildID: "g1", ChannelID: "c2", Content: "other channel", Timestamp: time.Now(), Author: &discordgo.User{ID: "u2", Username: "bob"}},
		{ID: "m3", GuildID: "g2", ChannelID: "c1", Content: "other guild", Timestamp: time.Now(), Author: &discordgo.User{ID: "u3", Username: "carol"}},
	} {
		payload := &discordgo.MessageCreate{Message: msg}
		if err := store.Record(context.Background(), EventFromPayload("message_create", payload, func(string) string { return "" }), payload); err != nil {
			t.Fatalf("record message %s: %v", msg.ID, err)
		}
	}

	events, err := QueryTimelineReadOnly(dbPath, TimelineQueryOptions{
		GuildID:        "g1",
		TargetID:       "c1",
		Contains:       "message_create",
		EventType:      "message_create",
		IncludeContent: true,
		Limit:          10,
	})
	if err != nil {
		t.Fatalf("query timeline: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1: %+v", len(events), events)
	}
	if events[0].MessageID != "m1" || events[0].Content != "visible created_at message_create" {
		t.Fatalf("scoped event = %+v", events[0])
	}
}

func TestQueryTimelineReadOnlyOmitsContentByDefault(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "discord.sqlite")
	store, err := Open(Config{Enabled: true, DBPath: dbPath, RecordContent: true})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	msg := &discordgo.Message{
		ID: "m1", GuildID: "g1", ChannelID: "c1", Content: "secret", Timestamp: time.Now(),
		Author: &discordgo.User{ID: "u1", Username: "alice"},
		Embeds: []*discordgo.MessageEmbed{{Description: "private embed", Fields: []*discordgo.MessageEmbedField{{Name: "Contact", Value: "private@example.invalid"}}}},
	}
	payload := &discordgo.MessageCreate{Message: msg}
	if err := store.Record(context.Background(), EventFromPayload("message_create", payload, func(string) string { return "" }), payload); err != nil {
		t.Fatalf("record message: %v", err)
	}

	events, err := QueryTimelineReadOnly(dbPath, TimelineQueryOptions{GuildID: "g1", TargetID: "c1", Limit: 10})
	if err != nil {
		t.Fatalf("query timeline: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	if events[0].Content != "" || len(events[0].Embeds) != 0 {
		t.Fatalf("content or embeds returned without include_content: %+v", events[0])
	}

	events, err = QueryTimelineReadOnly(dbPath, TimelineQueryOptions{GuildID: "g1", TargetID: "c1", Contains: "private@example.invalid", Limit: 10})
	if err != nil {
		t.Fatalf("query hidden content: %v", err)
	}
	if len(events) != 0 {
		t.Fatalf("hidden embed content search returned events: %+v", events)
	}
}

func TestQueryTimelineReadOnlySearchesContentAcrossChannelThreads(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "discord.sqlite")
	store, err := Open(Config{Enabled: true, DBPath: dbPath, RecordContent: true})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	parentID := "channel-1"
	threadID := "thread-1"
	messages := []*discordgo.Message{
		{ID: "parent-match", GuildID: "g1", ChannelID: parentID, Content: "討論 alpha keyword in parent", Timestamp: time.Now(), Author: &discordgo.User{ID: "u1", Username: "alice"}},
		{ID: "thread-match", GuildID: "g1", ChannelID: threadID, Content: "thread also mentions keyword", Timestamp: time.Now(), Author: &discordgo.User{ID: "u2", Username: "bob"}},
		{ID: "other-thread", GuildID: "g1", ChannelID: "thread-2", Content: "keyword outside this channel", Timestamp: time.Now(), Author: &discordgo.User{ID: "u3", Username: "carol"}},
	}
	parentFor := func(channelID string) string {
		if channelID == threadID {
			return parentID
		}
		if channelID == "thread-2" {
			return "other-parent"
		}
		return ""
	}
	for _, msg := range messages {
		payload := &discordgo.MessageCreate{Message: msg}
		if err := store.Record(context.Background(), EventFromPayload("message_create", payload, parentFor), payload); err != nil {
			t.Fatalf("record message %s: %v", msg.ID, err)
		}
	}

	events, err := QueryTimelineReadOnly(dbPath, TimelineQueryOptions{
		GuildID:        "g1",
		TargetID:       parentID,
		Contains:       "keyword",
		IncludeContent: true,
		SearchContent:  true,
		Limit:          10,
	})
	if err != nil {
		t.Fatalf("query timeline: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("events = %d, want parent and child thread matches: %+v", len(events), events)
	}
	seen := map[string]bool{}
	for _, event := range events {
		seen[event.MessageID] = true
	}
	if !seen["parent-match"] || !seen["thread-match"] || seen["other-thread"] {
		t.Fatalf("unexpected search results: %+v", events)
	}
}

func TestQueryTimelineReadOnlySearchesAndReturnsWebhookEmbedFields(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "discord.sqlite")
	store, err := Open(Config{Enabled: true, DBPath: dbPath, RecordContent: true})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	message := &discordgo.Message{
		ID:        "webhook-message",
		GuildID:   "g1",
		ChannelID: "c1",
		Timestamp: time.Now(),
		WebhookID: "webhook-1",
		Author:    &discordgo.User{ID: "webhook-author", Username: "Captain Hook", Bot: true},
		Embeds: []*discordgo.MessageEmbed{{
			Title:       "Data correction",
			Description: "The listing is outdated",
			Fields:      []*discordgo.MessageEmbedField{{Name: "Contact", Value: "reporter@example.invalid"}},
		}},
	}
	payload := &discordgo.MessageCreate{Message: message}
	if err := store.Record(context.Background(), EventFromPayload("message_create", payload, func(string) string { return "" }), payload); err != nil {
		t.Fatalf("record webhook message: %v", err)
	}

	events, err := QueryTimelineReadOnly(dbPath, TimelineQueryOptions{
		GuildID:        "g1",
		TargetID:       "c1",
		Contains:       "reporter@example.invalid",
		IncludeContent: true,
		SearchContent:  true,
		Limit:          10,
	})
	if err != nil {
		t.Fatalf("query embed content: %v", err)
	}
	if len(events) != 1 || events[0].MessageID != "webhook-message" || events[0].AuthorUsername != "Captain Hook" || events[0].WebhookID != "webhook-1" || len(events[0].Embeds) != 1 {
		t.Fatalf("embed search events = %+v", events)
	}
	embed := events[0].Embeds[0]
	if embed.Description != "The listing is outdated" || len(embed.Fields) != 1 || embed.Fields[0].Value != "reporter@example.invalid" {
		t.Fatalf("embed details = %#v", embed)
	}

	events, err = QueryTimelineReadOnly(dbPath, TimelineQueryOptions{
		GuildID:  "g1",
		TargetID: "c1",
		Contains: "webhook-1",
		Limit:    10,
	})
	if err != nil {
		t.Fatalf("query webhook identity: %v", err)
	}
	if len(events) != 1 || events[0].AuthorUsername != "Captain Hook" {
		t.Fatalf("webhook identity search events = %+v", events)
	}
}

func TestQueryTimelineReadOnlyEscapesContentSearchWildcards(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "discord.sqlite")
	store, err := Open(Config{Enabled: true, DBPath: dbPath, RecordContent: true})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	msg := &discordgo.Message{ID: "m1", GuildID: "g1", ChannelID: "c1", Content: "ordinary retained content", Timestamp: time.Now(), Author: &discordgo.User{ID: "u1", Username: "alice"}}
	payload := &discordgo.MessageCreate{Message: msg}
	if err := store.Record(context.Background(), EventFromPayload("message_create", payload, func(string) string { return "" }), payload); err != nil {
		t.Fatalf("record message: %v", err)
	}

	events, err := QueryTimelineReadOnly(dbPath, TimelineQueryOptions{
		GuildID:        "g1",
		TargetID:       "c1",
		Contains:       "%",
		IncludeContent: true,
		SearchContent:  true,
		Limit:          10,
	})
	if err != nil {
		t.Fatalf("query wildcard: %v", err)
	}
	if len(events) != 0 {
		t.Fatalf("wildcard content query returned events: %+v", events)
	}
}

func TestQueryTimelineReadOnlyUsesOffsetForPagination(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "discord.sqlite")
	store, err := Open(Config{Enabled: true, DBPath: dbPath, RecordContent: true})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range 3 {
		msg := &discordgo.Message{ID: fmt.Sprintf("m%d", i), GuildID: "g1", ChannelID: "c1", Content: "keyword", Timestamp: base.Add(time.Duration(i) * time.Second), Author: &discordgo.User{ID: "u1", Username: "alice"}}
		payload := &discordgo.MessageCreate{Message: msg}
		evt := EventFromPayload("message_create", payload, func(string) string { return "" })
		evt.RecordedAt = base.Add(time.Duration(i) * time.Second)
		if err := store.Record(context.Background(), evt, payload); err != nil {
			t.Fatalf("record message %s: %v", msg.ID, err)
		}
	}

	events, err := QueryTimelineReadOnly(dbPath, TimelineQueryOptions{
		GuildID:        "g1",
		TargetID:       "c1",
		Contains:       "keyword",
		IncludeContent: true,
		SearchContent:  true,
		Limit:          1,
		Offset:         1,
	})
	if err != nil {
		t.Fatalf("query offset: %v", err)
	}
	if len(events) != 1 || events[0].MessageID != "m1" {
		t.Fatalf("offset page = %+v, want m1", events)
	}
}

func TestQueryTimelineReadOnlyAllowsEmptyContainsForBroadHistory(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "discord.sqlite")
	store, err := Open(Config{Enabled: true, DBPath: dbPath, RecordContent: true})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	msg := &discordgo.Message{ID: "m1", GuildID: "g1", ChannelID: "c1", Content: "broad history row", Timestamp: time.Now(), Author: &discordgo.User{ID: "u1", Username: "alice"}}
	payload := &discordgo.MessageCreate{Message: msg}
	if err := store.Record(context.Background(), EventFromPayload("message_create", payload, func(string) string { return "" }), payload); err != nil {
		t.Fatalf("record message: %v", err)
	}

	events, err := QueryTimelineReadOnly(dbPath, TimelineQueryOptions{
		GuildID:        "g1",
		TargetID:       "c1",
		IncludeContent: true,
		SearchContent:  true,
		Limit:          10,
	})
	if err != nil {
		t.Fatalf("query broad history: %v", err)
	}
	if len(events) != 1 || events[0].MessageID != "m1" {
		t.Fatalf("broad history events = %+v", events)
	}
}

func TestQueryTimelineReadOnlyDecoratesMessageDeleteFromProjection(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "discord.sqlite")
	store, err := Open(Config{Enabled: true, DBPath: dbPath, RecordContent: true})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	created := &discordgo.Message{
		ID:        "m-delete",
		GuildID:   "g1",
		ChannelID: "thread-1",
		Content:   "private detail that should be summarized for authorized audit only",
		Timestamp: time.Now(),
		WebhookID: "webhook-delete",
		Author:    &discordgo.User{ID: "author-1", Username: "alice"},
		Embeds: []*discordgo.MessageEmbed{{
			Title:  "Deleted webhook report",
			Fields: []*discordgo.MessageEmbedField{{Name: "Contact", Value: "deleted@example.invalid"}},
		}},
	}
	createPayload := &discordgo.MessageCreate{Message: created}
	if err := store.Record(context.Background(), EventFromPayload("message_create", createPayload, func(string) string { return "channel-1" }), createPayload); err != nil {
		t.Fatalf("record message: %v", err)
	}

	deletePayload := &discordgo.MessageDelete{Message: &discordgo.Message{
		ID:        "m-delete",
		GuildID:   "g1",
		ChannelID: "thread-1",
	}}
	if err := store.Record(context.Background(), EventFromPayload("message_delete", deletePayload, func(string) string { return "channel-1" }), deletePayload); err != nil {
		t.Fatalf("record delete: %v", err)
	}

	events, err := QueryTimelineReadOnly(dbPath, TimelineQueryOptions{
		GuildID:   "g1",
		TargetID:  "thread-1",
		EventType: "message_delete",
		Limit:     10,
	})
	if err != nil {
		t.Fatalf("query delete timeline: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1: %+v", len(events), events)
	}
	evt := events[0]
	if evt.OriginalAuthorID != "author-1" || evt.OriginalAuthorUsername != "alice" {
		t.Fatalf("original author = %q/%q, want author-1/alice: %+v", evt.OriginalAuthorID, evt.OriginalAuthorUsername, evt)
	}
	if evt.UserID != "" {
		t.Fatalf("message_delete user_id = %q, want empty because gateway event does not expose deleter", evt.UserID)
	}
	if evt.ContentSnippet != "" {
		t.Fatalf("content snippet should be omitted by default, got %q", evt.ContentSnippet)
	}
	if evt.DeletionActorID != "" || !strings.Contains(evt.DeletionNote, "does not identify who deleted") {
		t.Fatalf("deletion attribution fields = actor %q note %q", evt.DeletionActorID, evt.DeletionNote)
	}
	events, err = QueryTimelineReadOnly(dbPath, TimelineQueryOptions{
		GuildID:   "g1",
		TargetID:  "thread-1",
		EventType: "message_delete",
		Contains:  "alice",
		Limit:     10,
	})
	if err != nil {
		t.Fatalf("query delete timeline by original author: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("delete search by original author returned %d events: %+v", len(events), events)
	}

	events, err = QueryTimelineReadOnly(dbPath, TimelineQueryOptions{
		GuildID:        "g1",
		TargetID:       "thread-1",
		EventType:      "message_delete",
		IncludeContent: true,
		Limit:          10,
	})
	if err != nil {
		t.Fatalf("query delete timeline with content: %v", err)
	}
	if len(events) != 1 || !strings.Contains(events[0].ContentSnippet, "private detail") {
		t.Fatalf("content snippet not returned for authorized content query: %+v", events)
	}
	if events[0].WebhookID != "webhook-delete" || len(events[0].Embeds) != 1 || events[0].Embeds[0].Fields[0].Value != "deleted@example.invalid" {
		t.Fatalf("deleted webhook details not returned from projection: %+v", events[0])
	}
}

func TestQueryTimelineReadOnlyDecoratesMessageDeleteBulk(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "discord.sqlite")
	store, err := Open(Config{Enabled: true, DBPath: dbPath, RecordContent: true})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	payload := &discordgo.MessageDeleteBulk{
		GuildID:   "g1",
		ChannelID: "thread-1",
		Messages:  []string{"m1", "m2"},
	}
	if err := store.Record(context.Background(), EventFromPayload("message_delete_bulk", payload, func(string) string { return "channel-1" }), payload); err != nil {
		t.Fatalf("record bulk delete: %v", err)
	}

	events, err := QueryTimelineReadOnly(dbPath, TimelineQueryOptions{
		GuildID:   "g1",
		TargetID:  "thread-1",
		EventType: "message_delete_bulk",
		Limit:     10,
	})
	if err != nil {
		t.Fatalf("query bulk delete timeline: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1: %+v", len(events), events)
	}
	if events[0].DeletedMessageCount != 2 || strings.Join(events[0].DeletedMessageIDs, ",") != "m1,m2" {
		t.Fatalf("bulk deleted messages = count %d ids %+v", events[0].DeletedMessageCount, events[0].DeletedMessageIDs)
	}
	if events[0].DeletionActorID != "" || !strings.Contains(events[0].DeletionNote, "not who deleted") {
		t.Fatalf("bulk deletion attribution = actor %q note %q", events[0].DeletionActorID, events[0].DeletionNote)
	}
}

func openTestDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	return db
}
