package audit

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
	_ "modernc.org/sqlite"
)

type Config struct {
	Enabled       bool
	DataDir       string
	DBPath        string
	QueueSize     int
	RetentionDays int
	RecordContent bool
	RecordTyping  bool
}

type Store struct {
	db            *sql.DB
	recordContent bool
}

type Event struct {
	Type            string
	GuildID         string
	ChannelID       string
	ThreadID        string
	ParentChannelID string
	MessageID       string
	UserID          string
	AuthorID        string
	AuthorUsername  string
	AuthorIsBot     *bool
	Content         string
	EventTS         time.Time
	RecordedAt      time.Time
	RawJSON         string
}

type BotEvent struct {
	Type            string         `json:"type"`
	GuildID         string         `json:"guild_id,omitempty"`
	ChannelID       string         `json:"channel_id,omitempty"`
	TargetID        string         `json:"target_id,omitempty"`
	ThreadID        string         `json:"thread_id,omitempty"`
	ParentChannelID string         `json:"parent_channel_id,omitempty"`
	MessageID       string         `json:"message_id,omitempty"`
	InteractionID   string         `json:"interaction_id,omitempty"`
	JobID           string         `json:"job_id,omitempty"`
	UserID          string         `json:"user_id,omitempty"`
	Username        string         `json:"username,omitempty"`
	Command         string         `json:"command,omitempty"`
	Source          string         `json:"source,omitempty"`
	Status          string         `json:"status,omitempty"`
	Content         string         `json:"content,omitempty"`
	Error           string         `json:"error,omitempty"`
	Model           string         `json:"model,omitempty"`
	Metadata        map[string]any `json:"metadata,omitempty"`
	OccurredAt      time.Time      `json:"occurred_at,omitempty"`
}

type TimelineEvent struct {
	Kind                   string                    `json:"kind"`
	Type                   string                    `json:"type"`
	ChannelID              string                    `json:"channel_id"`
	TargetID               string                    `json:"target_id"`
	ThreadID               string                    `json:"thread_id"`
	MessageID              string                    `json:"message_id"`
	UserID                 string                    `json:"user_id"`
	AuthorID               string                    `json:"author_id,omitempty"`
	AuthorUsername         string                    `json:"author_username,omitempty"`
	WebhookID              string                    `json:"webhook_id,omitempty"`
	Command                string                    `json:"command"`
	Status                 string                    `json:"status"`
	Content                string                    `json:"content,omitempty"`
	Embeds                 []*discordgo.MessageEmbed `json:"embeds,omitempty"`
	RecordedAt             string                    `json:"recorded_at"`
	OriginalAuthorID       string                    `json:"original_author_id,omitempty"`
	OriginalAuthorUsername string                    `json:"original_author_username,omitempty"`
	ContentSnippet         string                    `json:"content_snippet,omitempty"`
	DeletionActorID        string                    `json:"deletion_actor_id,omitempty"`
	DeletionActorSource    string                    `json:"deletion_actor_source,omitempty"`
	DeletionNote           string                    `json:"deletion_note,omitempty"`
	DeletedMessageCount    int                       `json:"deleted_message_count,omitempty"`
	DeletedMessageIDs      []string                  `json:"deleted_message_ids,omitempty"`
	embedsJSON             string
	rawJSON                string
}

