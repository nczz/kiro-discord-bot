package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/bwmarrin/discordgo"
)

func TestDiscordReadMessagesJSONReturnsPageWithWebhookEmbedDetails(t *testing.T) {
	session, err := discordgo.New("Bot test")
	if err != nil {
		t.Fatalf("new Discord session: %v", err)
	}
	session.Client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path != "/api/v9/channels/channel-1/messages" || req.URL.Query().Get("limit") != "2" || req.URL.Query().Get("before") != "cursor-1" {
			t.Fatalf("unexpected request: %s?%s", req.URL.Path, req.URL.RawQuery)
		}
		return discordMessageResponse(http.StatusOK, `[
			{"id":"newest","channel_id":"channel-1","guild_id":"guild-1","timestamp":"2026-12-14T12:38:00Z","content":"plain","author":{"id":"user-1","username":"Alice"}},
			{"id":"oldest","channel_id":"channel-1","guild_id":"guild-1","timestamp":"2026-12-14T12:37:00Z","content":"","webhook_id":"webhook-1","author":{"id":"webhook-author","username":"Captain Hook","bot":true},"embeds":[{"title":"Report title","description":"Report description","url":"https://example.invalid/report","author":{"name":"Reporter","url":"https://example.invalid/reporter"},"footer":{"text":"Report footer"},"fields":[{"name":"Page","value":"Example Pharmacy","inline":true},{"name":"Contact","value":"reporter@example.invalid"}]}]}
		]`), nil
	})}
	oldDG := dg
	dg = session
	defer func() { dg = oldDG }()

	raw, err := discordReadMessagesJSON("channel-1", "cursor-1", 2)
	if err != nil {
		t.Fatalf("discordReadMessagesJSON: %v", err)
	}
	var got discordMessagePage
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("decode message page: %v\n%s", err, raw)
	}
	if got.ChannelID != "channel-1" || got.Before != "cursor-1" || got.NextBefore != "oldest" {
		t.Fatalf("page cursors = %#v", got)
	}
	if len(got.Messages) != 2 || got.Messages[0].ID != "oldest" || got.Messages[1].ID != "newest" {
		t.Fatalf("message order = %#v", got.Messages)
	}
	embed := got.Messages[0].Embeds[0]
	if embed.Description != "Report description" || len(embed.Fields) != 2 || embed.Fields[0].Value != "Example Pharmacy" || embed.Fields[1].Value != "reporter@example.invalid" {
		t.Fatalf("embed details = %#v", embed)
	}
}

func TestDiscordGetMessageJSONIncludesEmptyCollections(t *testing.T) {
	session, err := discordgo.New("Bot test")
	if err != nil {
		t.Fatalf("new Discord session: %v", err)
	}
	session.Client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path != "/api/v9/channels/channel-1/messages/message-1" {
			t.Fatalf("unexpected request path: %s", req.URL.Path)
		}
		return discordMessageResponse(http.StatusOK, `{"id":"message-1","channel_id":"channel-1","timestamp":"2026-12-14T12:37:00Z","content":"","author":{"id":"user-1","username":"Alice"}}`), nil
	})}
	oldDG := dg
	dg = session
	defer func() { dg = oldDG }()

	raw, err := discordGetMessageJSON("channel-1", "message-1")
	if err != nil {
		t.Fatalf("discordGetMessageJSON: %v", err)
	}
	var got discordReadMessage
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("decode message: %v\n%s", err, raw)
	}
	if got.ID != "message-1" || got.Attachments == nil || got.Embeds == nil || len(got.Attachments) != 0 || len(got.Embeds) != 0 {
		t.Fatalf("message collections = %#v", got)
	}
}

func TestDiscordSearchMessagesJSONMatchesEmbedFieldsAndPaginatesScan(t *testing.T) {
	session, err := discordgo.New("Bot test")
	if err != nil {
		t.Fatalf("new Discord session: %v", err)
	}
	session.Client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Query().Get("before") != "cursor-2" || req.URL.Query().Get("limit") != "2" {
			t.Fatalf("unexpected pagination query: %s", req.URL.RawQuery)
		}
		return discordMessageResponse(http.StatusOK, `[
			{"id":"newest","channel_id":"channel-1","timestamp":"2026-12-14T12:38:00Z","content":"unrelated","author":{"id":"user-1","username":"Alice"}},
			{"id":"oldest","channel_id":"channel-1","timestamp":"2026-12-14T12:37:00Z","content":"","author":{"id":"webhook-author","username":"Captain Hook","bot":true},"embeds":[{"fields":[{"name":"Contact","value":"reporter@example.invalid"}]}]}
		]`), nil
	})}
	oldDG := dg
	dg = session
	defer func() { dg = oldDG }()

	raw, err := discordSearchMessagesJSON("channel-1", "REPORTER@example.invalid", "cursor-2", 2)
	if err != nil {
		t.Fatalf("discordSearchMessagesJSON: %v", err)
	}
	var got discordMessageSearchPage
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("decode search page: %v\n%s", err, raw)
	}
	if got.NextBefore != "oldest" || len(got.Messages) != 1 || got.Messages[0].ID != "oldest" {
		t.Fatalf("search page = %#v", got)
	}
}

func discordMessageResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}
