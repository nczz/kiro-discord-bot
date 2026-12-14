package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
)

type discordReadAuthor struct {
	ID         string `json:"id"`
	Username   string `json:"username"`
	GlobalName string `json:"global_name,omitempty"`
	Bot        bool   `json:"bot"`
}

type discordReadMessage struct {
	ID              string                         `json:"id"`
	ChannelID       string                         `json:"channel_id"`
	GuildID         string                         `json:"guild_id,omitempty"`
	Author          *discordReadAuthor             `json:"author,omitempty"`
	Timestamp       string                         `json:"timestamp"`
	EditedTimestamp string                         `json:"edited_timestamp,omitempty"`
	Content         string                         `json:"content"`
	WebhookID       string                         `json:"webhook_id,omitempty"`
	Attachments     []*discordgo.MessageAttachment `json:"attachments"`
	Embeds          []*discordgo.MessageEmbed      `json:"embeds"`
}

type discordMessagePage struct {
	ChannelID  string               `json:"channel_id"`
	Before     string               `json:"before"`
	NextBefore string               `json:"next_before"`
	Messages   []discordReadMessage `json:"messages"`
}

type discordMessageSearchPage struct {
	ChannelID  string               `json:"channel_id"`
	Query      string               `json:"query"`
	Before     string               `json:"before"`
	NextBefore string               `json:"next_before"`
	Messages   []discordReadMessage `json:"messages"`
}

func discordReadMessagesJSON(channelID, before string, limit int) (string, error) {
	messages, err := dg.ChannelMessages(channelID, limit, before, "", "")
	if err != nil {
		return "", fmt.Errorf("read channel messages: %w", err)
	}
	return marshalDiscordJSON(discordMessagePage{
		ChannelID:  channelID,
		Before:     before,
		NextBefore: discordMessagesNextBefore(messages, limit),
		Messages:   discordMessageRecords(messages, ""),
	})
}

func discordSearchMessagesJSON(channelID, query, before string, limit int) (string, error) {
	messages, err := dg.ChannelMessages(channelID, limit, before, "", "")
	if err != nil {
		return "", fmt.Errorf("search channel messages: %w", err)
	}
	return marshalDiscordJSON(discordMessageSearchPage{
		ChannelID:  channelID,
		Query:      query,
		Before:     before,
		NextBefore: discordMessagesNextBefore(messages, limit),
		Messages:   discordMessageRecords(messages, query),
	})
}

func discordGetMessageJSON(channelID, messageID string) (string, error) {
	message, err := dg.ChannelMessage(channelID, messageID)
	if err != nil {
		return "", fmt.Errorf("get channel message: %w", err)
	}
	return marshalDiscordJSON(newDiscordReadMessage(message))
}

func discordMessageRecords(messages []*discordgo.Message, query string) []discordReadMessage {
	query = strings.ToLower(strings.TrimSpace(query))
	records := make([]discordReadMessage, 0, len(messages))
	for i := len(messages) - 1; i >= 0; i-- {
		message := messages[i]
		if message == nil || query != "" && !discordMessageContains(message, query) {
			continue
		}
		records = append(records, newDiscordReadMessage(message))
	}
	return records
}

func discordMessagesNextBefore(messages []*discordgo.Message, limit int) string {
	if len(messages) != limit {
		return ""
	}
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i] != nil && strings.TrimSpace(messages[i].ID) != "" {
			return messages[i].ID
		}
	}
	return ""
}

func discordMessageContains(message *discordgo.Message, query string) bool {
	if containsDiscordText(query, message.Content) {
		return true
	}
	if message.Author != nil && (containsDiscordText(query, message.Author.Username) || containsDiscordText(query, message.Author.GlobalName)) {
		return true
	}
	for _, embed := range message.Embeds {
		if embed == nil {
			continue
		}
		if containsDiscordText(query, embed.Title) || containsDiscordText(query, embed.Description) || containsDiscordText(query, embed.URL) {
			return true
		}
		if embed.Author != nil && (containsDiscordText(query, embed.Author.Name) || containsDiscordText(query, embed.Author.URL)) {
			return true
		}
		if embed.Footer != nil && containsDiscordText(query, embed.Footer.Text) {
			return true
		}
		for _, field := range embed.Fields {
			if field != nil && (containsDiscordText(query, field.Name) || containsDiscordText(query, field.Value)) {
				return true
			}
		}
	}
	return false
}

func containsDiscordText(query, value string) bool {
	return strings.Contains(strings.ToLower(value), query)
}

func newDiscordReadMessage(message *discordgo.Message) discordReadMessage {
	if message == nil {
		return discordReadMessage{}
	}
	attachments := message.Attachments
	if attachments == nil {
		attachments = []*discordgo.MessageAttachment{}
	}
	embeds := message.Embeds
	if embeds == nil {
		embeds = []*discordgo.MessageEmbed{}
	}
	view := discordReadMessage{
		ID:          message.ID,
		ChannelID:   message.ChannelID,
		GuildID:     message.GuildID,
		Timestamp:   time.Time(message.Timestamp).Format(time.RFC3339Nano),
		Content:     message.Content,
		WebhookID:   message.WebhookID,
		Attachments: attachments,
		Embeds:      embeds,
	}
	if message.Author != nil {
		view.Author = &discordReadAuthor{
			ID:         message.Author.ID,
			Username:   message.Author.Username,
			GlobalName: message.Author.GlobalName,
			Bot:        message.Author.Bot,
		}
	}
	if message.EditedTimestamp != nil {
		view.EditedTimestamp = message.EditedTimestamp.Format(time.RFC3339Nano)
	}
	return view
}