func Open(cfg Config) (*Store, error) {
	path := cfg.DBPath
	if path == "" {
		path = filepath.Join(cfg.DataDir, "audit", "discord.sqlite")
	}
	if path == "" {
		return nil, errors.New("audit db path is empty")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	s := &Store{db: db, recordContent: cfg.RecordContent}
	if err := s.init(); err != nil {
		_ = db.Close()
		return nil, err
	}
	if cfg.RetentionDays > 0 {
		if err := s.Prune(context.Background(), cfg.RetentionDays); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	return s, nil
}

func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *Store) init() error {
	stmts := []string{
		`PRAGMA journal_mode=WAL`,
		`PRAGMA busy_timeout=5000`,
		`CREATE TABLE IF NOT EXISTS discord_events (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			event_type TEXT NOT NULL,
			guild_id TEXT,
			channel_id TEXT,
			thread_id TEXT,
			parent_channel_id TEXT,
			message_id TEXT,
			user_id TEXT,
			author_id TEXT,
			author_username TEXT,
			author_is_bot INTEGER,
			content TEXT,
			embeds_json TEXT,
			event_ts TEXT,
			recorded_at TEXT NOT NULL,
			raw_json TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_discord_events_channel_recorded ON discord_events(channel_id, recorded_at)`,
		`CREATE INDEX IF NOT EXISTS idx_discord_events_message ON discord_events(message_id)`,
		`CREATE INDEX IF NOT EXISTS idx_discord_events_user_recorded ON discord_events(user_id, recorded_at)`,
		`CREATE INDEX IF NOT EXISTS idx_discord_events_type_recorded ON discord_events(event_type, recorded_at)`,
		`CREATE TABLE IF NOT EXISTS discord_messages (
			message_id TEXT PRIMARY KEY,
			guild_id TEXT,
			channel_id TEXT,
			thread_id TEXT,
			parent_channel_id TEXT,
			author_id TEXT,
			author_username TEXT,
			author_is_bot INTEGER,
			content TEXT,
			embeds_json TEXT,
			message_type INTEGER,
			flags INTEGER,
			tts INTEGER,
			mention_everyone INTEGER,
			pinned INTEGER,
			webhook_id TEXT,
			edited_at TEXT,
			deleted_at TEXT,
			created_at TEXT,
			first_recorded_at TEXT NOT NULL,
			last_recorded_at TEXT NOT NULL,
			raw_json TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_discord_messages_channel_created ON discord_messages(channel_id, created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_discord_messages_author_created ON discord_messages(author_id, created_at)`,
		`CREATE TABLE IF NOT EXISTS discord_attachments (
			attachment_id TEXT,
			message_id TEXT NOT NULL,
			guild_id TEXT,
			channel_id TEXT,
			thread_id TEXT,
			filename TEXT,
			content_type TEXT,
			size INTEGER,
			width INTEGER,
			height INTEGER,
			url TEXT,
			proxy_url TEXT,
			ephemeral INTEGER,
			duration_secs REAL,
			flags INTEGER,
			recorded_at TEXT NOT NULL,
			raw_json TEXT NOT NULL,
			PRIMARY KEY (message_id, attachment_id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_discord_attachments_message ON discord_attachments(message_id)`,
		`CREATE TABLE IF NOT EXISTS discord_reactions (
			message_id TEXT NOT NULL,
			channel_id TEXT NOT NULL,
			guild_id TEXT,
			user_id TEXT NOT NULL,
			emoji_id TEXT NOT NULL DEFAULT '',
			emoji_name TEXT NOT NULL DEFAULT '',
			emoji_animated INTEGER,
			added_at TEXT,
			removed_at TEXT,
			last_event_at TEXT NOT NULL,
			raw_json TEXT NOT NULL,
			PRIMARY KEY (message_id, user_id, emoji_id, emoji_name)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_discord_reactions_message ON discord_reactions(message_id)`,
		`CREATE TABLE IF NOT EXISTS discord_threads (
			thread_id TEXT PRIMARY KEY,
			guild_id TEXT,
			parent_channel_id TEXT,
			name TEXT,
			channel_type INTEGER,
			archived INTEGER,
			locked INTEGER,
			deleted_at TEXT,
			created_at TEXT,
			first_recorded_at TEXT NOT NULL,
			last_recorded_at TEXT NOT NULL,
			raw_json TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_discord_threads_parent ON discord_threads(parent_channel_id, last_recorded_at)`,
		`CREATE TABLE IF NOT EXISTS bot_audit_events (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			event_type TEXT NOT NULL,
			guild_id TEXT,
			channel_id TEXT,
			target_id TEXT,
			thread_id TEXT,
			parent_channel_id TEXT,
			message_id TEXT,
			interaction_id TEXT,
			job_id TEXT,
			user_id TEXT,
			username TEXT,
			command TEXT,
			source TEXT,
			status TEXT,
			content TEXT,
			error TEXT,
			model TEXT,
			metadata_json TEXT,
			occurred_at TEXT NOT NULL,
			recorded_at TEXT NOT NULL,
			raw_json TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_bot_audit_events_target_time ON bot_audit_events(target_id, occurred_at)`,
		`CREATE INDEX IF NOT EXISTS idx_bot_audit_events_user_time ON bot_audit_events(user_id, occurred_at)`,
		`CREATE INDEX IF NOT EXISTS idx_bot_audit_events_type_time ON bot_audit_events(event_type, occurred_at)`,
		`CREATE INDEX IF NOT EXISTS idx_bot_audit_events_job ON bot_audit_events(job_id)`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.Exec(stmt); err != nil {
			return err
		}
	}
	for _, table := range []string{"discord_events", "discord_messages"} {
		if err := ensureColumn(s.db, table, "embeds_json", "TEXT"); err != nil {
			return err
		}
	}
	return nil
}

func ensureColumn(db *sql.DB, table, column, definition string) error {
	rows, err := db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return fmt.Errorf("inspect %s schema: %w", table, err)
	}
	found := false
	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, columnType string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			_ = rows.Close()
			return fmt.Errorf("inspect %s column: %w", table, err)
		}
		if name == column {
			found = true
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("inspect %s schema: %w", table, err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close %s schema query: %w", table, err)
	}
	if found {
		return nil
	}
	if _, err := db.Exec("ALTER TABLE " + table + " ADD COLUMN " + column + " " + definition); err != nil {
		return fmt.Errorf("add %s.%s: %w", table, column, err)
	}
	return nil
}

func (s *Store) RecordBotEvent(ctx context.Context, evt BotEvent) error {
	if s == nil || s.db == nil {
		return nil
	}
	now := time.Now()
	if evt.OccurredAt.IsZero() {
		evt.OccurredAt = now
	}
	if !s.recordContent {
		evt.Content = ""
	}
	raw, err := marshalPayload(evt, s.recordContent)
	if err != nil {
		return err
	}
	var metadata any
	if len(evt.Metadata) > 0 {
		data, err := marshalPayload(evt.Metadata, s.recordContent)
		if err != nil {
			return err
		}
		metadata = string(data)
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO bot_audit_events (
		event_type, guild_id, channel_id, target_id, thread_id, parent_channel_id,
		message_id, interaction_id, job_id, user_id, username, command, source, status,
		content, error, model, metadata_json, occurred_at, recorded_at, raw_json
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		evt.Type, nullEmpty(evt.GuildID), nullEmpty(evt.ChannelID), nullEmpty(evt.TargetID),
		nullEmpty(evt.ThreadID), nullEmpty(evt.ParentChannelID), nullEmpty(evt.MessageID),
		nullEmpty(evt.InteractionID), nullEmpty(evt.JobID), nullEmpty(evt.UserID),
		nullEmpty(evt.Username), nullEmpty(evt.Command), nullEmpty(evt.Source), nullEmpty(evt.Status),
		nullEmpty(evt.Content), nullEmpty(evt.Error), nullEmpty(evt.Model), metadata,
		formatTime(evt.OccurredAt), formatTime(now), string(raw))
	return err
}

func (s *Store) Record(ctx context.Context, evt Event, projection any) error {
	if s == nil || s.db == nil {
		return nil
	}
	if evt.RecordedAt.IsZero() {
		evt.RecordedAt = time.Now()
	}
	if !s.recordContent {
		evt.Content = ""
	}
	raw := evt.RawJSON
	if raw == "" {
		data, err := marshalPayload(projection, s.recordContent)
		if err != nil {
			return err
		}
		raw = string(data)
	}
	embedsJSON, replaceEmbeds, err := eventEmbedsJSON(projection, evt.Type, s.recordContent)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := s.insertEvent(ctx, tx, evt, raw, embedsJSON); err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := s.project(ctx, tx, evt, projection, raw, embedsJSON, replaceEmbeds); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func (s *Store) insertEvent(ctx context.Context, tx *sql.Tx, evt Event, raw string, embedsJSON any) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO discord_events (
		event_type, guild_id, channel_id, thread_id, parent_channel_id, message_id,
		user_id, author_id, author_username, author_is_bot, content, embeds_json, event_ts, recorded_at, raw_json
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		evt.Type, nullEmpty(evt.GuildID), nullEmpty(evt.ChannelID), nullEmpty(evt.ThreadID),
		nullEmpty(evt.ParentChannelID), nullEmpty(evt.MessageID), nullEmpty(evt.UserID),
		nullEmpty(evt.AuthorID), nullEmpty(evt.AuthorUsername), nullableBool(evt.AuthorIsBot),
		nullEmpty(evt.Content), embedsJSON, formatTime(evt.EventTS), formatTime(evt.RecordedAt), raw)
	return err
}

func (s *Store) project(ctx context.Context, tx *sql.Tx, evt Event, payload any, raw string, embedsJSON any, replaceEmbeds bool) error {
	switch v := payload.(type) {
	case *discordgo.MessageCreate:
		return s.upsertMessage(ctx, tx, v.Message, evt, raw, embedsJSON, replaceEmbeds, false)
	case *discordgo.MessageUpdate:
		return s.upsertMessage(ctx, tx, v.Message, evt, raw, embedsJSON, replaceEmbeds, false)
	case *discordgo.MessageDelete:
		return s.markMessageDeleted(ctx, tx, v.Message, evt, raw)
	case *discordgo.MessageDeleteBulk:
		for _, id := range v.Messages {
			if _, err := tx.ExecContext(ctx, `INSERT INTO discord_messages (
				message_id, guild_id, channel_id, deleted_at, first_recorded_at, last_recorded_at, raw_json
			) VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(message_id) DO UPDATE SET
				deleted_at=excluded.deleted_at,
				last_recorded_at=excluded.last_recorded_at,
				raw_json=excluded.raw_json`,
				id, nullEmpty(v.GuildID), nullEmpty(v.ChannelID), formatTime(evt.RecordedAt), formatTime(evt.RecordedAt), formatTime(evt.RecordedAt), raw); err != nil {
				return err
			}
		}
	case *discordgo.MessageReactionAdd:
		return s.upsertReaction(ctx, tx, v.MessageReaction, raw, evt.RecordedAt, true)
	case *discordgo.MessageReactionRemove:
		return s.upsertReaction(ctx, tx, v.MessageReaction, raw, evt.RecordedAt, false)
	case *discordgo.MessageReactionRemoveAll:
		if v.MessageReaction == nil {
			return nil
		}
		_, err := tx.ExecContext(ctx, `UPDATE discord_reactions SET removed_at=?, last_event_at=?, raw_json=? WHERE message_id=? AND channel_id=?`,
			formatTime(evt.RecordedAt), formatTime(evt.RecordedAt), raw, v.MessageID, v.ChannelID)
		return err
	case *discordgo.ThreadCreate:
		return s.upsertThread(ctx, tx, v.Channel, raw, evt.RecordedAt, false)
	case *discordgo.ThreadUpdate:
		return s.upsertThread(ctx, tx, v.Channel, raw, evt.RecordedAt, false)
	case *discordgo.ThreadDelete:
		return s.upsertThread(ctx, tx, v.Channel, raw, evt.RecordedAt, true)
	}
	return nil
}

func (s *Store) upsertMessage(ctx context.Context, tx *sql.Tx, msg *discordgo.Message, evt Event, raw string, embedsJSON any, replaceEmbeds, deleted bool) error {
	if msg == nil || msg.ID == "" {
		return nil
	}
	content := msg.Content
	if !s.recordContent {
		content = ""
	}
	threadID, parentID := messageThreadIDs(msg)
	if threadID == "" {
		threadID = evt.ThreadID
	}
	if parentID == "" {
		parentID = evt.ParentChannelID
	}
	authorID, username, isBot := messageAuthor(msg)
	createdAt := msg.Timestamp
	deletedAt := time.Time{}
	if deleted {
		deletedAt = evt.RecordedAt
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO discord_messages (
		message_id, guild_id, channel_id, thread_id, parent_channel_id, author_id,
		author_username, author_is_bot, content, embeds_json, message_type, flags, tts, mention_everyone,
		pinned, webhook_id, edited_at, deleted_at, created_at, first_recorded_at, last_recorded_at, raw_json
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(message_id) DO UPDATE SET
		guild_id=COALESCE(excluded.guild_id, discord_messages.guild_id),
		channel_id=COALESCE(excluded.channel_id, discord_messages.channel_id),
		thread_id=COALESCE(excluded.thread_id, discord_messages.thread_id),
		parent_channel_id=COALESCE(excluded.parent_channel_id, discord_messages.parent_channel_id),
		author_id=COALESCE(excluded.author_id, discord_messages.author_id),
		author_username=COALESCE(excluded.author_username, discord_messages.author_username),
		author_is_bot=COALESCE(excluded.author_is_bot, discord_messages.author_is_bot),
		content=excluded.content,
		embeds_json=CASE WHEN ? THEN excluded.embeds_json ELSE discord_messages.embeds_json END,
		message_type=excluded.message_type,
		flags=excluded.flags,
		tts=excluded.tts,
		mention_everyone=excluded.mention_everyone,
		pinned=excluded.pinned,
		webhook_id=COALESCE(excluded.webhook_id, discord_messages.webhook_id),
		edited_at=COALESCE(excluded.edited_at, discord_messages.edited_at),
		deleted_at=COALESCE(excluded.deleted_at, discord_messages.deleted_at),
		created_at=COALESCE(excluded.created_at, discord_messages.created_at),
		last_recorded_at=excluded.last_recorded_at,
		raw_json=excluded.raw_json`,
		msg.ID, nullEmpty(msg.GuildID), nullEmpty(msg.ChannelID), nullEmpty(threadID), nullEmpty(parentID),
		nullEmpty(authorID), nullEmpty(username), nullableBool(isBot), nullEmpty(content), embedsJSON, int(msg.Type),
		int(msg.Flags), boolInt(msg.TTS), boolInt(msg.MentionEveryone), boolInt(msg.Pinned), nullEmpty(msg.WebhookID),
		formatTimePtr(msg.EditedTimestamp), formatTime(deletedAt), formatTime(createdAt), formatTime(evt.RecordedAt), formatTime(evt.RecordedAt), raw,
		boolInt(replaceEmbeds))
	if err != nil {
		return err
	}
	for _, att := range msg.Attachments {
		if att == nil {
			continue
		}
		attRaw, _ := json.Marshal(att)
		if _, err := tx.ExecContext(ctx, `INSERT INTO discord_attachments (
			attachment_id, message_id, guild_id, channel_id, thread_id, filename, content_type,
			size, width, height, url, proxy_url, ephemeral, duration_secs, flags, recorded_at, raw_json
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(message_id, attachment_id) DO UPDATE SET
			filename=excluded.filename,
			content_type=excluded.content_type,
			size=excluded.size,
			width=excluded.width,
			height=excluded.height,
			url=excluded.url,
			proxy_url=excluded.proxy_url,
			ephemeral=excluded.ephemeral,
			duration_secs=excluded.duration_secs,
			flags=excluded.flags,
			recorded_at=excluded.recorded_at,
			raw_json=excluded.raw_json`,
			att.ID, msg.ID, nullEmpty(msg.GuildID), nullEmpty(msg.ChannelID), nullEmpty(threadID), nullEmpty(att.Filename),
			nullEmpty(att.ContentType), att.Size, att.Width, att.Height, nullEmpty(att.URL), nullEmpty(att.ProxyURL),
			boolInt(att.Ephemeral), att.DurationSecs, int(att.Flags), formatTime(evt.RecordedAt), string(attRaw)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) markMessageDeleted(ctx context.Context, tx *sql.Tx, msg *discordgo.Message, evt Event, raw string) error {
	if msg == nil || msg.ID == "" {
		return nil
	}
	threadID, parentID := messageThreadIDs(msg)
	if threadID == "" {
		threadID = evt.ThreadID
	}
	if parentID == "" {
		parentID = evt.ParentChannelID
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO discord_messages (
		message_id, guild_id, channel_id, thread_id, parent_channel_id,
		deleted_at, first_recorded_at, last_recorded_at, raw_json
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(message_id) DO UPDATE SET
		guild_id=COALESCE(excluded.guild_id, discord_messages.guild_id),
		channel_id=COALESCE(excluded.channel_id, discord_messages.channel_id),
		thread_id=COALESCE(excluded.thread_id, discord_messages.thread_id),
		parent_channel_id=COALESCE(excluded.parent_channel_id, discord_messages.parent_channel_id),
		deleted_at=excluded.deleted_at,
		last_recorded_at=excluded.last_recorded_at,
		raw_json=excluded.raw_json`,
		msg.ID, nullEmpty(msg.GuildID), nullEmpty(msg.ChannelID), nullEmpty(threadID), nullEmpty(parentID),
		formatTime(evt.RecordedAt), formatTime(evt.RecordedAt), formatTime(evt.RecordedAt), raw)
	return err
}

func (s *Store) upsertReaction(ctx context.Context, tx *sql.Tx, reaction *discordgo.MessageReaction, raw string, recordedAt time.Time, added bool) error {
	if reaction == nil {
		return nil
	}
	emojiID := reaction.Emoji.ID
	emojiName := reaction.Emoji.Name
	if added {
		_, err := tx.ExecContext(ctx, `INSERT INTO discord_reactions (
			message_id, channel_id, guild_id, user_id, emoji_id, emoji_name, emoji_animated, added_at, removed_at, last_event_at, raw_json
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULL, ?, ?)
		ON CONFLICT(message_id, user_id, emoji_id, emoji_name) DO UPDATE SET
			added_at=excluded.added_at,
			removed_at=NULL,
			last_event_at=excluded.last_event_at,
			raw_json=excluded.raw_json`,
			reaction.MessageID, reaction.ChannelID, nullEmpty(reaction.GuildID), reaction.UserID, emojiID, emojiName,
			boolInt(reaction.Emoji.Animated), formatTime(recordedAt), formatTime(recordedAt), raw)
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO discord_reactions (
		message_id, channel_id, guild_id, user_id, emoji_id, emoji_name, emoji_animated, removed_at, last_event_at, raw_json
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(message_id, user_id, emoji_id, emoji_name) DO UPDATE SET
		removed_at=excluded.removed_at,
		last_event_at=excluded.last_event_at,
		raw_json=excluded.raw_json`,
		reaction.MessageID, reaction.ChannelID, nullEmpty(reaction.GuildID), reaction.UserID, emojiID, emojiName,
		boolInt(reaction.Emoji.Animated), formatTime(recordedAt), formatTime(recordedAt), raw)
	return err
}

func (s *Store) upsertThread(ctx context.Context, tx *sql.Tx, ch *discordgo.Channel, raw string, recordedAt time.Time, deleted bool) error {
	if ch == nil || ch.ID == "" {
		return nil
	}
	archived, locked := 0, 0
	if ch.ThreadMetadata != nil {
		archived = boolInt(ch.ThreadMetadata.Archived)
		locked = boolInt(ch.ThreadMetadata.Locked)
	}
	var deletedAt any
	if deleted {
		deletedAt = formatTime(recordedAt)
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO discord_threads (
		thread_id, guild_id, parent_channel_id, name, channel_type, archived, locked,
		deleted_at, created_at, first_recorded_at, last_recorded_at, raw_json
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(thread_id) DO UPDATE SET
		guild_id=COALESCE(excluded.guild_id, discord_threads.guild_id),
		parent_channel_id=COALESCE(excluded.parent_channel_id, discord_threads.parent_channel_id),
		name=COALESCE(excluded.name, discord_threads.name),
		channel_type=excluded.channel_type,
		archived=excluded.archived,
		locked=excluded.locked,
		deleted_at=COALESCE(excluded.deleted_at, discord_threads.deleted_at),
		last_recorded_at=excluded.last_recorded_at,
		raw_json=excluded.raw_json`,
		ch.ID, nullEmpty(ch.GuildID), nullEmpty(ch.ParentID), nullEmpty(ch.Name), int(ch.Type),
		archived, locked, deletedAt, "", formatTime(recordedAt), formatTime(recordedAt), raw)
	return err
}

func (s *Store) Prune(ctx context.Context, retentionDays int) error {
	if retentionDays <= 0 {
		return nil
	}
	cutoff := time.Now().AddDate(0, 0, -retentionDays).Format(time.RFC3339)
	for _, stmt := range []string{
		`DELETE FROM discord_events WHERE recorded_at < ?`,
		`DELETE FROM discord_attachments WHERE recorded_at < ?`,
		`DELETE FROM discord_reactions WHERE last_event_at < ?`,
		`DELETE FROM discord_messages WHERE last_recorded_at < ?`,
		`DELETE FROM discord_threads WHERE last_recorded_at < ?`,
		`DELETE FROM bot_audit_events WHERE recorded_at < ?`,
	} {
		if _, err := s.db.ExecContext(ctx, stmt, cutoff); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) RecentTimeline(ctx context.Context, targetID string, limit int) ([]TimelineEvent, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := s.db.QueryContext(ctx, `SELECT kind, event_type, channel_id, target_id, thread_id, message_id, user_id, author_id, author_username, webhook_id, command, status, content, recorded_at,
	original_author_id, original_author_username, content_snippet, deletion_actor_id, deletion_actor_source, deletion_note, embeds_json, raw_json
FROM (
	SELECT 'discord' AS kind, de.event_type, COALESCE(de.channel_id, '') AS channel_id, COALESCE(de.channel_id, '') AS target_id, COALESCE(de.thread_id, '') AS thread_id, COALESCE(de.message_id, '') AS message_id, COALESCE(de.user_id, '') AS user_id,
		COALESCE(de.author_id, '') AS author_id, COALESCE(de.author_username, '') AS author_username, COALESCE(dm.webhook_id, '') AS webhook_id,
		'' AS command, '' AS status, COALESCE(de.content, '') AS content, de.recorded_at,
		CASE WHEN de.event_type = 'message_delete' THEN COALESCE(dm.author_id, '') ELSE '' END AS original_author_id,
		CASE WHEN de.event_type = 'message_delete' THEN COALESCE(dm.author_username, '') ELSE '' END AS original_author_username,
		CASE WHEN de.event_type = 'message_delete' THEN COALESCE(dm.content, '') ELSE '' END AS content_snippet,
		'' AS deletion_actor_id,
		CASE WHEN de.event_type IN ('message_delete', 'message_delete_bulk') THEN 'discord_gateway_delete_event' ELSE '' END AS deletion_actor_source,
		CASE
			WHEN de.event_type = 'message_delete' THEN 'Discord gateway message_delete does not identify who deleted the message. user_id is the original message author when available, not the deleter.'
			WHEN de.event_type = 'message_delete_bulk' THEN 'Discord gateway message_delete_bulk identifies deleted message IDs but not who deleted them.'
			ELSE ''
		END AS deletion_note,
		CASE WHEN de.event_type = 'message_delete' THEN COALESCE(dm.embeds_json, '') ELSE COALESCE(de.embeds_json, '') END AS embeds_json,
		COALESCE(de.raw_json, '') AS raw_json
	FROM discord_events de
	LEFT JOIN discord_messages dm ON de.message_id = dm.message_id
	WHERE de.channel_id = ? OR de.thread_id = ? OR de.parent_channel_id = ?
	UNION ALL
	SELECT 'bot' AS kind, event_type, COALESCE(channel_id, '') AS channel_id, COALESCE(target_id, '') AS target_id, COALESCE(thread_id, '') AS thread_id, COALESCE(message_id, '') AS message_id, COALESCE(user_id, '') AS user_id,
		'' AS author_id, '' AS author_username, '' AS webhook_id,
		COALESCE(command, '') AS command, COALESCE(status, '') AS status, COALESCE(content, '') AS content, recorded_at,
		'' AS original_author_id, '' AS original_author_username, '' AS content_snippet,
		'' AS deletion_actor_id, '' AS deletion_actor_source, '' AS deletion_note,
		'' AS embeds_json, '' AS raw_json
	FROM bot_audit_events
	WHERE target_id = ? OR channel_id = ? OR thread_id = ? OR parent_channel_id = ?
)
ORDER BY recorded_at DESC
LIMIT ?`, targetID, targetID, targetID, targetID, targetID, targetID, targetID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []TimelineEvent
	for rows.Next() {
		var e TimelineEvent
		if err := rows.Scan(&e.Kind, &e.Type, &e.ChannelID, &e.TargetID, &e.ThreadID, &e.MessageID, &e.UserID, &e.AuthorID, &e.AuthorUsername, &e.WebhookID, &e.Command, &e.Status, &e.Content, &e.RecordedAt, &e.OriginalAuthorID, &e.OriginalAuthorUsername, &e.ContentSnippet, &e.DeletionActorID, &e.DeletionActorSource, &e.DeletionNote, &e.embedsJSON, &e.rawJSON); err != nil {
			return nil, err
		}
		normalizeTimelineEvent(&e)
		out = append(out, e)
	}
	return out, rows.Err()
}

func EventFromPayload(eventType string, payload any, parentChannelID func(string) string) Event {
	evt := Event{Type: eventType, RecordedAt: time.Now()}
	switch v := payload.(type) {
	case *discordgo.MessageCreate:
		fillMessageEvent(&evt, v.Message, parentChannelID)
	case *discordgo.MessageUpdate:
		fillMessageEvent(&evt, v.Message, parentChannelID)
	case *discordgo.MessageDelete:
		fillMessageEvent(&evt, v.Message, parentChannelID)
	case *discordgo.MessageDeleteBulk:
		evt.GuildID = v.GuildID
		evt.ChannelID = v.ChannelID
		evt.ParentChannelID = parentChannelID(v.ChannelID)
		if evt.ParentChannelID != "" {
			evt.ThreadID = v.ChannelID
		}
	case *discordgo.MessageReactionAdd:
		fillReactionEvent(&evt, v.MessageReaction, parentChannelID)
		evt.UserID = v.UserID
	case *discordgo.MessageReactionRemove:
		fillReactionEvent(&evt, v.MessageReaction, parentChannelID)
		evt.UserID = v.UserID
	case *discordgo.MessageReactionRemoveAll:
		fillReactionEvent(&evt, v.MessageReaction, parentChannelID)
	case *discordgo.ThreadCreate:
		fillChannelEvent(&evt, v.Channel)
		evt.Type = eventType
	case *discordgo.ThreadUpdate:
		fillChannelEvent(&evt, v.Channel)
		evt.Type = eventType
	case *discordgo.ThreadDelete:
		fillChannelEvent(&evt, v.Channel)
		evt.Type = eventType
	case *discordgo.ChannelCreate:
		fillChannelEvent(&evt, v.Channel)
	case *discordgo.ChannelUpdate:
		fillChannelEvent(&evt, v.Channel)
	case *discordgo.ChannelDelete:
		fillChannelEvent(&evt, v.Channel)
	case *discordgo.ChannelPinsUpdate:
		evt.GuildID = v.GuildID
		evt.ChannelID = v.ChannelID
		evt.ParentChannelID = parentChannelID(v.ChannelID)
		if evt.ParentChannelID != "" {
			evt.ThreadID = v.ChannelID
		}
		evt.EventTS = parseDiscordTime(v.LastPinTimestamp)
	case *discordgo.InteractionCreate:
		if v.Interaction != nil {
			evt.GuildID = v.GuildID
			evt.ChannelID = v.ChannelID
			evt.UserID, evt.AuthorUsername = interactionUser(v.Interaction)
			evt.ParentChannelID = parentChannelID(v.ChannelID)
			if evt.ParentChannelID != "" {
				evt.ThreadID = v.ChannelID
			}
		}
	case *discordgo.TypingStart:
		evt.GuildID = v.GuildID
		evt.ChannelID = v.ChannelID
		evt.UserID = v.UserID
		evt.EventTS = time.Unix(int64(v.Timestamp), 0)
		evt.ParentChannelID = parentChannelID(v.ChannelID)
		if evt.ParentChannelID != "" {
			evt.ThreadID = v.ChannelID
		}
	}
	return evt
}

func fillMessageEvent(evt *Event, msg *discordgo.Message, parentChannelID func(string) string) {
	if msg == nil {
		return
	}
	evt.GuildID = msg.GuildID
	evt.ChannelID = msg.ChannelID
	evt.MessageID = msg.ID
	evt.Content = msg.Content
	evt.EventTS = msg.Timestamp
	evt.ThreadID, evt.ParentChannelID = messageThreadIDs(msg)
	if evt.ParentChannelID == "" && parentChannelID != nil {
		evt.ParentChannelID = parentChannelID(msg.ChannelID)
		if evt.ParentChannelID != "" {
			evt.ThreadID = msg.ChannelID
		}
	}
	evt.AuthorID, evt.AuthorUsername, evt.AuthorIsBot = messageAuthor(msg)
	evt.UserID = evt.AuthorID
}

func fillReactionEvent(evt *Event, reaction *discordgo.MessageReaction, parentChannelID func(string) string) {
	if reaction == nil {
		return
	}
	evt.GuildID = reaction.GuildID
	evt.ChannelID = reaction.ChannelID
	evt.MessageID = reaction.MessageID
	evt.UserID = reaction.UserID
	evt.ParentChannelID = parentChannelID(reaction.ChannelID)
	if evt.ParentChannelID != "" {
		evt.ThreadID = reaction.ChannelID
	}
}

func fillChannelEvent(evt *Event, ch *discordgo.Channel) {
	if ch == nil {
		return
	}
	evt.GuildID = ch.GuildID
	evt.ChannelID = ch.ID
	if ch.IsThread() {
		evt.ThreadID = ch.ID
		evt.ParentChannelID = ch.ParentID
	}
}

func messageThreadIDs(msg *discordgo.Message) (threadID, parentID string) {
	if msg == nil {
		return "", ""
	}
	if msg.Thread != nil {
		return msg.Thread.ID, msg.ChannelID
	}
	return "", ""
}

func messageAuthor(msg *discordgo.Message) (string, string, *bool) {
	if msg == nil || msg.Author == nil {
		return "", "", nil
	}
	isBot := msg.Author.Bot
	name := strings.TrimSpace(msg.Author.Username)
	if msg.Author.Discriminator != "" && msg.Author.Discriminator != "0" {
		name = fmt.Sprintf("%s#%s", name, msg.Author.Discriminator)
	}
	return msg.Author.ID, name, &isBot
}

func interactionUser(i *discordgo.Interaction) (string, string) {
	if i.Member != nil && i.Member.User != nil {
		return i.Member.User.ID, i.Member.User.Username
	}
	if i.User != nil {
		return i.User.ID, i.User.Username
	}
	return "", ""
}

func nullEmpty(v string) any {
	if v == "" {
		return nil
	}
	return v
}

func nullableBool(v *bool) any {
	if v == nil {
		return nil
	}
	return boolInt(*v)
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func formatTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func formatTimePtr(t *time.Time) any {
	if t == nil {
		return nil
	}
	return formatTime(*t)
}

func parseDiscordTime(raw string) time.Time {
	if raw == "" {
		return time.Time{}
	}
	t, _ := time.Parse(time.RFC3339, raw)
	return t
}

func eventEmbedsJSON(payload any, eventType string, recordContent bool) (any, bool, error) {
	var message *discordgo.Message
	switch value := payload.(type) {
	case *discordgo.MessageCreate:
		message = value.Message
	case *discordgo.MessageUpdate:
		message = value.Message
	default:
		return nil, false, nil
	}
	return storedMessageEmbedsJSON(message, eventType, recordContent)
}

func storedMessageEmbedsJSON(message *discordgo.Message, eventType string, recordContent bool) (any, bool, error) {
	if message == nil {
		return nil, false, nil
	}
	if !recordContent {
		return nil, true, nil
	}
	if eventType == "message_update" && message.Embeds == nil {
		return nil, false, nil
	}
	embeds := message.Embeds
	if embeds == nil {
		embeds = []*discordgo.MessageEmbed{}
	}
	raw, err := json.Marshal(embeds)
	if err != nil {
		return nil, false, fmt.Errorf("encode message embeds: %w", err)
	}
	return string(raw), true, nil
}

func marshalPayload(payload any, recordContent bool) ([]byte, error) {
	data, err := json.Marshal(payload)
	if err != nil || recordContent {
		return data, err
	}
	var decoded any
	if err := json.Unmarshal(data, &decoded); err != nil {
		return data, nil
	}
	redactContent(decoded)
	return json.Marshal(decoded)
}

func redactContent(v any) {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			switch k {
			case "content":
				x[k] = nil
			case "embeds":
				x[k] = []any{}
			default:
				redactContent(val)
			}
		}
	case []any:
		for _, item := range x {
			redactContent(item)
		}
	}
}

type TimelineQueryOptions struct {
	GuildID        string
	TargetID       string
	Limit          int
	Offset         int
	Contains       string
	EventType      string
	IncludeContent bool
	SearchContent  bool
}

// QueryTimelineReadOnly opens a separate read-only connection and returns
// timeline rows scoped to one Discord channel/thread target.
func QueryTimelineReadOnly(dbPath string, opts TimelineQueryOptions) ([]TimelineEvent, error) {
	if strings.TrimSpace(opts.TargetID) == "" {
		return nil, errors.New("target_id is required")
	}
	if opts.Limit <= 0 || opts.Limit > 100 {
		opts.Limit = 50
	}
	if opts.Offset < 0 {
		opts.Offset = 0
	}
	db, err := sql.Open("sqlite", dbPath+"?mode=ro")
	if err != nil {
		return nil, fmt.Errorf("open audit db: %w", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	contentExpr := "''"
	discordDeleteSnippetExpr := "''"
	embedsExpr := "''"
	botContentExpr := "''"
	if opts.IncludeContent {
		contentExpr = "COALESCE(de.content, '')"
		discordDeleteSnippetExpr = "COALESCE(dm.content, '')"
		embedsExpr = "CASE WHEN de.event_type = 'message_delete' THEN COALESCE(dm.embeds_json, '') ELSE COALESCE(de.embeds_json, '') END"
		botContentExpr = "COALESCE(content, '')"
	}
	discordFilter := ""
	botFilter := ""
	var discordArgs []any
	var botArgs []any
	if strings.TrimSpace(opts.GuildID) != "" {
		discordFilter += " AND de.guild_id = ?"
		botFilter += " AND guild_id = ?"
		discordArgs = append(discordArgs, opts.GuildID)
		botArgs = append(botArgs, opts.GuildID)
	}
	if strings.TrimSpace(opts.EventType) != "" {
		discordFilter += " AND de.event_type = ?"
		botFilter += " AND event_type = ?"
		discordArgs = append(discordArgs, opts.EventType)
		botArgs = append(botArgs, opts.EventType)
	}
	if strings.TrimSpace(opts.Contains) != "" {
		needle := "%" + escapeLike(opts.Contains) + "%"
		discordFilter += ` AND (de.event_type LIKE ? ESCAPE '\' OR de.channel_id LIKE ? ESCAPE '\' OR de.thread_id LIKE ? ESCAPE '\' OR de.message_id LIKE ? ESCAPE '\' OR de.user_id LIKE ? ESCAPE '\' OR de.author_id LIKE ? ESCAPE '\' OR de.author_username LIKE ? ESCAPE '\' OR dm.author_id LIKE ? ESCAPE '\' OR dm.author_username LIKE ? ESCAPE '\' OR dm.webhook_id LIKE ? ESCAPE '\'`
		for range 10 {
			discordArgs = append(discordArgs, needle)
		}
		if opts.SearchContent {
			discordFilter += ` OR de.content LIKE ? ESCAPE '\' OR dm.content LIKE ? ESCAPE '\' OR de.embeds_json LIKE ? ESCAPE '\' OR dm.embeds_json LIKE ? ESCAPE '\'`
			discordArgs = append(discordArgs, needle, needle, needle, needle)
		}
		discordFilter += ")"
		botFilter += ` AND (event_type LIKE ? ESCAPE '\' OR channel_id LIKE ? ESCAPE '\' OR target_id LIKE ? ESCAPE '\' OR thread_id LIKE ? ESCAPE '\' OR message_id LIKE ? ESCAPE '\' OR user_id LIKE ? ESCAPE '\' OR username LIKE ? ESCAPE '\' OR command LIKE ? ESCAPE '\' OR status LIKE ? ESCAPE '\' OR error LIKE ? ESCAPE '\'`
		for range 10 {
			botArgs = append(botArgs, needle)
		}
		if opts.SearchContent {
			botFilter += ` OR content LIKE ? ESCAPE '\'`
			botArgs = append(botArgs, needle)
		}
		botFilter += ")"
	}
	args := []any{opts.TargetID, opts.TargetID, opts.TargetID}
	args = append(args, discordArgs...)
	args = append(args, opts.TargetID, opts.TargetID, opts.TargetID, opts.TargetID)
	args = append(args, botArgs...)
	args = append(args, opts.Limit, opts.Offset)

	rows, err := db.QueryContext(ctx, fmt.Sprintf(`SELECT kind, event_type, channel_id, target_id, thread_id, message_id, user_id, author_id, author_username, webhook_id, command, status, content, recorded_at,
	original_author_id, original_author_username, content_snippet, deletion_actor_id, deletion_actor_source, deletion_note, embeds_json, raw_json
FROM (
	SELECT 'discord' AS kind, de.event_type, COALESCE(de.channel_id, '') AS channel_id, COALESCE(de.channel_id, '') AS target_id, COALESCE(de.thread_id, '') AS thread_id, COALESCE(de.message_id, '') AS message_id, COALESCE(de.user_id, '') AS user_id,
		COALESCE(de.author_id, '') AS author_id, COALESCE(de.author_username, '') AS author_username, COALESCE(dm.webhook_id, '') AS webhook_id,
		'' AS command, '' AS status, %s AS content, de.recorded_at,
		CASE WHEN de.event_type = 'message_delete' THEN COALESCE(dm.author_id, '') ELSE '' END AS original_author_id,
		CASE WHEN de.event_type = 'message_delete' THEN COALESCE(dm.author_username, '') ELSE '' END AS original_author_username,
		CASE WHEN de.event_type = 'message_delete' THEN %s ELSE '' END AS content_snippet,
		'' AS deletion_actor_id,
		CASE WHEN de.event_type IN ('message_delete', 'message_delete_bulk') THEN 'discord_gateway_delete_event' ELSE '' END AS deletion_actor_source,
		CASE
			WHEN de.event_type = 'message_delete' THEN 'Discord gateway message_delete does not identify who deleted the message. user_id is the original message author when available, not the deleter. Correlate with Discord Guild Audit Log separately for moderator/bot deletions; self-deletes usually cannot be proven.'
			WHEN de.event_type = 'message_delete_bulk' THEN 'Discord gateway message_delete_bulk identifies deleted message IDs but not who deleted them. Correlate with Discord Guild Audit Log separately for moderator/bot deletions; self-deletes usually cannot be proven.'
			ELSE ''
		END AS deletion_note,
		%s AS embeds_json,
		COALESCE(de.raw_json, '') AS raw_json
	FROM discord_events de
	LEFT JOIN discord_messages dm ON de.message_id = dm.message_id
	WHERE (de.channel_id = ? OR de.thread_id = ? OR de.parent_channel_id = ?)%s
	UNION ALL
	SELECT 'bot' AS kind, event_type, COALESCE(channel_id, '') AS channel_id, COALESCE(target_id, '') AS target_id, COALESCE(thread_id, '') AS thread_id, COALESCE(message_id, '') AS message_id, COALESCE(user_id, '') AS user_id,
		'' AS author_id, '' AS author_username, '' AS webhook_id,
		COALESCE(command, '') AS command, COALESCE(status, '') AS status, %s AS content, recorded_at,
		'' AS original_author_id, '' AS original_author_username, '' AS content_snippet,
		'' AS deletion_actor_id, '' AS deletion_actor_source, '' AS deletion_note,
		'' AS embeds_json, '' AS raw_json
	FROM bot_audit_events
	WHERE (target_id = ? OR channel_id = ? OR thread_id = ? OR parent_channel_id = ?)%s
)
ORDER BY recorded_at DESC
LIMIT ? OFFSET ?`, contentExpr, discordDeleteSnippetExpr, embedsExpr, discordFilter, botContentExpr, botFilter), args...)
	if err != nil {
		return nil, fmt.Errorf("query: %w", err)
	}
	defer rows.Close()

	var out []TimelineEvent
	for rows.Next() {
		var e TimelineEvent
		if err := rows.Scan(&e.Kind, &e.Type, &e.ChannelID, &e.TargetID, &e.ThreadID, &e.MessageID, &e.UserID, &e.AuthorID, &e.AuthorUsername, &e.WebhookID, &e.Command, &e.Status, &e.Content, &e.RecordedAt, &e.OriginalAuthorID, &e.OriginalAuthorUsername, &e.ContentSnippet, &e.DeletionActorID, &e.DeletionActorSource, &e.DeletionNote, &e.embedsJSON, &e.rawJSON); err != nil {
			return nil, err
		}
		normalizeTimelineEvent(&e)
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func escapeLike(s string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		if r == '%' || r == '_' || r == '\\' {
			b.WriteRune('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

func normalizeTimelineEvent(e *TimelineEvent) {
	if e == nil {
		return
	}
	e.ContentSnippet = compactSnippet(e.ContentSnippet, 240)
	if strings.TrimSpace(e.embedsJSON) != "" {
		_ = json.Unmarshal([]byte(e.embedsJSON), &e.Embeds)
	}
	if e.Type == "message_delete_bulk" {
		e.DeletedMessageIDs = deletedMessageIDsFromRaw(e.rawJSON)
		e.DeletedMessageCount = len(e.DeletedMessageIDs)
	}
}

func deletedMessageIDsFromRaw(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var payload struct {
		IDs []string `json:"ids"`
	}
	if err := json.Unmarshal([]byte(raw), &payload); err != nil || len(payload.IDs) == 0 {
		return nil
	}
	out := make([]string, 0, len(payload.IDs))
	for _, id := range payload.IDs {
		if id = strings.TrimSpace(id); id != "" {
			out = append(out, id)
		}
	}
	return out
}

func compactSnippet(s string, maxRunes int) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	if s == "" || maxRunes <= 0 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes <= 1 {
		return string(runes[:maxRunes])
	}
	return string(runes[:maxRunes-1]) + "…"
}

// AuditDBPath returns the expected audit database file path for a given data directory.
func AuditDBPath(dataDir string) string {
	return filepath.Join(dataDir, "audit", "discord.sqlite")
}

// SchemaDescription returns a human-readable description of the scoped audit timeline
// for use in MCP tool descriptions.
func SchemaDescription() string {
	return `Returns scoped audit timeline rows only. Available fields: kind, type, channel_id, target_id, thread_id, message_id, user_id, author_id, author_username, webhook_id, command, status, recorded_at, embeds, original_author_id, original_author_username, content_snippet, deletion_actor_id, deletion_actor_source, deletion_note, deleted_message_count, deleted_message_ids. Message content, embed descriptions and fields, and content_snippet are omitted unless include_content is true and content retention is enabled. For message_delete rows, user_id/original_author_id identify the original author when known, not the deleter; Discord gateway delete events do not identify the deletion actor. For message_delete_bulk rows, deleted_message_ids lists the deleted IDs but still does not identify the deleter. Supported filters: target_id, limit, contains, event_type, include_content. The tool cannot query raw tables or raw_json.`
}
