package channel

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/nczz/kiro-discord-bot/a2a"
	"github.com/nczz/kiro-discord-bot/acp"
	"github.com/nczz/kiro-discord-bot/audit"
	"github.com/nczz/kiro-discord-bot/internal/discordmention"
	L "github.com/nczz/kiro-discord-bot/locale"
)

func TestSplitMessage_Short(t *testing.T) {
	msg := "hello world"
	parts := splitMessage(msg, 100)
	if len(parts) != 1 || parts[0] != msg {
		t.Fatalf("expected 1 part %q, got %v", msg, parts)
	}
}

func TestSplitMessage_ParagraphBoundary(t *testing.T) {
	// Build message with two paragraphs, total > limit
	p1 := strings.Repeat("a", 50)
	p2 := strings.Repeat("b", 50)
	msg := p1 + "\n\n" + p2
	parts := splitMessage(msg, 80)
	if len(parts) != 2 {
		t.Fatalf("expected 2 parts, got %d: %v", len(parts), parts)
	}
	if parts[0] != p1 {
		t.Errorf("part[0] = %q, want %q", parts[0], p1)
	}
}

func TestSplitMessage_DemotesHeadings(t *testing.T) {
	msg := "# Title\n\nbody"
	parts := splitMessage(msg, 100)
	if len(parts) != 1 || strings.Contains(parts[0], "# Title") || !strings.Contains(parts[0], "**Title**") {
		t.Fatalf("parts = %#v, want heading demoted", parts)
	}
}

func TestSplitMessage_CodeBlockClosure(t *testing.T) {
	// Code block that spans the split point
	code := "```go\n" + strings.Repeat("x\n", 100) + "```"
	parts := splitMessage(code, 200)
	if len(parts) < 2 {
		t.Fatalf("expected multiple parts, got %d", len(parts))
	}
	// First part should end with ```
	if !strings.HasSuffix(parts[0], "```") {
		t.Errorf("first part should end with ```, got: ...%q", parts[0][len(parts[0])-20:])
	}
	// Second part should start with ```go
	if !strings.HasPrefix(parts[1], "```go\n") {
		t.Errorf("second part should start with ```go, got: %q...", parts[1][:20])
	}
}

func TestSplitMessage_NoCodeBlock(t *testing.T) {
	// Plain text split should not add ```
	msg := strings.Repeat("hello world\n", 200)
	parts := splitMessage(msg, 200)
	for i, p := range parts {
		if strings.Contains(p, "```") {
			t.Errorf("part[%d] should not contain ```: %q", i, p[:50])
		}
	}
}

func TestPromptVisibleBodySkipsDiscordMetadataBlocks(t *testing.T) {
	prompt := `[Discord bot environment] Your responses are automatically forwarded.
[Discord context] channel_id=1 guild_id=2 user=mxp

[Discord bot peers for current target]
- BuildBot id=111111111111111111 mention_ref=[[discord:user:111111111111111111]]
- ReviewBot id=333333333333333333 mention_ref=[[discord:user:333333333333333333]]
[Discord bot peer notification rules]
- Use A2A tools for cross-runtime delegation.

請幫我 review 這段內容`

	if got := promptVisibleBody(prompt); got != "請幫我 review 這段內容" {
		t.Fatalf("promptVisibleBody() = %q", got)
	}
	if got := promptSummary(prompt, 80); got != "請幫我 review 這段內容" {
		t.Fatalf("promptSummary() = %q", got)
	}
}

func TestCompactToolStartMessageHidesLongExecuteCommand(t *testing.T) {
	evt := acp.ToolCallEvent{
		Kind:  "execute",
		Title: `Running: ssh n200 "docker exec sync_epb-postgres-1 psql -U epb -d epb -c 'select * from very_large_table'"`,
	}
	got := CompactToolStartMessage("▶️", evt)
	if got != `▶️ Running: ssh n200 "docker exec sync\_epb-postgres-1 psql -U...` {
		t.Fatalf("CompactToolStartMessage() = %q", got)
	}
	if strings.Contains(got, "very_large_table") {
		t.Fatalf("compact execute message leaked long command tail: %q", got)
	}
}

func TestCompactToolStartMessageDerivesGenericExecuteTitleFromRawInput(t *testing.T) {
	evt := acp.ToolCallEvent{
		Kind:  "execute",
		Title: "Running tool",
		RawInput: map[string]interface{}{
			"command": "go",
			"args":    []interface{}{"test", "./..."},
		},
	}
	got := CompactToolStartMessage("▶️", evt)
	want := "▶️ Running: go test ./..."
	if got != want {
		t.Fatalf("CompactToolStartMessage() = %q, want %q", got, want)
	}
}

func TestToolDisplayTitleDoesNotDumpArbitraryRawInput(t *testing.T) {
	evt := acp.ToolCallEvent{
		Kind:  "execute",
		Title: "Running tool",
		RawInput: map[string]interface{}{
			"payload": map[string]interface{}{"secret": "value"},
		},
	}
	got := toolDisplayTitle(evt)
	if got != "Running tool" {
		t.Fatalf("toolDisplayTitle() = %q, want generic title preserved", got)
	}
}

func TestCompactToolStartMessageTruncatesLongNonExecuteTitle(t *testing.T) {
	evt := acp.ToolCallEvent{
		Kind:  "read",
		Title: strings.Repeat("a", 120),
	}
	got := CompactToolStartMessage("📖", evt)
	if len(got) > len("📖 ")+80 {
		t.Fatalf("compact message too long: len=%d msg=%q", len(got), got)
	}
	if !strings.HasSuffix(got, "...") {
		t.Fatalf("expected truncated message, got %q", got)
	}
}

func TestCompactToolStartMessageEscapesDiscordMarkdown(t *testing.T) {
	evt := acp.ToolCallEvent{
		Kind:  "read",
		Title: "# Heading **bold** > quote",
	}
	got := CompactToolStartMessage("📖", evt)
	want := "📖 \\# Heading \\*\\*bold\\*\\* \\> quote"
	if got != want {
		t.Fatalf("CompactToolStartMessage() = %q, want %q", got, want)
	}
}

func TestEscapeDiscordMarkdown(t *testing.T) {
	got := EscapeDiscordMarkdown("# H\n**bold** _em_ `code` > quote")
	want := "\\# H\n\\*\\*bold\\*\\* \\_em\\_ \\`code\\` \\> quote"
	if got != want {
		t.Fatalf("EscapeDiscordMarkdown() = %q, want %q", got, want)
	}
}

func TestBuildPromptContentEncodesImageData(t *testing.T) {
	dir := t.TempDir()
	imagePath := filepath.Join(dir, "sample.png")
	imageBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 1, 2, 3}
	if err := os.WriteFile(imagePath, imageBytes, 0644); err != nil {
		t.Fatalf("write image: %v", err)
	}

	content := buildPromptContent("hello", []string{imagePath}, true)
	if len(content) != 2 {
		t.Fatalf("content len = %d, want 2", len(content))
	}
	if content[0].Type != "text" || content[0].Text != "hello" {
		t.Fatalf("text block = %+v", content[0])
	}
	img := content[1]
	if img.Type != "image" {
		t.Fatalf("image block type = %q", img.Type)
	}
	if img.MimeType != "image/png" {
		t.Fatalf("mime type = %q, want image/png", img.MimeType)
	}
	if img.Data != base64.StdEncoding.EncodeToString(imageBytes) {
		t.Fatal("image data was not base64 encoded from file bytes")
	}
}

func TestBuildPromptContentSkipsImagesWhenUnsupported(t *testing.T) {
	content := buildPromptContent("hello", []string{"/tmp/sample.png"}, false)
	if len(content) != 1 {
		t.Fatalf("content len = %d, want text-only", len(content))
	}
	if content[0].Type != "text" || content[0].Text != "hello" {
		t.Fatalf("text block = %+v", content[0])
	}
}

func TestBuildPromptContentSkipsACPImagesOverCountLimit(t *testing.T) {
	dir := t.TempDir()
	var paths []string
	for i := 0; i < maxACPImagePromptFiles+1; i++ {
		path := filepath.Join(dir, fmt.Sprintf("sample-%d.png", i))
		if err := os.WriteFile(path, []byte{0x89, 'P', 'N', 'G', byte(i)}, 0644); err != nil {
			t.Fatalf("write image: %v", err)
		}
		paths = append(paths, path)
	}
	content := buildPromptContent("hello", paths, true)
	if len(content) != 1 {
		t.Fatalf("content len = %d, want text-only when image count exceeds limit", len(content))
	}
}

func TestBuildPromptContentSkipsACPImagesOverByteLimit(t *testing.T) {
	dir := t.TempDir()
	imagePath := filepath.Join(dir, "large.png")
	if err := os.WriteFile(imagePath, make([]byte, maxACPImagePromptBytes+1), 0644); err != nil {
		t.Fatalf("write image: %v", err)
	}
	content := buildPromptContent("hello", []string{imagePath}, true)
	if len(content) != 1 {
		t.Fatalf("content len = %d, want text-only when image bytes exceed limit", len(content))
	}
}

type fakeWorkerAgent struct {
	mu                sync.Mutex
	cancelCalls       int
	interruptCalls    int
	stopCalls         int
	abortCalls        int
	callbacks         acp.AsyncCallbacks
	metrics           acp.TurnMetrics
	askResponse       string
	askErr            error
	askWaitForContext bool
	stopReason        string
	currentModel      string
	contextUsage      float64
	sessionReuse      string
	askPrompts        []string
	asyncContent      []acp.PromptContent
}

type recordingAuditSink struct {
	mu     sync.Mutex
	events []audit.BotEvent
}

func (s *recordingAuditSink) RecordBotEvent(evt audit.BotEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, evt)
}

func (s *recordingAuditSink) Snapshot() []audit.BotEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]audit.BotEvent(nil), s.events...)
}

func (f *fakeWorkerAgent) Ask(ctx context.Context, prompt string, _ func(string)) (string, error) {
	f.mu.Lock()
	f.askPrompts = append(f.askPrompts, prompt)
	waitForContext := f.askWaitForContext
	f.mu.Unlock()
	if waitForContext {
		<-ctx.Done()
		return "", ctx.Err()
	}
	return f.askResponse, f.askErr
}

func (f *fakeWorkerAgent) Compact(ctx context.Context, onChunk func(string)) (string, error) {
	return f.Ask(ctx, "/compact", onChunk)
}

func (f *fakeWorkerAgent) AskAsync(string, acp.AsyncCallbacks) {}

func (f *fakeWorkerAgent) AskAsyncMulti(content []acp.PromptContent, cb acp.AsyncCallbacks) {
	f.mu.Lock()
	f.asyncContent = append([]acp.PromptContent(nil), content...)
	f.callbacks = cb
	f.mu.Unlock()
}

func (f *fakeWorkerAgent) SupportsImagePrompt() bool { return false }

func (f *fakeWorkerAgent) CancelPrompt() {
	f.mu.Lock()
	f.cancelCalls++
	f.mu.Unlock()
}

func (f *fakeWorkerAgent) Interrupt() error {
	f.mu.Lock()
	f.interruptCalls++
	f.mu.Unlock()
	return nil
}

func (f *fakeWorkerAgent) Stop() {
	f.mu.Lock()
	f.stopCalls++
	f.mu.Unlock()
}

func (f *fakeWorkerAgent) Abort() {
	f.mu.Lock()
	f.abortCalls++
	f.mu.Unlock()
}

func (f *fakeWorkerAgent) ContextUsage() float64 { return f.contextUsage }

func (f *fakeWorkerAgent) TurnMetrics() acp.TurnMetrics { return f.metrics }

func (f *fakeWorkerAgent) CurrentModelID() string { return f.currentModel }

func (f *fakeWorkerAgent) SessionReuseMethod() string { return f.sessionReuse }

func (f *fakeWorkerAgent) StopReason() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stopReason
}

func (f *fakeWorkerAgent) RecentStderr() string { return "" }

func (f *fakeWorkerAgent) CancelCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cancelCalls
}

func (f *fakeWorkerAgent) InterruptCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.interruptCalls
}

func (f *fakeWorkerAgent) StopCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stopCalls
}

func (f *fakeWorkerAgent) AbortCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.abortCalls
}

func (f *fakeWorkerAgent) Callbacks() acp.AsyncCallbacks {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.callbacks
}

type recordingRoundTripper struct {
	mu       sync.Mutex
	requests []string
	bodies   []string
}

func (rt *recordingRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	body := ""
	if req.Body != nil {
		b, _ := io.ReadAll(req.Body)
		body = string(b)
	}
	rt.mu.Lock()
	rt.requests = append(rt.requests, req.Method+" "+req.URL.Path)
	rt.bodies = append(rt.bodies, body)
	rt.mu.Unlock()

	status := http.StatusNoContent
	respBody := ""
	if req.Method == http.MethodPost && strings.Contains(req.URL.Path, "/threads") {
		status = http.StatusOK
		respBody = `{"id":"thread-1","channel_id":"thread-1","parent_id":"ch1","name":"thread","type":11}`
	}
	if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/messages") {
		status = http.StatusOK
		respBody = `{"id":"reply-1","channel_id":"ch1","content":"ok"}`
	}
	if req.Method == http.MethodPatch && strings.Contains(req.URL.Path, "/messages/") {
		status = http.StatusOK
		respBody = `{"id":"reply-1","channel_id":"ch1","content":"ok"}`
	}
	return &http.Response{
		StatusCode: status,
		Status:     http.StatusText(status),
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(respBody)),
		Request:    req,
	}, nil
}

func (rt *recordingRoundTripper) Snapshot() ([]string, []string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	reqs := append([]string(nil), rt.requests...)
	bodies := append([]string(nil), rt.bodies...)
	return reqs, bodies
}

type lateReactionRoundTripper struct {
	mu              sync.Mutex
	reactions       map[string]bool
	delayedEmoji    string
	releaseOnDelete bool
	started         chan struct{}
	release         chan struct{}
	startedOnce     sync.Once
	releaseOnce     sync.Once
}

func newLateReactionRoundTripper(delayedEmoji string, releaseOnDelete bool) *lateReactionRoundTripper {
	return &lateReactionRoundTripper{
		reactions:       map[string]bool{"⏳": true},
		delayedEmoji:    delayedEmoji,
		releaseOnDelete: releaseOnDelete,
		started:         make(chan struct{}),
		release:         make(chan struct{}),
	}
}

func (rt *lateReactionRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	emoji := reactionEmojiFromRequest(req)
	if emoji != "" {
		switch req.Method {
		case http.MethodPut:
			if emoji == rt.delayedEmoji {
				rt.startedOnce.Do(func() { close(rt.started) })
				select {
				case <-rt.release:
				case <-time.After(200 * time.Millisecond):
				}
			}
			rt.mu.Lock()
			rt.reactions[emoji] = true
			rt.mu.Unlock()
			if !rt.releaseOnDelete && emoji == "✅" {
				rt.releaseOnce.Do(func() { close(rt.release) })
			}
		case http.MethodDelete:
			rt.mu.Lock()
			delete(rt.reactions, emoji)
			rt.mu.Unlock()
			if rt.releaseOnDelete && emoji == rt.delayedEmoji {
				rt.releaseOnce.Do(func() { close(rt.release) })
			}
		}
		return discordTestResponse(req, http.StatusNoContent, ""), nil
	}

	if req.Method == http.MethodPost && strings.Contains(req.URL.Path, "/threads") {
		return discordTestResponse(req, http.StatusOK, `{"id":"thread-1","channel_id":"thread-1","parent_id":"ch1","name":"thread","type":11}`), nil
	}
	if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/messages") {
		return discordTestResponse(req, http.StatusOK, `{"id":"reply-1","channel_id":"ch1","content":"ok"}`), nil
	}
	if req.Method == http.MethodPatch && strings.Contains(req.URL.Path, "/messages/") {
		return discordTestResponse(req, http.StatusOK, `{"id":"reply-1","channel_id":"ch1","content":"ok"}`), nil
	}
	return discordTestResponse(req, http.StatusNoContent, ""), nil
}

func (rt *lateReactionRoundTripper) Reactions() map[string]bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	result := make(map[string]bool, len(rt.reactions))
	for emoji, present := range rt.reactions {
		result[emoji] = present
	}
	return result
}

func reactionEmojiFromRequest(req *http.Request) string {
	const marker = "/reactions/"
	path := req.URL.EscapedPath()
	start := strings.Index(path, marker)
	if start < 0 {
		return ""
	}
	rest := path[start+len(marker):]
	end := strings.IndexByte(rest, '/')
	if end < 0 {
		return ""
	}
	emoji, err := url.PathUnescape(rest[:end])
	if err != nil {
		return ""
	}
	return emoji
}

func discordTestResponse(req *http.Request, status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     http.StatusText(status),
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}
}

type failingRoundTripper struct{}

func (rt failingRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusInternalServerError,
		Status:     http.StatusText(http.StatusInternalServerError),
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(`{"message":"forced failure"}`)),
		Request:    req,
	}, nil
}

type patchFailRoundTripper struct {
	recordingRoundTripper
}

func (rt *patchFailRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodPatch {
		return rt.recordingRoundTripper.RoundTrip(req)
	}
	_, _ = rt.recordingRoundTripper.RoundTrip(req)
	return &http.Response{
		StatusCode: http.StatusInternalServerError,
		Status:     http.StatusText(http.StatusInternalServerError),
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(`{"message":"forced patch failure"}`)),
		Request:    req,
	}, nil
}

func testDiscordSession(rt http.RoundTripper) *discordgo.Session {
	ds, _ := discordgo.New("Bot test")
	ds.Client = &http.Client{Transport: rt}
	return ds
}

func TestSendLongThreadReportsDeliveryResult(t *testing.T) {
	sentCount, err := SendLongThread(testDiscordSession(&recordingRoundTripper{}), "thread-1", "hello")
	if err != nil {
		t.Fatalf("SendLongThread success err = %v", err)
	}
	if sentCount != 1 {
		t.Fatalf("sent count = %d, want 1", sentCount)
	}

	sentCount, err = SendLongThread(testDiscordSession(failingRoundTripper{}), "thread-1", "hello")
	if err == nil {
		t.Fatal("SendLongThread failure err = nil, want error")
	}
	if sentCount != 0 {
		t.Fatalf("sent count = %d, want 0 on failure", sentCount)
	}
}

func TestSendLongReplyReportsDeliveryError(t *testing.T) {
	err := SendLongReply(testDiscordSession(&recordingRoundTripper{}), "ch1", "m1", "hello")
	if err != nil {
		t.Fatalf("SendLongReply success err = %v", err)
	}

	err = SendLongReply(testDiscordSession(failingRoundTripper{}), "ch1", "m1", "hello")
	if err == nil {
		t.Fatal("SendLongReply failure err = nil, want error")
	}
}

func TestTrackedAgentRepliesReportDeliveredMessageIDs(t *testing.T) {
	var got []string
	record := func(targetID, messageID string) {
		got = append(got, targetID+":"+messageID)
	}
	ds := testDiscordSession(&recordingRoundTripper{})
	if _, err := sendLongThreadWithMentionsTracked(ds, "thread-1", "hello", nil, record); err != nil {
		t.Fatal(err)
	}
	if err := sendLongReplyWithMentionsTracked(ds, "channel-1", "source-1", "hello", nil, record); err != nil {
		t.Fatal(err)
	}
	want := []string{"thread-1:reply-1", "channel-1:reply-1"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("tracked replies = %v, want %v", got, want)
	}
}

func TestTrackedAgentReplyDoesNotRecordFailedDelivery(t *testing.T) {
	called := false
	record := func(string, string) { called = true }
	if err := sendLongReplyWithMentionsTracked(testDiscordSession(failingRoundTripper{}), "channel-1", "source-1", "hello", nil, record); err == nil {
		t.Fatal("expected delivery failure")
	}
	if called {
		t.Fatal("failed delivery recorded a reply anchor")
	}
}

func TestSendLongThreadWithMentionsAllowsOnlyVerifiedPlaceholders(t *testing.T) {
	rt := &recordingRoundTripper{}
	_, err := SendLongThreadWithMentions(testDiscordSession(rt), "thread-1", "hello [[discord:user:123]] raw <@456>", []discordmention.Ref{
		discordmention.UserRef("123", "Chun"),
	})
	if err != nil {
		t.Fatalf("SendLongThreadWithMentions err = %v", err)
	}
	_, bodies := rt.Snapshot()
	if len(bodies) != 1 {
		t.Fatalf("bodies = %d, want 1: %v", len(bodies), bodies)
	}
	var payload struct {
		Content         string `json:"content"`
		AllowedMentions struct {
			Users []string `json:"users"`
		} `json:"allowed_mentions"`
	}
	if err := json.Unmarshal([]byte(bodies[0]), &payload); err != nil {
		t.Fatalf("payload json: %v\n%s", err, bodies[0])
	}
	if !strings.Contains(payload.Content, "<@123>") {
		t.Fatalf("content missing rendered placeholder: %q", payload.Content)
	}
	if strings.Contains(payload.Content, "<@456>") {
		t.Fatalf("raw mention was not escaped: %q", payload.Content)
	}
	if len(payload.AllowedMentions.Users) != 1 || payload.AllowedMentions.Users[0] != "123" {
		t.Fatalf("allowed mentions = %+v, want only 123", payload.AllowedMentions.Users)
	}
}

func TestSendLongThreadWithMentionsDoesNotAllowRawMentionForSameUser(t *testing.T) {
	rt := &recordingRoundTripper{}
	_, err := SendLongThreadWithMentions(testDiscordSession(rt), "thread-1", "raw <@123>", []discordmention.Ref{
		discordmention.UserRef("123", "Chun"),
	})
	if err != nil {
		t.Fatalf("SendLongThreadWithMentions err = %v", err)
	}
	_, bodies := rt.Snapshot()
	var payload struct {
		Content         string `json:"content"`
		AllowedMentions struct {
			Users []string `json:"users"`
		} `json:"allowed_mentions"`
	}
	if err := json.Unmarshal([]byte(bodies[0]), &payload); err != nil {
		t.Fatalf("payload json: %v\n%s", err, bodies[0])
	}
	if strings.Contains(payload.Content, "<@123>") {
		t.Fatalf("raw mention should not remain active: %q", payload.Content)
	}
	if len(payload.AllowedMentions.Users) != 0 {
		t.Fatalf("allowed mentions = %+v, want none", payload.AllowedMentions.Users)
	}
}

func TestSendLongThreadWithMentionsRendersBeforeSplitting(t *testing.T) {
	rt := &recordingRoundTripper{}
	content := strings.Repeat("a", 1975) + " [[discord:user:123]] tail"
	_, err := SendLongThreadWithMentions(testDiscordSession(rt), "thread-1", content, []discordmention.Ref{
		discordmention.UserRef("123", "Chun"),
	})
	if err != nil {
		t.Fatalf("SendLongThreadWithMentions err = %v", err)
	}
	_, bodies := rt.Snapshot()
	if len(bodies) < 2 {
		t.Fatalf("expected split messages, got %d: %v", len(bodies), bodies)
	}
	mentionsSeen := 0
	for i, body := range bodies {
		var payload struct {
			Content         string `json:"content"`
			AllowedMentions struct {
				Users []string `json:"users"`
			} `json:"allowed_mentions"`
		}
		if err := json.Unmarshal([]byte(body), &payload); err != nil {
			t.Fatalf("payload %d json: %v\n%s", i, err, body)
		}
		if strings.Contains(payload.Content, "[[discord:user:123]]") {
			t.Fatalf("placeholder leaked in payload %d: %q", i, payload.Content)
		}
		if strings.Contains(payload.Content, "<@123>") {
			mentionsSeen++
			if len(payload.AllowedMentions.Users) != 1 || payload.AllowedMentions.Users[0] != "123" {
				t.Fatalf("payload %d allowed mentions = %+v, want 123", i, payload.AllowedMentions.Users)
			}
		} else if len(payload.AllowedMentions.Users) != 0 {
			t.Fatalf("payload %d allowed mentions = %+v, want none", i, payload.AllowedMentions.Users)
		}
	}
	if mentionsSeen != 1 {
		t.Fatalf("rendered mention occurrences = %d, want 1", mentionsSeen)
	}
}

func TestMentionRequesterInFinalResponseReplacesDisplayNameSalutation(t *testing.T) {
	job := &Job{
		UserID: "123456789012345678",
		MentionRefs: []discordmention.Ref{
			discordmention.UserRef("123456789012345678", "mxp.tw"),
		},
	}

	got := mentionRequesterInFinalResponse("mxp.tw，完成了", job)
	if got != "[[discord:user:123456789012345678]] 完成了" {
		t.Fatalf("final response = %q, want requester placeholder replacing display name", got)
	}
	rendered, allowed := renderDiscordMentions(got, job.MentionRefs)
	if !strings.Contains(rendered, "<@123456789012345678>") {
		t.Fatalf("rendered final response missing requester mention: %q", rendered)
	}
	if allowed == nil || len(allowed.Users) != 1 || allowed.Users[0] != "123456789012345678" {
		t.Fatalf("allowed mentions = %+v, want requester only", allowed)
	}
}

func TestMentionRequesterInFinalResponseDoesNotGuessInvalidRequester(t *testing.T) {
	job := &Job{
		UserID: "mxp.tw",
		MentionRefs: []discordmention.Ref{
			discordmention.UserRef("123456789012345678", "mxp.tw"),
		},
	}

	got := mentionRequesterInFinalResponse("完成了", job)
	if got != "完成了" {
		t.Fatalf("final response = %q, want unchanged for non-Discord requester id", got)
	}
}

func TestMentionRequesterInFinalResponseDoesNotDoublePrefix(t *testing.T) {
	job := &Job{
		UserID: "123456789012345678",
		MentionRefs: []discordmention.Ref{
			discordmention.UserRef("123456789012345678", "mxp.tw"),
		},
	}

	got := mentionRequesterInFinalResponse("[[discord:user:123456789012345678]] 已完成", job)
	if got != "[[discord:user:123456789012345678]] 已完成" {
		t.Fatalf("final response = %q, want existing requester placeholder preserved", got)
	}
}

func TestWorkerRemembersMentionRefsAcrossJobs(t *testing.T) {
	w := newWorker("channel-1", &fakeWorkerAgent{}, 1, 1, 1, 60, nil, "")
	first := w.rememberMentionRefs([]discordmention.Ref{discordmention.UserRef("123", "Chun")}, nil)
	if len(first) != 1 || first[0].ID != "123" {
		t.Fatalf("first refs = %+v, want user 123", first)
	}
	second := w.rememberMentionRefs(nil, nil)
	rendered, allowed := renderDiscordMentions("notify [[discord:user:123]]", second)
	if !strings.Contains(rendered, "<@123>") {
		t.Fatalf("remembered ref did not render: %q", rendered)
	}
	if allowed == nil || len(allowed.Users) != 1 || allowed.Users[0] != "123" {
		t.Fatalf("allowed mentions = %+v, want user 123", allowed)
	}
}

func TestWorkerRevokesPersistedPeerMentionRefs(t *testing.T) {
	w := newWorker("channel-1", &fakeWorkerAgent{}, 1, 1, 1, 60, nil, "")
	human := discordmention.UserRef("123", "Chun")
	peer := discordmention.UserRef("456", "ReviewBot")
	peerRole := discordmention.RoleRef("789", "ReviewBot")
	w.SetMentionRefs([]discordmention.Ref{human, peer, peerRole})
	var persisted []discordmention.Ref
	w.OnMentionRefsUpdatedFunc(func(refs []discordmention.Ref) {
		persisted = append([]discordmention.Ref(nil), refs...)
	})

	got := w.rememberMentionRefs([]discordmention.Ref{human}, []discordmention.Ref{peer, peerRole})
	if len(got) != 1 || got[0].ID != human.ID {
		t.Fatalf("refs after peer revocation = %+v, want only human", got)
	}
	if len(persisted) != 1 || persisted[0].ID != human.ID {
		t.Fatalf("persisted refs after peer revocation = %+v, want only human", persisted)
	}
}

func TestJobRefreshesPeerRevocationsBeforeDelivery(t *testing.T) {
	w := newWorker("channel-1", &fakeWorkerAgent{}, 1, 1, 1, 60, nil, "")
	human := discordmention.UserRef("123", "Chun")
	queuedPeer := discordmention.UserRef("456", "QueuedPeer")
	revokedDuringJob := discordmention.UserRef("789", "RevokedDuringJob")
	w.SetMentionRefs([]discordmention.Ref{human, queuedPeer, revokedDuringJob})
	job := &Job{
		RevokedMentionRefs: []discordmention.Ref{queuedPeer},
		RefreshRevokedMentionRefs: func() []discordmention.Ref {
			return []discordmention.Ref{revokedDuringJob}
		},
	}

	got := w.rememberMentionRefs(nil, job.currentRevokedMentionRefs())
	if len(got) != 1 || got[0].ID != human.ID {
		t.Fatalf("refs after delivery-time refresh = %+v, want only human", got)
	}
}

func TestWorkerRejectsRevokedDynamicMentionRef(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "target.json")
	raw := `{"target_channel_id":"thread-1","mention_refs":[{"kind":"user","id":"456","display_name":"ReviewBot","placeholder":"[[discord:user:456]]"}]}` + "\n"
	if err := os.WriteFile(statePath, []byte(raw), 0644); err != nil {
		t.Fatalf("write target state: %v", err)
	}
	w := newWorker("channel-1", &fakeWorkerAgent{}, 1, 1, 1, 60, nil, "")
	w.SetBotToolsTargetStatePath(statePath)
	peer := discordmention.UserRef("456", "ReviewBot")

	refs := w.mentionRefsForDelivery(nil, []discordmention.Ref{peer})
	rendered, allowed := renderDiscordMentions("notify [[discord:user:456]]", refs)
	if strings.Contains(rendered, "<@456>") {
		t.Fatalf("revoked dynamic peer ref rendered: %q", rendered)
	}
	if allowed != nil && len(allowed.Users) != 0 {
		t.Fatalf("revoked dynamic peer remained allowed: %+v", allowed.Users)
	}
}

func TestWorkerLoadsDynamicMentionRefsForDelivery(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "target.json")
	raw := `{"target_channel_id":"thread-1","mention_refs":[{"kind":"user","id":"123","display_name":"Wendy","placeholder":"[[discord:user:123]]"}]}` + "\n"
	if err := os.WriteFile(statePath, []byte(raw), 0644); err != nil {
		t.Fatalf("write target state: %v", err)
	}
	w := newWorker("channel-1", &fakeWorkerAgent{}, 1, 1, 1, 60, nil, "")
	w.SetBotToolsTargetStatePath(statePath)
	var persisted []discordmention.Ref
	w.OnMentionRefsUpdatedFunc(func(refs []discordmention.Ref) {
		persisted = append([]discordmention.Ref(nil), refs...)
	})

	refs := w.mentionRefsForDelivery(nil, nil)
	rendered, allowed := renderDiscordMentions("notify [[discord:user:123]]", refs)
	if !strings.Contains(rendered, "<@123>") {
		t.Fatalf("dynamic ref did not render: %q", rendered)
	}
	if allowed == nil || len(allowed.Users) != 1 || allowed.Users[0] != "123" {
		t.Fatalf("allowed mentions = %+v, want user 123", allowed)
	}
	if len(persisted) != 0 {
		t.Fatalf("task-local dynamic refs were persisted: %+v", persisted)
	}
	if err := os.Remove(statePath); err != nil {
		t.Fatalf("remove target state: %v", err)
	}
	nextRefs := w.mentionRefsForDelivery(nil, nil)
	nextRendered, nextAllowed := renderDiscordMentions("notify [[discord:user:123]]", nextRefs)
	if strings.Contains(nextRendered, "<@123>") {
		t.Fatalf("dynamic ref escaped into next task: %q", nextRendered)
	}
	if nextAllowed != nil && len(nextAllowed.Users) != 0 {
		t.Fatalf("next task retained dynamic mention user: %+v", nextAllowed.Users)
	}
}

func TestWorkerCancelCurrentCancelsWithoutSignalingIdle(t *testing.T) {
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")

	ctx, cancel := context.WithCancel(context.Background())
	w.cancelMu.Lock()
	w.cancelFn = cancel
	w.cancelMu.Unlock()

	if !w.CancelCurrent() {
		t.Fatal("CancelCurrent returned false for active job")
	}

	if err := ctx.Err(); err != context.Canceled {
		t.Fatalf("ctx err = %v, want context.Canceled", err)
	}
	if got := agent.CancelCalls(); got != 1 {
		t.Fatalf("cancel calls = %d, want 1", got)
	}
	select {
	case <-w.idleCh:
		t.Fatal("CancelCurrent must not signal idle before OnComplete")
	default:
	}
}

func TestIsThreadAlreadyCreated(t *testing.T) {
	err := &discordgo.RESTError{
		Response: &http.Response{StatusCode: http.StatusBadRequest},
		Message:  &discordgo.APIErrorMessage{Code: discordgo.ErrCodeThreadAlreadyCreatedForThisMessage},
	}
	if !isThreadAlreadyCreated(err) {
		t.Fatal("expected thread already created error")
	}
	if isThreadAlreadyCreated(context.Canceled) {
		t.Fatal("did not expect non-REST error to match")
	}
}

func TestDeliveryFailureReactionClassifiesDiscordErrors(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		reaction string
	}{
		{
			name:     "missing permissions",
			err:      &discordgo.RESTError{Response: &http.Response{StatusCode: http.StatusForbidden}, Message: &discordgo.APIErrorMessage{Code: discordgo.ErrCodeMissingPermissions}},
			reaction: "❌🔒",
		},
		{
			name:     "unauthorized",
			err:      &discordgo.RESTError{Response: &http.Response{StatusCode: http.StatusUnauthorized}},
			reaction: "❌🔑",
		},
		{
			name:     "not found",
			err:      &discordgo.RESTError{Response: &http.Response{StatusCode: http.StatusNotFound}},
			reaction: "❌❓",
		},
		{
			name:     "rate limited",
			err:      &discordgo.RESTError{Response: &http.Response{StatusCode: http.StatusTooManyRequests}},
			reaction: "❌⏱️",
		},
		{
			name:     "invalid form",
			err:      &discordgo.RESTError{Response: &http.Response{StatusCode: http.StatusBadRequest}, Message: &discordgo.APIErrorMessage{Code: discordgo.ErrCodeInvalidFormBody}},
			reaction: "❌📏",
		},
		{
			name:     "discord unavailable",
			err:      &discordgo.RESTError{Response: &http.Response{StatusCode: http.StatusInternalServerError}},
			reaction: "❌🌐",
		},
		{
			name:     "transport error",
			err:      errors.New("dial tcp: i/o timeout"),
			reaction: "❌🌐",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := deliveryFailureReaction(tc.err); got != tc.reaction {
				t.Fatalf("deliveryFailureReaction() = %q, want %q", got, tc.reaction)
			}
		})
	}
}

func TestWorkerCancelCurrentNoActiveJob(t *testing.T) {
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")

	if w.CancelCurrent() {
		t.Fatal("CancelCurrent returned true without active job")
	}

	if got := agent.CancelCalls(); got != 0 {
		t.Fatalf("cancel calls = %d, want 0", got)
	}
}

func TestWorkerIsActive(t *testing.T) {
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")

	if w.IsActive() {
		t.Fatal("new worker should not be active")
	}

	_, cancel := context.WithCancel(context.Background())
	w.cancelMu.Lock()
	w.cancelFn = cancel
	w.currentJobSeq = 1
	w.currentJobActive = true
	w.cancelMu.Unlock()

	if !w.IsActive() {
		t.Fatal("worker with active job context should be active")
	}

	w.cancelMu.Lock()
	w.cancelFn = nil
	w.currentJobActive = false
	w.cancelMu.Unlock()

	if w.IsActive() {
		t.Fatal("worker with cleared job context should not be active")
	}
}

func TestWorkerHasWorkIncludesDequeuedJob(t *testing.T) {
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")

	if w.HasWork() {
		t.Fatal("new worker should not have work")
	}
	if err := w.Enqueue(&Job{}); err != nil {
		t.Fatalf("enqueue job: %v", err)
	}
	if !w.HasWork() {
		t.Fatal("queued worker should report work before run loop dequeues")
	}

	w = newWorker("ch2", agent, 1, 30, 1, 1440, nil, "")
	w.markJobDequeued(true)
	if !w.HasWork() {
		t.Fatal("dequeued worker should report work")
	}
	if w.IsActive() {
		t.Fatal("dequeued worker should not report executing active job")
	}
	w.markJobDequeued(false)
	if w.HasWork() {
		t.Fatal("cleared dequeued worker should not have work")
	}
}

func TestWorkerSignalIdleDoesNotReleaseNextJobWhenStopped(t *testing.T) {
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 2, 30, 1, 1440, nil, "")
	w.OnIdleFunc(func() bool {
		w.Stop()
		return true
	})

	w.signalIdle()

	select {
	case <-w.idleCh:
		t.Fatal("signalIdle released idle token after stop")
	default:
	}
}

func TestWorkerSignalIdleDoesNotReleaseTokenAfterStop(t *testing.T) {
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 2, 30, 1, 1440, nil, "")

	w.Stop()
	w.signalIdle()

	select {
	case <-w.idleCh:
		t.Fatal("signalIdle released idle token after worker was stopped")
	default:
	}
}

func TestWorkerWaitIdleRejectsTokenAfterStop(t *testing.T) {
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 2, 30, 1, 1440, nil, "")

	w.idleCh <- struct{}{}
	w.Stop()

	if w.waitIdle() {
		t.Fatal("waitIdle accepted idle token after worker was stopped")
	}
}

func TestWorkerInterruptCurrentEscalatesWhenSameJobStillActive(t *testing.T) {
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")

	ctx, cancel := context.WithCancel(context.Background())
	w.cancelMu.Lock()
	w.cancelFn = cancel
	w.currentJobID = "m1"
	w.currentJobSeq = 1
	w.cancelMu.Unlock()

	if !w.InterruptCurrent(5 * time.Millisecond) {
		t.Fatal("InterruptCurrent returned false for active job")
	}
	if err := ctx.Err(); err != context.Canceled {
		t.Fatalf("ctx err = %v, want context.Canceled", err)
	}
	if got := agent.CancelCalls(); got != 1 {
		t.Fatalf("cancel calls = %d, want 1", got)
	}

	deadline := time.After(200 * time.Millisecond)
	for {
		if got := agent.InterruptCalls(); got == 1 {
			return
		} else if got > 1 {
			t.Fatalf("interrupt calls = %d, want 1", got)
		}
		select {
		case <-deadline:
			t.Fatalf("interrupt calls = %d, want 1", agent.InterruptCalls())
		default:
			time.Sleep(time.Millisecond)
		}
	}
}

func TestWorkerInterruptCurrentDeduplicatesPendingEscalation(t *testing.T) {
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")

	_, cancel := context.WithCancel(context.Background())
	w.cancelMu.Lock()
	w.cancelFn = cancel
	w.currentJobID = "m1"
	w.currentJobSeq = 1
	w.cancelMu.Unlock()

	if !w.InterruptCurrent(10 * time.Millisecond) {
		t.Fatal("first InterruptCurrent returned false for active job")
	}
	if !w.InterruptCurrent(10 * time.Millisecond) {
		t.Fatal("second InterruptCurrent returned false for active job")
	}
	if got := agent.CancelCalls(); got != 2 {
		t.Fatalf("cancel calls = %d, want 2", got)
	}

	time.Sleep(50 * time.Millisecond)
	if got := agent.InterruptCalls(); got != 1 {
		t.Fatalf("interrupt calls = %d, want 1", got)
	}
}

func TestWorkerInterruptCurrentDoesNotEscalateAfterJobClears(t *testing.T) {
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")

	_, cancel := context.WithCancel(context.Background())
	w.cancelMu.Lock()
	w.cancelFn = cancel
	w.currentJobID = "m1"
	w.currentJobSeq = 1
	w.cancelMu.Unlock()

	if !w.InterruptCurrent(20 * time.Millisecond) {
		t.Fatal("InterruptCurrent returned false for active job")
	}

	w.cancelMu.Lock()
	w.cancelFn = nil
	w.currentJobID = ""
	w.cancelMu.Unlock()

	time.Sleep(50 * time.Millisecond)
	if got := agent.InterruptCalls(); got != 0 {
		t.Fatalf("interrupt calls = %d, want 0", got)
	}
}

func TestWorkerInterruptCurrentDoesNotEscalateDifferentJob(t *testing.T) {
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")

	_, cancel := context.WithCancel(context.Background())
	w.cancelMu.Lock()
	w.cancelFn = cancel
	w.currentJobID = "m1"
	w.currentJobSeq = 1
	w.cancelMu.Unlock()

	if !w.InterruptCurrent(20 * time.Millisecond) {
		t.Fatal("InterruptCurrent returned false for active job")
	}

	_, nextCancel := context.WithCancel(context.Background())
	w.cancelMu.Lock()
	w.cancelFn = nextCancel
	w.currentJobID = "m2"
	w.currentJobSeq = 2
	w.cancelMu.Unlock()

	time.Sleep(50 * time.Millisecond)
	if got := agent.InterruptCalls(); got != 0 {
		t.Fatalf("interrupt calls = %d, want 0", got)
	}
}

func TestWorkerInterruptCurrentNoActiveJob(t *testing.T) {
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")

	if w.InterruptCurrent(0) {
		t.Fatal("InterruptCurrent returned true without active job")
	}
	if got := agent.CancelCalls(); got != 0 {
		t.Fatalf("cancel calls = %d, want 0", got)
	}
	if got := agent.InterruptCalls(); got != 0 {
		t.Fatalf("interrupt calls = %d, want 0", got)
	}
}

func TestWorkerEnqueueFull(t *testing.T) {
	w := newWorker("ch1", &fakeWorkerAgent{}, 1, 30, 1, 1440, nil, "")
	if err := w.Enqueue(&Job{MessageID: "m1"}); err != nil {
		t.Fatalf("first enqueue: %v", err)
	}
	if err := w.Enqueue(&Job{MessageID: "m2"}); err == nil {
		t.Fatal("second enqueue should fail when buffer is full")
	}
}

func TestWorkerInlineZeroTimeoutRunsUntilCompletion(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 1, 0, 1, 1440, nil, "")

	w.executeInline(&Job{
		ChannelID:    "ch1",
		MessageID:    "m1",
		Prompt:       "long task",
		Session:      ds,
		DeliveryMode: DeliveryInline,
	})
	callbacks := agent.Callbacks()
	if callbacks.OnComplete == nil {
		t.Fatal("expected inline callbacks to remain active without a deadline")
	}
	_, bodies := rt.Snapshot()
	for _, body := range bodies {
		if strings.Contains(body, "timed out") {
			t.Fatalf("zero timeout ended the request before completion: %q", body)
		}
	}

	callbacks.OnComplete("completed without a deadline", nil)
	_, bodies = rt.Snapshot()
	foundCompletion := false
	for _, body := range bodies {
		if strings.Contains(body, "completed without a deadline") {
			foundCompletion = true
			break
		}
	}
	if !foundCompletion {
		t.Fatalf("missing completed response; bodies=%v", bodies)
	}
}

func TestWorkerInlineInjectsSkillPrefixBeforePrompt(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")
	var targets []string
	w.OnSkillPrefixFunc(func(targetID string) string {
		targets = append(targets, targetID)
		return "[Effective Skills]\n"
	})
	w.OnMemoryPrefixFunc(func() string {
		return "[Memory Rules]\n"
	})

	w.executeInline(&Job{
		ChannelID:    "ch1",
		MessageID:    "m1",
		Prompt:       "hello",
		Session:      ds,
		DeliveryMode: DeliveryInline,
	})
	agent.mu.Lock()
	content := append([]acp.PromptContent(nil), agent.asyncContent...)
	agent.mu.Unlock()
	if len(targets) != 1 || targets[0] != "ch1" {
		t.Fatalf("skill prefix targets = %#v, want ch1", targets)
	}
	if len(content) != 1 || content[0].Type != "text" {
		t.Fatalf("prompt content = %+v, want one text block", content)
	}
	want := "[Memory Rules]\n[Effective Skills]\nhello"
	if content[0].Text != want {
		t.Fatalf("prompt text = %q, want %q", content[0].Text, want)
	}
	cb := agent.Callbacks()
	if cb.OnComplete != nil {
		cb.OnComplete("ok", nil)
	}
}

func TestWorkerInlineDeliverySendsOnlyFinalReplyAndReplacesQueuedReaction(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{metrics: acp.TurnMetrics{
		MeteringUsage:  []acp.MeteringItem{{Value: 0.22, Unit: "credit"}},
		TurnDurationMs: 5000,
		ContextUsage:   11,
	}}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")

	w.executeInline(&Job{
		ChannelID:           "ch1",
		MessageID:           "m1",
		Prompt:              "hello",
		Session:             ds,
		DeliveryMode:        DeliveryInline,
		QueuedReactionAdded: true,
	})
	cb := agent.Callbacks()
	if cb.OnComplete == nil || cb.OnToolCall == nil {
		t.Fatal("expected inline callbacks to be registered")
	}
	cb.OnToolCall(acp.ToolCallEvent{Kind: "execute", Title: "Running tool"})
	cb.OnComplete("final response", nil)

	reqs, bodies := rt.Snapshot()
	var messagePosts int
	var removedQueued, addedDone bool
	for i, req := range reqs {
		if strings.HasPrefix(req, "POST /api/") && strings.HasSuffix(req, "/channels/ch1/messages") {
			messagePosts++
			if !strings.Contains(bodies[i], "final response") {
				t.Fatalf("final reply body = %q, want final response", bodies[i])
			}
			if !strings.Contains(bodies[i], "⚡ 0.22 credit · 5.0s · ctx 11%") {
				t.Fatalf("final reply body = %q, want metrics footer", bodies[i])
			}
		}
		if strings.HasPrefix(req, "DELETE ") && strings.Contains(req, "/reactions/⏳/@me") {
			removedQueued = true
		}
		if strings.HasPrefix(req, "PUT ") && strings.Contains(req, "/reactions/✅/@me") {
			addedDone = true
		}
	}
	if messagePosts != 1 {
		t.Fatalf("message post count = %d, want 1; requests=%v", messagePosts, reqs)
	}
	if !removedQueued {
		t.Fatalf("expected inline pulse to remove queued reaction; requests=%v", reqs)
	}
	if !addedDone {
		t.Fatalf("expected inline pulse to add final done reaction; requests=%v", reqs)
	}
}

func TestWorkerInlineConcurrentReactionFinishesWithOnlyTerminalState(t *testing.T) {
	L.Load("en")
	rt := newLateReactionRoundTripper("💭", false)
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")

	w.executeInline(&Job{
		ChannelID:           "ch1",
		MessageID:           "m1",
		Prompt:              "hello",
		Session:             ds,
		DeliveryMode:        DeliveryInline,
		QueuedReactionAdded: true,
	})
	cb := agent.Callbacks()
	if cb.OnThought == nil || cb.OnComplete == nil {
		t.Fatal("expected inline thought and completion callbacks")
	}

	thoughtDone := make(chan struct{})
	go func() {
		cb.OnThought(acp.ThoughtChunk{Text: "working"})
		close(thoughtDone)
	}()
	select {
	case <-rt.started:
	case <-time.After(time.Second):
		t.Fatal("delayed thought reaction did not start")
	}

	completeDone := make(chan struct{})
	go func() {
		cb.OnComplete("final response", nil)
		close(completeDone)
	}()
	for name, done := range map[string]<-chan struct{}{"thought": thoughtDone, "complete": completeDone} {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatalf("%s callback did not finish", name)
		}
	}

	reactions := rt.Reactions()
	if len(reactions) != 1 || !reactions["✅"] {
		t.Fatalf("final reactions = %#v, want only done", reactions)
	}
}

func TestWorkerInlineDeliveryWithoutMessageIDSendsUnreferencedFinalReply(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")

	w.executeInline(&Job{
		ChannelID:    "ch1",
		Prompt:       "slash audit prompt",
		Session:      ds,
		DeliveryMode: DeliveryInline,
	})
	cb := agent.Callbacks()
	if cb.OnComplete == nil {
		t.Fatal("expected inline callbacks to be registered")
	}
	cb.OnToolCall(acp.ToolCallEvent{Kind: "read", Title: "Query audit"})
	cb.OnComplete("audit investigation result", nil)

	reqs, bodies := rt.Snapshot()
	var messagePosts int
	for i, req := range reqs {
		if strings.Contains(req, "/reactions/") {
			t.Fatalf("empty message id should not emit reaction requests; request=%s", req)
		}
		if strings.HasPrefix(req, "POST /api/") && strings.HasSuffix(req, "/channels/ch1/messages") {
			messagePosts++
			if !strings.Contains(bodies[i], "audit investigation result") {
				t.Fatalf("final reply body = %q, want audit investigation result", bodies[i])
			}
			if strings.Contains(bodies[i], "message_reference") {
				t.Fatalf("final reply body should not include message_reference: %q", bodies[i])
			}
		}
	}
	if messagePosts != 1 {
		t.Fatalf("message post count = %d, want 1; requests=%v bodies=%v", messagePosts, reqs, bodies)
	}
}

func TestWorkerRemoteA2ADoesNotReactToOriginMessageID(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")
	results := make(chan a2a.TaskExecutionResult, 1)

	w.executeInline(&Job{
		ChannelID:    "ch1",
		MessageID:    "remote-origin-message",
		Prompt:       "delegated work",
		Session:      ds,
		DeliveryMode: DeliveryInline,
		RemoteA2A:    true,
		A2AResult:    results,
	})
	cb := agent.Callbacks()
	cb.OnComplete("done", nil)

	reqs, _ := rt.Snapshot()
	for _, req := range reqs {
		if strings.Contains(req, "/reactions/") {
			t.Fatalf("remote A2A job emitted a reaction request: %s", req)
		}
	}
	select {
	case result := <-results:
		if result.State != a2a.TaskStateCompleted {
			t.Fatalf("A2A result state = %s, want completed", result.State)
		}
	default:
		t.Fatal("expected terminal A2A result")
	}
}

func TestWorkerInlineDeliveryWithFinalReplyAvoidsPublicChannelPost(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")
	statePath := filepath.Join(t.TempDir(), "target.json")
	w.SetBotToolsTargetStatePath(statePath)

	drainCalls := 0
	w.OnBeforeFinalResponseFunc(func(targetChannelID string) int {
		drainCalls++
		return 0
	})

	var finalReplies []string
	w.executeInline(&Job{
		ChannelID:        "ch1",
		BotToolsTargetID: "thread-1",
		DisableBotEgress: true,
		Source:           "message",
		Prompt:           "slash audit prompt",
		Session:          ds,
		DeliveryMode:     DeliveryInline,
		MentionRefs: []discordmention.Ref{
			discordmention.UserRef("user-1", "Alice"),
			discordmention.RoleRef("role-1", "Ops"),
		},
		FinalReply: func(content string) {
			raw, err := os.ReadFile(statePath)
			if err != nil {
				t.Fatalf("target state missing before private final response: %v", err)
			}
			if !strings.Contains(string(raw), `"target_channel_id":"thread-1"`) {
				t.Fatalf("target state = %s, want thread-1", raw)
			}
			if !strings.Contains(string(raw), `"disable_egress":true`) {
				t.Fatalf("target state = %s, want egress disabled", raw)
			}
			if !strings.Contains(string(raw), `"allowed_mention_user_ids":["user-1"]`) {
				t.Fatalf("target state = %s, want verified user mention allowlist", raw)
			}
			if !strings.Contains(string(raw), `"source":"message"`) {
				t.Fatalf("target state = %s, want request source", raw)
			}
			finalReplies = append(finalReplies, content)
		},
	})
	cb := agent.Callbacks()
	if cb.OnComplete == nil {
		t.Fatal("expected inline callbacks to be registered")
	}
	cb.OnComplete("private audit result", nil)

	if drainCalls != 0 {
		t.Fatalf("safe egress drain calls = %d, want 0 for private audit job", drainCalls)
	}
	if len(finalReplies) != 1 || !strings.Contains(finalReplies[0], "private audit result") {
		t.Fatalf("private final replies = %#v, want private audit result", finalReplies)
	}
	reqs, bodies := rt.Snapshot()
	for i, req := range reqs {
		if strings.HasPrefix(req, "POST /api/") && strings.HasSuffix(req, "/channels/ch1/messages") {
			t.Fatalf("private final reply should not post publicly; request=%s body=%s", req, bodies[i])
		}
	}
}

func TestWorkerRejectsInlineJobWhenUsageLimitExceeded(t *testing.T) {
	L.Load("en")
	store := NewUsageStore(t.TempDir(), "UTC", 0)
	if err := store.Append(UsageRecord{
		Timestamp: time.Now().UTC().Format(time.RFC3339Nano),
		GuildID:   "guild-1",
		ChannelID: "ch1",
		UserID:    "user-1",
		CostUSD:   1.00,
	}); err != nil {
		t.Fatal(err)
	}
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")
	w.SetUsageStore(store)
	w.SetUsageLimits(UsageLimitConfig{DailyUSD: 1.00})

	var replies []string
	w.execute(&Job{
		GuildID:      "guild-1",
		ChannelID:    "ch1",
		MessageID:    "m1",
		UserID:       "user-1",
		Prompt:       "hello",
		DeliveryMode: DeliveryInline,
		FinalReply: func(content string) {
			replies = append(replies, content)
		},
	})

	if len(agent.asyncContent) != 0 {
		t.Fatalf("agent received prompt despite usage rejection: %+v", agent.asyncContent)
	}
	if len(replies) != 1 || !strings.Contains(replies[0], "Usage limit reached") {
		t.Fatalf("replies = %#v, want usage limit rejection", replies)
	}
}

func TestWorkerUsageLimitRejectionSignalsIdleForNextQueuedJob(t *testing.T) {
	L.Load("en")
	store := NewUsageStore(t.TempDir(), "UTC", 0)
	if err := store.Append(UsageRecord{
		Timestamp: time.Now().UTC().Format(time.RFC3339Nano),
		GuildID:   "guild-1",
		ChannelID: "ch1",
		UserID:    "user-1",
		CostUSD:   1.00,
	}); err != nil {
		t.Fatal(err)
	}
	w := newWorker("ch1", &fakeWorkerAgent{}, 2, 30, 1, 1440, nil, "")
	w.SetUsageStore(store)
	w.SetUsageLimits(UsageLimitConfig{DailyUSD: 1.00})
	replies := make(chan string, 2)
	w.Start()
	t.Cleanup(w.Stop)

	for _, msgID := range []string{"m1", "m2"} {
		if err := w.Enqueue(&Job{
			GuildID:      "guild-1",
			ChannelID:    "ch1",
			MessageID:    msgID,
			UserID:       "user-1",
			Prompt:       "hello",
			DeliveryMode: DeliveryInline,
			FinalReply: func(content string) {
				replies <- content
			},
		}); err != nil {
			t.Fatalf("enqueue %s: %v", msgID, err)
		}
	}

	for i := 0; i < 2; i++ {
		select {
		case reply := <-replies:
			if !strings.Contains(reply, "Usage limit reached") {
				t.Fatalf("reply %d = %q, want usage limit rejection", i, reply)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for queued rejection; worker did not signal idle")
		}
	}
}

func TestWorkerGMBypassesUsageLimit(t *testing.T) {
	L.Load("en")
	store := NewUsageStore(t.TempDir(), "UTC", 0)
	if err := store.Append(UsageRecord{
		Timestamp: time.Now().UTC().Format(time.RFC3339Nano),
		GuildID:   "guild-1",
		ChannelID: "ch1",
		UserID:    "12345",
		CostUSD:   1.00,
	}); err != nil {
		t.Fatal(err)
	}
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")
	w.SetUsageStore(store)
	w.SetUsageLimits(UsageLimitConfig{DailyUSD: 1.00})
	w.SetGMUserIDs(map[string]bool{"12345": true})

	w.execute(&Job{
		GuildID:      "guild-1",
		ChannelID:    "ch1",
		MessageID:    "m1",
		UserID:       "12345",
		Prompt:       "hello",
		DeliveryMode: DeliveryInline,
		FinalReply:   func(string) {},
	})

	if len(agent.asyncContent) == 0 {
		t.Fatal("GM job should reach agent despite exceeded usage limit")
	}
}

func TestWorkerThreadDeliveryAppendsMetricsToFinalResponse(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{metrics: acp.TurnMetrics{
		MeteringUsage:  []acp.MeteringItem{{Value: 0.22, Unit: "credit"}},
		TurnDurationMs: 5000,
		ContextUsage:   11,
	}}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")

	w.execute(&Job{
		ChannelID:           "ch1",
		ThreadID:            "thread-1",
		MessageID:           "m1",
		Prompt:              "hello",
		Session:             ds,
		QueuedReactionAdded: true,
	})
	cb := agent.Callbacks()
	if cb.OnComplete == nil {
		t.Fatal("expected thread callbacks to be registered")
	}
	cb.OnComplete("final response", nil)

	reqs, bodies := rt.Snapshot()
	var finalPosts int
	for i, req := range reqs {
		if !strings.HasPrefix(req, "POST ") || !strings.Contains(req, "/channels/thread-1/messages") {
			continue
		}
		if strings.Contains(bodies[i], "final response") {
			finalPosts++
			if !strings.Contains(bodies[i], "⚡ 0.22 credit · 5.0s · ctx 11%") {
				t.Fatalf("thread final body = %q, want metrics footer", bodies[i])
			}
		}
		if strings.Contains(bodies[i], "⚡ 0.22 credit · 5.0s · ctx 11%") && !strings.Contains(bodies[i], "final response") {
			t.Fatalf("metrics footer was sent as a separate thread message: %q", bodies[i])
		}
	}
	if finalPosts != 1 {
		t.Fatalf("thread final posts = %d, want 1; requests=%v bodies=%v", finalPosts, reqs, bodies)
	}
}
func TestWorkerThreadConcurrentReactionFinishesWithOnlyTerminalState(t *testing.T) {
	L.Load("en")
	rt := newLateReactionRoundTripper("⚙️", true)
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")

	w.execute(&Job{
		ChannelID:           "ch1",
		ThreadID:            "thread-1",
		MessageID:           "m1",
		Prompt:              "hello",
		Session:             ds,
		QueuedReactionAdded: true,
	})
	cb := agent.Callbacks()
	if cb.OnToolCall == nil || cb.OnComplete == nil {
		t.Fatal("expected thread tool and completion callbacks")
	}

	toolDone := make(chan struct{})
	go func() {
		cb.OnToolCall(acp.ToolCallEvent{Kind: "execute", Title: "Running tool"})
		close(toolDone)
	}()
	select {
	case <-rt.started:
	case <-time.After(time.Second):
		t.Fatal("delayed tool reaction did not start")
	}

	completeDone := make(chan struct{})
	go func() {
		cb.OnComplete("final response", nil)
		close(completeDone)
	}()
	for name, done := range map[string]<-chan struct{}{"tool": toolDone, "complete": completeDone} {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatalf("%s callback did not finish", name)
		}
	}

	reactions := rt.Reactions()
	if len(reactions) != 1 || !reactions["✅"] {
		t.Fatalf("final reactions = %#v, want only done", reactions)
	}
}

func TestWorkerThreadSendFailureAuditsError(t *testing.T) {
	L.Load("en")
	ds := testDiscordSession(failingRoundTripper{})
	agent := &fakeWorkerAgent{}
	sink := &recordingAuditSink{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "model-1")
	w.SetAuditSink(sink)

	w.execute(&Job{
		ChannelID: "ch1",
		ThreadID:  "thread-1",
		MessageID: "m1",
		Prompt:    "hello",
		Session:   ds,
	})
	cb := agent.Callbacks()
	cb.OnComplete("final response", nil)

	var failed bool
	for _, evt := range sink.Snapshot() {
		if evt.Type == "agent_response_sent" && evt.Status == "success" {
			t.Fatalf("unexpected success audit for failed thread send: %+v", evt)
		}
		if evt.Type == "agent_job_failed" && evt.Status == "error" {
			if evt.Metadata["delivery_error"] == "" {
				t.Fatalf("delivery error metadata missing: %+v", evt.Metadata)
			}
			failed = true
		}
	}
	if !failed {
		t.Fatal("expected agent_job_failed audit event")
	}
}

func TestWorkerThreadPlanUpdateSendsOnceAndDeduplicates(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")

	w.execute(&Job{
		ChannelID: "ch1",
		ThreadID:  "thread-1",
		MessageID: "m1",
		Prompt:    "hello",
		Session:   ds,
	})
	cb := agent.Callbacks()
	if cb.OnPlan == nil {
		t.Fatal("expected thread plan callback to be registered")
	}
	state := acp.PlanState{Entries: []acp.PlanEntry{{Text: "Implement handler", Active: true}}}
	cb.OnPlan(state)
	cb.OnPlan(state)

	_, bodies := rt.Snapshot()
	var planPosts int
	for _, body := range bodies {
		if strings.Contains(body, "📋 **Plan:**") {
			planPosts++
			if !strings.Contains(body, "▶️ Implement handler") {
				t.Fatalf("plan body = %q, want active step", body)
			}
		}
	}
	if planPosts != 1 {
		t.Fatalf("plan posts = %d, want 1; bodies=%v", planPosts, bodies)
	}
}

func TestWorkerThreadPlanUpdateSilentModeSkipsMessage(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")
	w.OnSilentFunc(func() bool { return true })

	w.execute(&Job{
		ChannelID: "ch1",
		ThreadID:  "thread-1",
		MessageID: "m1",
		Prompt:    "hello",
		Session:   ds,
	})
	cb := agent.Callbacks()
	if cb.OnPlan == nil {
		t.Fatal("expected thread plan callback to be registered")
	}
	cb.OnPlan(acp.PlanState{Entries: []acp.PlanEntry{{Text: "Implement handler", Active: true}}})

	_, bodies := rt.Snapshot()
	for _, body := range bodies {
		if strings.Contains(body, "📋 **Plan:**") {
			t.Fatalf("silent mode should skip plan update, body=%q", body)
		}
	}
}

func TestWorkerThreadFoldedProgressEditsCardAndPreservesFinalAndAudit(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{}
	sink := &recordingAuditSink{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "model-1")
	w.SetAuditSink(sink)
	w.OnOutputModeFunc(func() OutputMode { return OutputModeFolded })

	w.execute(&Job{
		ChannelID: "ch1",
		ThreadID:  "thread-1",
		MessageID: "m1",
		Prompt:    "hello",
		Session:   ds,
	})
	cb := agent.Callbacks()
	if cb.OnToolCall == nil || cb.OnToolResult == nil || cb.OnComplete == nil {
		t.Fatal("expected thread callbacks to be registered")
	}
	cb.OnToolCall(acp.ToolCallEvent{ToolCallID: "tool-1", Title: "Read config", Kind: "read"})
	cb.OnToolCall(acp.ToolCallEvent{ToolCallID: "tool-2", Title: "Edit config", Kind: "edit"})
	cb.OnToolResult(acp.ToolCallEvent{ToolCallID: "tool-1", Title: "Read config", Kind: "read", Status: "completed"})
	cb.OnComplete("final response", nil)

	reqs, bodies := rt.Snapshot()
	var progressEdits, finalPosts int
	for i, req := range reqs {
		body := bodies[i]
		if req == "POST /api/v9/channels/thread-1/messages" && strings.Contains(body, "Read config") {
			t.Fatalf("folded mode posted per-tool progress instead of editing card: %q", body)
		}
		if req == "PATCH /api/v9/channels/thread-1/messages/reply-1" && strings.Contains(body, "Done") && strings.Contains(body, "tool calls: 2") {
			progressEdits++
		}
		if req == "POST /api/v9/channels/thread-1/messages" && strings.Contains(body, "final response") {
			finalPosts++
		}
	}
	if progressEdits == 0 {
		t.Fatalf("missing folded progress card edit; reqs=%v bodies=%v", reqs, bodies)
	}
	if finalPosts != 1 {
		t.Fatalf("final response posts = %d, want 1; reqs=%v bodies=%v", finalPosts, reqs, bodies)
	}

	var toolCallAudited, toolResultAudited bool
	for _, evt := range sink.Snapshot() {
		switch evt.Type {
		case "agent_tool_call":
			toolCallAudited = true
		case "agent_tool_result":
			toolResultAudited = true
		}
	}
	if !toolCallAudited || !toolResultAudited {
		t.Fatalf("missing folded tool audit events: call=%v result=%v events=%+v", toolCallAudited, toolResultAudited, sink.Snapshot())
	}
}

func TestFoldedProgressReassemblesThoughtChunksAndResetsBoundaries(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	reporter := newThreadProgressReporter(OutputModeFolded, testDiscordSession(rt), "thread-1", "")
	if reporter.Start() == "" {
		t.Fatal("failed to start folded progress")
	}

	reporter.Thought(acp.ThoughtChunk{MessageID: "thought-1", Text: "actual con"})
	reporter.mu.Lock()
	reporter.lastEdit = time.Now().Add(-foldedProgressEditInterval)
	reporter.mu.Unlock()
	reporter.Thought(acp.ThoughtChunk{MessageID: "thought-1", Text: "nections"})

	_, bodies := rt.Snapshot()
	if got := bodies[len(bodies)-1]; !strings.Contains(got, "actual connections") {
		t.Fatalf("folded progress did not reassemble thought chunks: %q", got)
	}

	reporter.mu.Lock()
	reporter.lastEdit = time.Now().Add(-foldedProgressEditInterval)
	reporter.mu.Unlock()
	reporter.Thought(acp.ThoughtChunk{MessageID: "thought-2", Text: "fresh thought"})
	_, bodies = rt.Snapshot()
	if got := bodies[len(bodies)-1]; !strings.Contains(got, "fresh thought") || strings.Contains(got, "actual connections") {
		t.Fatalf("new thought message did not reset accumulated text: %q", got)
	}

	reporter.Plan(acp.PlanState{Entries: []acp.PlanEntry{{Text: "Next step", Active: true}}})
	reporter.Thought(acp.ThoughtChunk{Text: "after plan"})
	reporter.ToolCall(acp.ToolCallEvent{ToolCallID: "tool-1", Title: "Inspect state", Kind: "read"})
	reporter.Thought(acp.ThoughtChunk{Text: "after tool"})
	reporter.mu.Lock()
	defer reporter.mu.Unlock()
	if strings.Contains(reporter.latest, "fresh thought") || strings.Contains(reporter.latest, "after plan") || !strings.Contains(reporter.latest, "after tool") {
		t.Fatalf("activity boundaries did not reset thought accumulation: %q", reporter.latest)
	}
}

func TestFoldedProgressThoughtBufferIsBoundedAndUTF8Safe(t *testing.T) {
	reporter := &threadProgressReporter{mode: OutputModeFolded, startedAt: time.Now()}
	reporter.Thought(acp.ThoughtChunk{MessageID: "thought-1", Text: strings.Repeat("界", 3000)})

	reporter.mu.Lock()
	defer reporter.mu.Unlock()
	if len(reporter.thoughtBuffer) > foldedThoughtBufferMaxBytes {
		t.Fatalf("thought buffer bytes = %d, want <= %d", len(reporter.thoughtBuffer), foldedThoughtBufferMaxBytes)
	}
	if got := string(reporter.thoughtBuffer); strings.ToValidUTF8(got, "invalid") != got {
		t.Fatal("thought buffer ended with invalid UTF-8")
	}
	if len(reporter.latest) >= 500 {
		t.Fatalf("latest thought bytes = %d, want a bounded readable status", len(reporter.latest))
	}
}

func TestFoldedProgressShowsActivityDiagnosticsWithoutAutoCancel(t *testing.T) {
	L.Load("en")
	t.Cleanup(func() { L.Load("en") })
	now := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	reporter := &threadProgressReporter{
		mode:             OutputModeFolded,
		startedAt:        now.Add(-30 * time.Minute),
		lastToolActivity: now.Add(-16 * time.Minute),
		toolStarted:      foldedHighToolCallWarningThreshold,
	}

	got := reporter.renderLockedAt("running", now)
	for _, want := range []string{
		"No tool activity for 16m00s",
		"High activity: 100 tool calls",
		"`/cancel`",
		"`/interrupt`",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("folded diagnostics = %q, missing %q", got, want)
		}
	}
	if reporter.terminal {
		t.Fatal("activity diagnostics must not transition the task to terminal")
	}

	reporter.lastToolActivity = now.Add(-2 * time.Minute)
	reporter.toolStarted = 1
	got = reporter.renderLockedAt("running", now)
	if !strings.Contains(got, "Last tool activity: 2m00s ago") {
		t.Fatalf("folded diagnostics = %q, missing recent tool age", got)
	}
	if strings.Contains(got, "`/cancel`") || strings.Contains(got, "`/interrupt`") {
		t.Fatalf("healthy progress should not show intervention controls: %q", got)
	}

	L.Load("zh-TW")
	got = reporter.renderLockedAt("running", now)
	if !strings.Contains(got, "距上次工具活動：2m00s") {
		t.Fatalf("localized folded diagnostics = %q, missing translated tool age", got)
	}
}

func TestFoldedProgressRefreshSurfacesSilentInactivity(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	reporter := newThreadProgressReporter(OutputModeFolded, testDiscordSession(rt), "thread-1", "")
	if reporter.Start() == "" {
		t.Fatal("failed to start folded progress")
	}
	reporter.mu.Lock()
	reporter.startedAt = time.Now().Add(-foldedNoToolActivityWarningAfter)
	reporter.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	reporter.refreshUntil(ctx, time.Millisecond)
	defer cancel()

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		reqs, bodies := rt.Snapshot()
		for i, req := range reqs {
			if strings.HasPrefix(req, "PATCH ") && strings.Contains(bodies[i], "No tool activity") {
				return
			}
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("periodic folded refresh did not surface inactivity warning")
}

func TestWorkerThreadFoldedProgressCountsToolCallsForEnabledEngines(t *testing.T) {
	for _, engine := range []string{acp.DialectKiro.String(), acp.DialectOmp.String()} {
		t.Run(engine, func(t *testing.T) {
			L.Load("en")
			rt := &recordingRoundTripper{}
			ds := testDiscordSession(rt)
			agent := &fakeWorkerAgent{}
			w := newWorkerWithEngine("ch1", agent, 1, 30, 1, 1440, nil, "", engine)
			w.OnOutputModeFunc(func() OutputMode { return OutputModeFolded })

			w.execute(&Job{
				ChannelID: "ch1",
				ThreadID:  "thread-1",
				MessageID: "m1",
				Prompt:    "hello",
				Session:   ds,
			})
			cb := agent.Callbacks()
			cb.OnToolCall(acp.ToolCallEvent{ToolCallID: "tool-1", Title: "Read config", Kind: "read"})
			cb.OnToolCall(acp.ToolCallEvent{ToolCallID: "tool-2", Title: "Broken tool", Kind: "execute"})
			cb.OnToolResult(acp.ToolCallEvent{ToolCallID: "tool-1", Title: "Read config", Kind: "read", Status: "completed"})
			cb.OnToolResult(acp.ToolCallEvent{ToolCallID: "tool-2", Title: "Broken tool", Kind: "execute", Status: "failed", RawOutput: "boom"})
			cb.OnComplete("final response", nil)

			reqs, bodies := rt.Snapshot()
			for i, req := range reqs {
				if req == "PATCH /api/v9/channels/thread-1/messages/reply-1" && strings.Contains(bodies[i], "Done") && strings.Contains(bodies[i], "tool calls: 2") && strings.Contains(bodies[i], "failed: 1") {
					return
				}
			}
			t.Fatalf("%s folded card missing tool call count; reqs=%v bodies=%v", engine, reqs, bodies)
		})
	}
}

func TestWorkerThreadFoldedProgressKeepsToolFailureVisible(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")
	w.OnOutputModeFunc(func() OutputMode { return OutputModeFolded })

	w.execute(&Job{
		ChannelID: "ch1",
		ThreadID:  "thread-1",
		MessageID: "m1",
		Prompt:    "hello",
		Session:   ds,
	})
	cb := agent.Callbacks()
	cb.OnToolCall(acp.ToolCallEvent{ToolCallID: "tool-1", Title: "Broken tool", Kind: "execute"})
	cb.OnToolResult(acp.ToolCallEvent{ToolCallID: "tool-1", Title: "Broken tool", Kind: "execute", Status: "failed", RawOutput: "boom"})

	reqs, bodies := rt.Snapshot()
	for i, req := range reqs {
		if req == "PATCH /api/v9/channels/thread-1/messages/reply-1" && strings.Contains(bodies[i], "Broken tool") && strings.Contains(bodies[i], "failed") {
			return
		}
	}
	t.Fatalf("missing folded failed-tool card edit; reqs=%v bodies=%v", reqs, bodies)
}

func TestWorkerThreadFoldedProgressEditFailureStillDeliversFinalAndFailure(t *testing.T) {
	L.Load("en")
	rt := &patchFailRoundTripper{}
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")
	w.OnOutputModeFunc(func() OutputMode { return OutputModeFolded })

	w.execute(&Job{
		ChannelID: "ch1",
		ThreadID:  "thread-1",
		MessageID: "m1",
		Prompt:    "hello",
		Session:   ds,
	})
	cb := agent.Callbacks()
	cb.OnToolCall(acp.ToolCallEvent{ToolCallID: "tool-1", Title: "Broken tool", Kind: "execute"})
	cb.OnToolResult(acp.ToolCallEvent{ToolCallID: "tool-1", Title: "Broken tool", Kind: "execute", Status: "failed", RawOutput: "boom"})
	cb.OnComplete("final response", nil)

	reqs, bodies := rt.Snapshot()
	var fallbackFailure, finalResponse bool
	for i, req := range reqs {
		if req != "POST /api/v9/channels/thread-1/messages" {
			continue
		}
		if strings.Contains(bodies[i], "Broken tool") && strings.Contains(bodies[i], "boom") {
			fallbackFailure = true
		}
		if strings.Contains(bodies[i], "final response") {
			finalResponse = true
		}
	}
	if !fallbackFailure || !finalResponse {
		t.Fatalf("fallback failure=%v final=%v; reqs=%v bodies=%v", fallbackFailure, finalResponse, reqs, bodies)
	}
}

func TestWorkerThreadFoldedProgressTransportErrorCompletesCard(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")
	w.OnOutputModeFunc(func() OutputMode { return OutputModeFolded })

	w.execute(&Job{
		ChannelID: "ch1",
		ThreadID:  "thread-1",
		MessageID: "m1",
		Prompt:    "hello",
		Session:   ds,
	})
	agent.Callbacks().OnComplete("", acp.ErrTransportClosed)
	agent.Callbacks().OnComplete("late response", nil)

	reqs, bodies := rt.Snapshot()
	var completedCard, warningReaction bool
	for i, req := range reqs {
		if req == "PATCH /api/v9/channels/thread-1/messages/reply-1" && strings.Contains(bodies[i], "Failed") && strings.Contains(bodies[i], "Agent communication was interrupted") {
			completedCard = true
		}
		if strings.HasPrefix(req, "PUT ") && strings.Contains(req, "/reactions/⚠️/@me") {
			warningReaction = true
		}
		if strings.Contains(bodies[i], "late response") || strings.Contains(req, "/reactions/✅/@me") {
			t.Fatalf("late completion changed a transport-error terminal state; req=%s body=%q", req, bodies[i])
		}
	}
	if !completedCard || !warningReaction {
		t.Fatalf("completed card=%v warning=%v; reqs=%v bodies=%v", completedCard, warningReaction, reqs, bodies)
	}
}

func TestWorkerThreadTimeoutRemainsTerminalReasonAfterTransportError(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{}
	sink := &recordingAuditSink{}
	w := newWorker("ch1", agent, 1, 1, 1, 1440, nil, "")
	w.escalationGrace = time.Minute
	w.SetAuditSink(sink)
	w.OnOutputModeFunc(func() OutputMode { return OutputModeFolded })

	w.execute(&Job{
		ChannelID: "ch1",
		ThreadID:  "thread-1",
		MessageID: "m1",
		Prompt:    "hello",
		Session:   ds,
	})

	deadline := time.Now().Add(2 * time.Second)
	for agent.CancelCalls() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if agent.CancelCalls() != 1 {
		t.Fatalf("cancel calls = %d, want 1", agent.CancelCalls())
	}
	agent.Callbacks().OnComplete("", os.ErrClosed)
	agent.Callbacks().OnToolCall(acp.ToolCallEvent{ToolCallID: "late-tool", Title: "late tool", Kind: "execute"})

	_, bodies := rt.Snapshot()
	var timeoutCard bool
	for _, body := range bodies {
		if strings.Contains(body, "Task timed out (1s), cancelled") {
			timeoutCard = true
		}
		if strings.Contains(body, os.ErrClosed.Error()) {
			t.Fatalf("secondary transport error replaced the timeout reason: %q", body)
		}
		if strings.Contains(body, "late tool") {
			t.Fatalf("late progress changed the terminal card: %q", body)
		}
	}
	if !timeoutCard {
		t.Fatalf("missing timeout terminal card; bodies=%v", bodies)
	}

	var failed, response int
	for _, evt := range sink.Snapshot() {
		switch evt.Type {
		case "agent_job_failed":
			failed++
			if evt.Metadata["reason"] != "timeout" {
				t.Fatalf("terminal reason = %#v, want timeout; event=%+v", evt.Metadata["reason"], evt)
			}
		case "agent_response_sent":
			response++
		case "agent_tool_call":
			t.Fatalf("late tool call was audited after terminal state: %+v", evt)
		}
	}
	if failed != 1 || response != 1 {
		t.Fatalf("terminal audit counts failed=%d response=%d, want 1/1; events=%+v", failed, response, sink.Snapshot())
	}
}

func TestWorkerThreadFoldedProgressTransportErrorFallsBackWhenEditFails(t *testing.T) {
	L.Load("en")
	rt := &patchFailRoundTripper{}
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")
	w.OnOutputModeFunc(func() OutputMode { return OutputModeFolded })

	w.execute(&Job{
		ChannelID: "ch1",
		ThreadID:  "thread-1",
		MessageID: "m1",
		Prompt:    "hello",
		Session:   ds,
	})
	agent.Callbacks().OnComplete("", acp.ErrTransportClosed)

	reqs, bodies := rt.Snapshot()
	var fallbackPost, warningReaction bool
	for i, req := range reqs {
		if req == "POST /api/v9/channels/thread-1/messages" && strings.Contains(bodies[i], L.Get("worker.communication_interrupted")) {
			fallbackPost = true
		}
		if strings.HasPrefix(req, "PUT ") && strings.Contains(req, "/reactions/⚠️/@me") {
			warningReaction = true
		}
	}
	if !fallbackPost || !warningReaction {
		t.Fatalf("fallback post=%v warning=%v; reqs=%v bodies=%v", fallbackPost, warningReaction, reqs, bodies)
	}
}

func TestFoldedProgressCardWordingUsesToolCalls(t *testing.T) {
	L.Load("zh-TW")
	reporter := &threadProgressReporter{
		mode:      OutputModeFolded,
		startedAt: time.Now().Add(-9 * time.Second),
	}

	noTools := reporter.renderLocked("success")
	if !strings.Contains(noTools, "✅ 已完成") || !strings.Contains(noTools, "未使用工具") {
		t.Fatalf("no-tool folded card = %q, want completed without tools", noTools)
	}
	if strings.Contains(noTools, "完成 0") || strings.Contains(noTools, "失敗 0") {
		t.Fatalf("no-tool folded card leaked counter wording: %q", noTools)
	}

	reporter.toolStarted = 3
	reporter.toolCompleted = 2
	reporter.toolFailed = 1
	toolCalls := reporter.renderLocked("success")
	if !strings.Contains(toolCalls, "3 次工具呼叫") || !strings.Contains(toolCalls, "失敗 1 次") {
		t.Fatalf("tool-call folded card = %q, want call count and failure count", toolCalls)
	}
	if strings.Contains(toolCalls, "完成 2") {
		t.Fatalf("tool-call folded card should not show completed-result counter: %q", toolCalls)
	}

	reporter.toolStarted = 4
	reporter.toolCompleted = 2
	reporter.toolFailed = 1
	running := reporter.renderLocked("running")
	if !strings.Contains(running, "4 次工具呼叫") || !strings.Contains(running, "執行中 1") || !strings.Contains(running, "失敗 1 次") {
		t.Fatalf("running folded card = %q, want call count, running count, and failure count", running)
	}
}

func TestWorkerThreadDrainsBotToolsBeforeFinalResponse(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")
	statePath := filepath.Join(t.TempDir(), "target.json")
	w.SetBotToolsTargetStatePath(statePath)

	var drainedTarget string
	w.OnBeforeFinalResponseFunc(func(targetChannelID string) int {
		drainedTarget = targetChannelID
		raw, err := os.ReadFile(statePath)
		if err != nil {
			t.Fatalf("target state missing before final response: %v", err)
		}
		if !strings.Contains(string(raw), `"target_channel_id":"thread-1"`) {
			t.Fatalf("target state = %s, want thread-1", raw)
		}
		_, bodies := rt.Snapshot()
		for _, body := range bodies {
			if strings.Contains(body, "final response") {
				t.Fatalf("final response was sent before safe egress drain: %q", body)
			}
		}
		return 0
	})

	w.execute(&Job{
		ChannelID: "ch1",
		ThreadID:  "thread-1",
		MessageID: "m1",
		Prompt:    "hello",
		Session:   ds,
	})
	cb := agent.Callbacks()
	if cb.OnComplete == nil {
		t.Fatal("expected thread callbacks to be registered")
	}
	cb.OnComplete("final response", nil)

	if drainedTarget != "thread-1" {
		t.Fatalf("drained target = %q, want thread-1", drainedTarget)
	}
	if _, err := os.Stat(statePath); !os.IsNotExist(err) {
		t.Fatalf("target state should be cleared after final response, stat err=%v", err)
	}
}

func TestWorkerThreadReplacesUnconfirmedA2ADelegateFinalSuccess(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")
	w.SetBotToolsTargetStatePath(filepath.Join(t.TempDir(), "target.json"))

	w.execute(&Job{
		ChannelID: "ch1",
		ThreadID:  "thread-1",
		MessageID: "m1",
		Prompt:    "delegate to m5bot",
		Session:   ds,
	})
	cb := agent.Callbacks()
	if cb.OnToolResult == nil || cb.OnComplete == nil {
		t.Fatal("expected thread callbacks to be registered")
	}
	cb.OnToolResult(acp.ToolCallEvent{
		Title:     "Running: @bot-tools/bot_a2a_delegate",
		Status:    "completed",
		RawOutput: `{"ok":true,"message":"A2A request queued","task":{"localId":"local-abc","state":"TASK_STATE_SUBMITTED"},"metadata":{"must_check_status":true}}`,
	})
	cb.OnComplete("已經委派給 AlphaBot 了 ✅", nil)

	_, bodies := rt.Snapshot()
	var final string
	for _, body := range bodies {
		if strings.Contains(body, "A2A request was queued") {
			final = body
		}
	}
	if final == "" {
		t.Fatalf("missing unconfirmed delegation guard response; bodies=%v", bodies)
	}
	if strings.Contains(final, "已經委派給 AlphaBot") {
		t.Fatalf("guard response leaked false success text: %q", final)
	}
	if !strings.Contains(final, "has not accepted or finished") || !strings.Contains(final, "local-abc") || !strings.Contains(final, "/a2a status") {
		t.Fatalf("guard response = %q, want status guidance with local id", final)
	}
}

func TestWorkerA2ADelegateFinalGuardUsesLocale(t *testing.T) {
	L.Load("zh-TW")
	guard := a2aDelegateFinalGuard{delegated: true, localID: "local-abc"}
	got := guard.finalResponse("已經委派給 AlphaBot 了")
	if !strings.Contains(got, "A2A 請求已排入佇列") || !strings.Contains(got, "local-abc") {
		t.Fatalf("localized guard response = %q", got)
	}
	if strings.Contains(got, "delegation request was queued") {
		t.Fatalf("localized guard leaked English fallback: %q", got)
	}
}

func TestWorkerThreadAllowsA2ADelegateFinalAfterStatusCheck(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")
	w.SetBotToolsTargetStatePath(filepath.Join(t.TempDir(), "target.json"))

	w.execute(&Job{
		ChannelID: "ch1",
		ThreadID:  "thread-1",
		MessageID: "m1",
		Prompt:    "delegate to m5bot",
		Session:   ds,
	})
	cb := agent.Callbacks()
	cb.OnToolResult(acp.ToolCallEvent{Title: "Running: @bot-tools/bot_a2a_delegate", Status: "completed", RawOutput: `{"task":{"localId":"local-abc"}}`})
	cb.OnToolResult(acp.ToolCallEvent{Title: "Running: @bot-tools/bot_a2a_task_status", Status: "completed", RawOutput: `{"task":{"localId":"local-abc","state":"TASK_STATE_REJECTED","terminal":true}}`})
	cb.OnComplete("委託被 AlphaBot 拒絕", nil)

	_, bodies := rt.Snapshot()
	var sawStatusBasedFinal bool
	for _, body := range bodies {
		if strings.Contains(body, "委託被 AlphaBot 拒絕") {
			sawStatusBasedFinal = true
			if strings.Contains(body, "A2A delegation request was queued") {
				t.Fatalf("guard replaced status-checked final response: %q", body)
			}
		}
	}
	if !sawStatusBasedFinal {
		t.Fatalf("missing status-based final response; bodies=%v", bodies)
	}
}

func TestWorkerAutoCreatedThreadUpdatesBotToolsTargetState(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")
	statePath := filepath.Join(t.TempDir(), "target.json")
	w.SetBotToolsTargetStatePath(statePath)

	var createdThread string
	w.OnThreadCreatedFunc(func(threadID string, mentionOnly bool, reason string) {
		createdThread = threadID
	})
	var drainedTarget string
	w.OnBeforeFinalResponseFunc(func(targetChannelID string) int {
		drainedTarget = targetChannelID
		raw, err := os.ReadFile(statePath)
		if err != nil {
			t.Fatalf("target state missing before final response: %v", err)
		}
		if !strings.Contains(string(raw), `"target_channel_id":"thread-1"`) {
			t.Fatalf("target state = %s, want thread-1", raw)
		}
		return 0
	})

	w.execute(&Job{
		ChannelID: "ch1",
		MessageID: "m1",
		Prompt:    "hello",
		Session:   ds,
	})
	cb := agent.Callbacks()
	if cb.OnComplete == nil {
		t.Fatal("expected thread callbacks to be registered")
	}
	cb.OnComplete("final response", nil)

	if createdThread != "thread-1" {
		t.Fatalf("created thread = %q, want thread-1", createdThread)
	}
	if drainedTarget != "thread-1" {
		t.Fatalf("drained target = %q, want thread-1", drainedTarget)
	}
}

func TestWorkerSuppressesGenericKiroErrorAfterSafeEgressDelivery(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")

	var drainedTarget string
	w.OnBeforeFinalResponseFunc(func(targetChannelID string) int {
		drainedTarget = targetChannelID
		return 1
	})

	w.execute(&Job{
		ChannelID: "ch1",
		ThreadID:  "thread-1",
		MessageID: "m1",
		Prompt:    "hello",
		Session:   ds,
	})
	cb := agent.Callbacks()
	if cb.OnComplete == nil {
		t.Fatal("expected thread callbacks to be registered")
	}
	cb.OnComplete("", errors.New(`rpc error -32603: Internal error | data: "Kiro failed to generate a response"`))

	if drainedTarget != "thread-1" {
		t.Fatalf("drained target = %q, want thread-1", drainedTarget)
	}
	_, bodies := rt.Snapshot()
	for _, body := range bodies {
		if strings.Contains(body, "Kiro failed to generate a response") || strings.Contains(body, "❌") {
			t.Fatalf("generic Kiro error should be suppressed after safe egress delivery, body=%q", body)
		}
	}
}

func TestWorkerInlineErrorAppendsMetricsFooter(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{metrics: acp.TurnMetrics{
		MeteringUsage:  []acp.MeteringItem{{Value: 0.22, Unit: "credit"}},
		TurnDurationMs: 5000,
		ContextUsage:   11,
	}}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")

	w.executeInline(&Job{
		ChannelID:    "ch1",
		MessageID:    "m1",
		Prompt:       "hello",
		Session:      ds,
		DeliveryMode: DeliveryInline,
	})
	cb := agent.Callbacks()
	if cb.OnComplete == nil {
		t.Fatal("expected inline callbacks to be registered")
	}
	cb.OnComplete("", context.Canceled)

	reqs, bodies := rt.Snapshot()
	for i, req := range reqs {
		if strings.HasPrefix(req, "POST /api/") && strings.HasSuffix(req, "/channels/ch1/messages") {
			if !strings.Contains(bodies[i], "❌") || !strings.Contains(bodies[i], "⚡ 0.22 credit · 5.0s · ctx 11%") {
				t.Fatalf("inline error body = %q, want error with metrics footer", bodies[i])
			}
			return
		}
	}
	t.Fatalf("expected inline error reply; requests=%v bodies=%v", reqs, bodies)
}

func TestWorkerThreadErrorAppendsMetricsFooter(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{metrics: acp.TurnMetrics{
		MeteringUsage:  []acp.MeteringItem{{Value: 0.22, Unit: "credit"}},
		TurnDurationMs: 5000,
		ContextUsage:   11,
	}}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")

	w.execute(&Job{
		ChannelID: "ch1",
		ThreadID:  "thread-1",
		MessageID: "m1",
		Prompt:    "hello",
		Session:   ds,
	})
	cb := agent.Callbacks()
	if cb.OnComplete == nil {
		t.Fatal("expected thread callbacks to be registered")
	}
	cb.OnComplete("", context.Canceled)

	reqs, bodies := rt.Snapshot()
	for i, req := range reqs {
		if strings.HasPrefix(req, "POST ") && strings.Contains(req, "/channels/thread-1/messages") && strings.Contains(bodies[i], "❌") {
			if !strings.Contains(bodies[i], "⚡ 0.22 credit · 5.0s · ctx 11%") {
				t.Fatalf("thread error body = %q, want metrics footer", bodies[i])
			}
			return
		}
	}
	t.Fatalf("expected thread error reply; requests=%v bodies=%v", reqs, bodies)
}

func TestWorkerInlineTransportErrorSendsFinalErrorReply(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")

	w.executeInline(&Job{
		ChannelID:    "ch1",
		MessageID:    "m1",
		Prompt:       "hello",
		Session:      ds,
		DeliveryMode: DeliveryInline,
	})
	agent.Callbacks().OnComplete("", acp.ErrTransportClosed)

	reqs, bodies := rt.Snapshot()
	var messagePosts int
	var body string
	var addedWarn bool
	for i, req := range reqs {
		if strings.HasPrefix(req, "POST /api/") && strings.HasSuffix(req, "/channels/ch1/messages") {
			messagePosts++
			body = bodies[i]
		}
		if strings.HasPrefix(req, "PUT ") && strings.Contains(req, "/reactions/⚠️/@me") {
			addedWarn = true
		}
	}
	if messagePosts != 1 {
		t.Fatalf("message post count = %d, want 1; requests=%v", messagePosts, reqs)
	}
	if !strings.Contains(body, L.Get("worker.communication_interrupted")) {
		t.Fatalf("read error body = %q, want localized agent communication error", body)
	}
	if !addedWarn {
		t.Fatalf("expected warning reaction; requests=%v", reqs)
	}
}

func TestWorkerInlineProcessExitUsesLocalizedReasonAndAudit(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{}
	sink := &recordingAuditSink{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")
	w.SetAuditSink(sink)

	w.executeInline(&Job{
		ChannelID:    "ch1",
		MessageID:    "m1",
		Prompt:       "hello",
		Session:      ds,
		DeliveryMode: DeliveryInline,
	})
	agent.Callbacks().OnComplete("", acp.ErrAgentProcessExited)

	_, bodies := rt.Snapshot()
	var localized bool
	for _, body := range bodies {
		if strings.Contains(body, L.Get("worker.agent_exited")) {
			localized = true
		}
		if strings.Contains(body, acp.ErrAgentProcessExited.Error()) {
			t.Fatalf("internal process error leaked into Discord output: %q", body)
		}
	}
	if !localized {
		t.Fatalf("missing localized process-exit reply; bodies=%v", bodies)
	}

	for _, evt := range sink.Snapshot() {
		if evt.Type == "agent_job_failed" {
			if evt.Metadata["reason"] != "agent_process_exited" {
				t.Fatalf("terminal reason = %#v, want agent_process_exited; event=%+v", evt.Metadata["reason"], evt)
			}
			return
		}
	}
	t.Fatalf("missing agent_job_failed audit event; events=%+v", sink.Snapshot())
}

func TestMetricsMetadataIncludesCostDurationAndContext(t *testing.T) {
	got := MetricsMetadata(acp.TurnMetrics{
		MeteringUsage: []acp.MeteringItem{
			{Value: 0.22, Unit: "credit"},
			{Value: 0.03, Unit: "credits"},
			{Value: 10, Unit: "tokens"},
		},
		TurnDurationMs: 5000,
		ContextUsage:   11,
	})
	if got["duration_ms"] != int64(5000) {
		t.Fatalf("duration_ms = %#v, want 5000", got["duration_ms"])
	}
	if got["context_usage"] != float64(11) {
		t.Fatalf("context_usage = %#v, want 11", got["context_usage"])
	}
	if math.Abs(got["credits"].(float64)-0.25) > 0.000001 {
		t.Fatalf("credits = %#v, want 0.25", got["credits"])
	}
	if _, ok := got["metering_usage"].([]acp.MeteringItem); !ok {
		t.Fatalf("metering_usage = %#v, want []acp.MeteringItem", got["metering_usage"])
	}
}

func TestWorkerRecordUsageUsesConfiguredEngineWhenMeteringEmpty(t *testing.T) {
	store := NewUsageStore(t.TempDir(), "Asia/Taipei", 0)
	w := newWorkerWithEngine("ch1", &fakeWorkerAgent{currentModel: "openai-codex/gpt-5.5"}, 1, 30, 1, 1440, nil, "default", acp.DialectOmp.String())
	w.SetUsageStore(store)

	startedAt := time.Now().Add(-2 * time.Second)
	w.recordUsage(&Job{
		GuildID:   "g1",
		ChannelID: "ch1",
		UserID:    "u1",
		Username:  "user",
		MessageID: "m1",
	}, "", "success", startedAt)

	records, err := store.readRange(time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("read usage: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("records = %d, want 1", len(records))
	}
	if records[0].Engine != acp.DialectOmp.String() {
		t.Fatalf("engine = %q, want omp", records[0].Engine)
	}
	if records[0].Model != "openai-codex/gpt-5.5" {
		t.Fatalf("model = %q, want active agent current model", records[0].Model)
	}
	if len(records[0].MeteringUsage) != 0 {
		t.Fatalf("metering = %+v, want empty", records[0].MeteringUsage)
	}
	if records[0].DurationMs <= 0 {
		t.Fatalf("duration_ms = %d, want local elapsed fallback", records[0].DurationMs)
	}
}

func TestMetricsWithElapsedPreservesAgentDuration(t *testing.T) {
	got := MetricsWithElapsed(acp.TurnMetrics{TurnDurationMs: 1234}, time.Now().Add(-5*time.Second))
	if got.TurnDurationMs != 1234 {
		t.Fatalf("duration = %d, want original 1234", got.TurnDurationMs)
	}
}

func TestMetricsWithElapsedFillsMissingDuration(t *testing.T) {
	got := MetricsWithElapsed(acp.TurnMetrics{}, time.Now().Add(-1500*time.Millisecond))
	if got.TurnDurationMs <= 0 {
		t.Fatalf("duration = %d, want local elapsed fallback", got.TurnDurationMs)
	}
}

func TestFormatMetricsFooterSumsCreditItems(t *testing.T) {
	L.Load("en")
	got := FormatMetricsFooter(acp.TurnMetrics{
		MeteringUsage: []acp.MeteringItem{
			{Value: 10, Unit: "tokens"},
			{Value: 0.22, Unit: "credit"},
			{Value: 0.03, Unit: "credits"},
		},
		TurnDurationMs: 5000,
		ContextUsage:   11,
	})
	if !strings.Contains(got, "⚡ 0.25 credit · 5.0s · ctx 11%") {
		t.Fatalf("footer = %q, want summed credit footer", got)
	}
}

func TestFormatMetricsFooterIncludesContextOnly(t *testing.T) {
	L.Load("en")
	got := FormatMetricsFooter(acp.TurnMetrics{ContextUsage: 11})
	if !strings.Contains(got, "⚡ ctx 11%") {
		t.Fatalf("footer = %q, want context-only footer", got)
	}
}

func TestAutoCompactRunsBeforeHighContextTask(t *testing.T) {
	L.Load("en")
	agent := &fakeWorkerAgent{
		contextUsage: 98,
		metrics:      acp.TurnMetrics{ContextUsage: 42},
	}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")
	var notices []string
	compacted, err := w.autoCompactIfNeeded(context.Background(), &Job{MessageID: "msg-1"}, "", func(msg string) {
		notices = append(notices, msg)
	})
	if err != nil {
		t.Fatalf("auto compact error: %v", err)
	}
	if !compacted {
		t.Fatal("expected auto compact to run")
	}
	agent.mu.Lock()
	prompts := append([]string(nil), agent.askPrompts...)
	agent.mu.Unlock()
	if len(prompts) != 1 || prompts[0] != "/compact" {
		t.Fatalf("Ask prompts = %#v, want /compact", prompts)
	}
	joined := strings.Join(notices, "\n")
	if !strings.Contains(joined, "automatically compacting the current session now") || !strings.Contains(joined, "98%") || !strings.Contains(joined, "42%") {
		t.Fatalf("auto compact notices = %#v, want before/after usage", notices)
	}
}

func TestAutoCompactWarnsWhenContextStillHigh(t *testing.T) {
	L.Load("en")
	agent := &fakeWorkerAgent{
		contextUsage: 90.067,
		metrics:      acp.TurnMetrics{ContextUsage: 90.067},
	}
	auditSink := &recordingAuditSink{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")
	w.SetAuditSink(auditSink)
	var notices []string
	compacted, err := w.autoCompactIfNeeded(context.Background(), &Job{
		GuildID:   "g1",
		ChannelID: "ch1",
		UserID:    "u1",
		Username:  "user",
		MessageID: "msg-1",
	}, "", func(msg string) {
		notices = append(notices, msg)
	})
	if !errors.Is(err, errAutoCompactIneffective) {
		t.Fatalf("auto compact error = %v, want ineffective sentinel", err)
	}
	if !compacted {
		t.Fatal("expected auto compact to run")
	}
	joined := strings.Join(notices, "\n")
	if !strings.Contains(joined, "still high") || !strings.Contains(joined, "90% → 90%") || !strings.Contains(joined, "stopped before sending") {
		t.Fatalf("auto compact notices = %#v, want ineffective warning", notices)
	}
	events := auditSink.Snapshot()
	if len(events) != 1 || events[0].Type != "agent_auto_compact_ineffective" || events[0].Status != "warning" {
		t.Fatalf("audit events = %+v, want ineffective warning", events)
	}
}

func TestWorkerThreadStopsBeforePromptWhenAutoCompactIneffective(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{
		contextUsage: 91,
		metrics:      acp.TurnMetrics{ContextUsage: 91},
	}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")

	w.execute(&Job{
		ChannelID: "ch1",
		ThreadID:  "thread-1",
		MessageID: "m1",
		Prompt:    "high context task",
		Session:   ds,
	})

	agent.mu.Lock()
	asyncSent := len(agent.asyncContent)
	prompts := append([]string(nil), agent.askPrompts...)
	agent.mu.Unlock()
	if asyncSent != 0 {
		t.Fatalf("AskAsyncMulti sent %d content block(s), want none after ineffective compact", asyncSent)
	}
	if len(prompts) != 1 || prompts[0] != "/compact" {
		t.Fatalf("compact prompts = %#v, want only /compact", prompts)
	}
	_, bodies := rt.Snapshot()
	joined := strings.Join(bodies, "\n")
	if !strings.Contains(joined, "Task stopped before sending the prompt") {
		t.Fatalf("Discord replies = %v, want auto compact abort", bodies)
	}
}

func TestWorkerInlineStopsBeforePromptWhenAutoCompactIneffective(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{
		contextUsage: 91,
		metrics:      acp.TurnMetrics{ContextUsage: 91},
	}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")

	w.executeInline(&Job{
		ChannelID:    "ch1",
		MessageID:    "m1",
		Prompt:       "high context task",
		Session:      ds,
		DeliveryMode: DeliveryInline,
	})

	agent.mu.Lock()
	asyncSent := len(agent.asyncContent)
	prompts := append([]string(nil), agent.askPrompts...)
	agent.mu.Unlock()
	if asyncSent != 0 {
		t.Fatalf("AskAsyncMulti sent %d content block(s), want none after ineffective compact", asyncSent)
	}
	if len(prompts) != 1 || prompts[0] != "/compact" {
		t.Fatalf("compact prompts = %#v, want only /compact", prompts)
	}
	_, bodies := rt.Snapshot()
	joined := strings.Join(bodies, "\n")
	if !strings.Contains(joined, "Task stopped before sending the prompt") {
		t.Fatalf("inline replies = %v, want auto compact abort", bodies)
	}
}

func TestAutoCompactRepeatedIneffectiveSuggestsClear(t *testing.T) {
	L.Load("en")
	agent := &fakeWorkerAgent{
		contextUsage: 90.067,
		metrics:      acp.TurnMetrics{ContextUsage: 90.067},
	}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")
	var notices []string
	for i := range 2 {
		compacted, err := w.autoCompactIfNeeded(context.Background(), &Job{MessageID: fmt.Sprintf("msg-%d", i+1)}, "", func(msg string) {
			notices = append(notices, msg)
		})
		if !errors.Is(err, errAutoCompactIneffective) {
			t.Fatalf("auto compact %d error = %v, want ineffective sentinel", i+1, err)
		}
		if !compacted {
			t.Fatalf("expected auto compact %d to run", i+1)
		}
	}
	joined := strings.Join(notices, "\n")
	if !strings.Contains(joined, "ineffective 2 times in a row") || !strings.Contains(joined, "/clear") {
		t.Fatalf("auto compact notices = %#v, want repeated ineffective guidance", notices)
	}
	agent.mu.Lock()
	prompts := append([]string(nil), agent.askPrompts...)
	agent.mu.Unlock()
	if len(prompts) != 2 || prompts[0] != "/compact" || prompts[1] != "/compact" {
		t.Fatalf("Ask prompts = %#v, want two /compact prompts", prompts)
	}
}

func TestAutoCompactLowContextResetsIneffectiveStreak(t *testing.T) {
	L.Load("en")
	agent := &fakeWorkerAgent{
		contextUsage: 90.067,
		metrics:      acp.TurnMetrics{ContextUsage: 90.067},
	}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")
	var notices []string
	for _, usage := range []float64{90.067, 89, 90.067} {
		agent.contextUsage = usage
		compacted, err := w.autoCompactIfNeeded(context.Background(), &Job{MessageID: "msg-1"}, "", func(msg string) {
			notices = append(notices, msg)
		})
		if usage >= autoCompactContextThreshold && !errors.Is(err, errAutoCompactIneffective) {
			t.Fatalf("auto compact error = %v, want ineffective sentinel", err)
		}
		if usage < autoCompactContextThreshold && err != nil {
			t.Fatalf("auto compact error below threshold: %v", err)
		}
		if usage >= autoCompactContextThreshold && !compacted {
			t.Fatalf("expected auto compact to run for usage %.0f", usage)
		}
	}
	joined := strings.Join(notices, "\n")
	if strings.Contains(joined, "ineffective 2 times in a row") {
		t.Fatalf("auto compact notices = %#v, did not want stale repeated guidance", notices)
	}
}

func TestAutoCompactSkipsBelowThreshold(t *testing.T) {
	agent := &fakeWorkerAgent{contextUsage: 89}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")
	compacted, err := w.autoCompactIfNeeded(context.Background(), &Job{MessageID: "msg-1"}, "", nil)
	if err != nil {
		t.Fatalf("auto compact error: %v", err)
	}
	if compacted {
		t.Fatal("did not expect auto compact below threshold")
	}
	agent.mu.Lock()
	defer agent.mu.Unlock()
	if len(agent.askPrompts) != 0 {
		t.Fatalf("Ask prompts = %#v, want none", agent.askPrompts)
	}
}

func TestAutoCompactRunsOnceForRestoredUnknownContext(t *testing.T) {
	L.Load("en")
	agent := &fakeWorkerAgent{
		sessionReuse: "load",
		metrics:      acp.TurnMetrics{ContextUsage: 40},
	}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")
	var notices []string
	compacted, err := w.autoCompactIfNeeded(context.Background(), &Job{MessageID: "msg-1"}, "", func(msg string) {
		notices = append(notices, msg)
	})
	if err != nil {
		t.Fatalf("auto compact error: %v", err)
	}
	if !compacted {
		t.Fatal("expected auto compact for restored session with unknown context")
	}
	compacted, err = w.autoCompactIfNeeded(context.Background(), &Job{MessageID: "msg-2"}, "", nil)
	if err != nil {
		t.Fatalf("second auto compact error: %v", err)
	}
	if compacted {
		t.Fatal("did not expect restored unknown-context compact to repeat without usage signal")
	}
	agent.mu.Lock()
	prompts := append([]string(nil), agent.askPrompts...)
	agent.mu.Unlock()
	if len(prompts) != 1 || prompts[0] != "/compact" {
		t.Fatalf("Ask prompts = %#v, want one /compact", prompts)
	}
	joined := strings.Join(notices, "\n")
	if !strings.Contains(joined, "Restored ACP session") || !strings.Contains(joined, "40%") {
		t.Fatalf("auto compact notices = %#v, want restored-session notice and after usage", notices)
	}
}

func TestAutoCompactWarnsWhenRestoredUnknownContextStillHigh(t *testing.T) {
	L.Load("en")
	agent := &fakeWorkerAgent{
		sessionReuse: "load",
		metrics:      acp.TurnMetrics{ContextUsage: 90.067},
	}
	auditSink := &recordingAuditSink{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")
	w.SetAuditSink(auditSink)
	var notices []string
	compacted, err := w.autoCompactIfNeeded(context.Background(), &Job{
		GuildID:   "g1",
		ChannelID: "ch1",
		UserID:    "u1",
		Username:  "user",
		MessageID: "msg-1",
	}, "", func(msg string) {
		notices = append(notices, msg)
	})
	if !errors.Is(err, errAutoCompactIneffective) {
		t.Fatalf("auto compact error = %v, want ineffective sentinel", err)
	}
	if !compacted {
		t.Fatal("expected auto compact to run")
	}
	joined := strings.Join(notices, "\n")
	if !strings.Contains(joined, "restored session context is still high") || !strings.Contains(joined, "90%") || strings.Contains(joined, "0% →") {
		t.Fatalf("auto compact notices = %#v, want unknown-session ineffective warning", notices)
	}
	events := auditSink.Snapshot()
	if len(events) != 1 || events[0].Type != "agent_auto_compact_ineffective" || events[0].Status != "warning" {
		t.Fatalf("audit events = %+v, want ineffective warning", events)
	}
	if got := events[0].Metadata["unknown_loaded_session"]; got != true {
		t.Fatalf("unknown_loaded_session metadata = %#v, want true", got)
	}
}

func TestAutoCompactRecordsUsage(t *testing.T) {
	L.Load("en")
	store := NewUsageStore(t.TempDir(), "Asia/Taipei", 0)
	agent := &fakeWorkerAgent{
		contextUsage: 98,
		metrics: acp.TurnMetrics{
			TurnDurationMs: 1234,
			ContextUsage:   42,
		},
	}
	w := newWorkerWithEngine("ch1", agent, 1, 30, 1, 1440, nil, "default", acp.DialectOmp.String())
	w.SetUsageStore(store)
	compacted, err := w.autoCompactIfNeeded(context.Background(), &Job{
		GuildID:   "g1",
		ChannelID: "ch1",
		UserID:    "u1",
		Username:  "user",
		MessageID: "msg-1",
	}, "thread-1", nil)
	if err != nil {
		t.Fatalf("auto compact error: %v", err)
	}
	if !compacted {
		t.Fatal("expected auto compact to run")
	}
	records, err := store.readRange(time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("read usage: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("records = %d, want 1", len(records))
	}
	if records[0].Source != "command:auto-compact" || records[0].Status != "success" {
		t.Fatalf("usage source/status = %q/%q, want command:auto-compact/success", records[0].Source, records[0].Status)
	}
	if records[0].ThreadID != "thread-1" || records[0].ContextUsage != 42 || records[0].DurationMs != 1234 {
		t.Fatalf("usage record = %+v, want thread, context, and duration from compact turn", records[0])
	}
}

func TestWorkerFallbackAppendsMetricsFooter(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{
		askResponse: "fallback response",
		metrics: acp.TurnMetrics{
			MeteringUsage:  []acp.MeteringItem{{Value: 0.22, Unit: "credit"}},
			TurnDurationMs: 5000,
			ContextUsage:   11,
		},
	}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")

	w.executeFallback(&Job{
		ChannelID: "ch1",
		MessageID: "m1",
		Prompt:    "hello",
		Session:   ds,
	}, nil)

	reqs, bodies := rt.Snapshot()
	for i, req := range reqs {
		if strings.HasPrefix(req, "PATCH ") && strings.Contains(req, "/channels/ch1/messages/reply-1") {
			if !strings.Contains(bodies[i], "fallback response") {
				t.Fatalf("fallback edit body = %q, want response", bodies[i])
			}
			if !strings.Contains(bodies[i], "⚡ 0.22 credit · 5.0s · ctx 11%") {
				t.Fatalf("fallback edit body = %q, want metrics footer", bodies[i])
			}
			return
		}
	}
	t.Fatalf("expected fallback edit request; requests=%v", reqs)
}

func TestWorkerFallbackMentionsVerifiedRequester(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{askResponse: "mxp.tw，fallback response"}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")

	w.executeFallback(&Job{
		ChannelID: "ch1",
		MessageID: "m1",
		Prompt:    "hello",
		Session:   ds,
		UserID:    "123456789012345678",
		MentionRefs: []discordmention.Ref{
			discordmention.UserRef("123456789012345678", "mxp.tw"),
		},
	}, nil)

	reqs, bodies := rt.Snapshot()
	for i, req := range reqs {
		if strings.HasPrefix(req, "PATCH ") && strings.Contains(req, "/channels/ch1/messages/reply-1") {
			var payload struct {
				Content         string `json:"content"`
				AllowedMentions struct {
					Users []string `json:"users"`
				} `json:"allowed_mentions"`
			}
			if err := json.Unmarshal([]byte(bodies[i]), &payload); err != nil {
				t.Fatalf("fallback payload json: %v\n%s", err, bodies[i])
			}
			if !strings.Contains(payload.Content, "<@123456789012345678>") || strings.Contains(payload.Content, "mxp.tw，") {
				t.Fatalf("fallback content = %q, want requester mention replacing display-name salutation", payload.Content)
			}
			if len(payload.AllowedMentions.Users) != 1 || payload.AllowedMentions.Users[0] != "123456789012345678" {
				t.Fatalf("allowed mentions = %+v, want requester only", payload.AllowedMentions.Users)
			}
			return
		}
	}
	t.Fatalf("expected fallback edit request; requests=%v bodies=%v", reqs, bodies)
}

func TestWorkerFallbackEmptyResponseStillAppendsMetricsFooter(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{
		metrics: acp.TurnMetrics{
			MeteringUsage:  []acp.MeteringItem{{Value: 0.22, Unit: "credit"}},
			TurnDurationMs: 5000,
			ContextUsage:   11,
		},
	}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")

	w.executeFallback(&Job{
		ChannelID: "ch1",
		MessageID: "m1",
		Prompt:    "hello",
		Session:   ds,
	}, nil)

	reqs, bodies := rt.Snapshot()
	for i, req := range reqs {
		if strings.HasPrefix(req, "PATCH ") && strings.Contains(req, "/channels/ch1/messages/reply-1") {
			if !strings.Contains(bodies[i], L.Get("worker.empty_response")) || !strings.Contains(bodies[i], "⚡ 0.22 credit · 5.0s · ctx 11%") {
				t.Fatalf("fallback empty body = %q, want empty response with metrics footer", bodies[i])
			}
			return
		}
	}
	t.Fatalf("expected fallback edit request; requests=%v bodies=%v", reqs, bodies)
}

func TestWorkerFallbackErrorAppendsMetricsFooter(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{
		askErr: context.Canceled,
		metrics: acp.TurnMetrics{
			MeteringUsage:  []acp.MeteringItem{{Value: 0.22, Unit: "credit"}},
			TurnDurationMs: 5000,
			ContextUsage:   11,
		},
	}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")

	w.executeFallback(&Job{
		ChannelID: "ch1",
		MessageID: "m1",
		Prompt:    "hello",
		Session:   ds,
	}, nil)

	reqs, bodies := rt.Snapshot()
	for i, req := range reqs {
		if strings.HasPrefix(req, "PATCH ") && strings.Contains(req, "/channels/ch1/messages/reply-1") {
			if !strings.Contains(bodies[i], "❌") || !strings.Contains(bodies[i], "⚡ 0.22 credit · 5.0s · ctx 11%") {
				t.Fatalf("fallback error body = %q, want error with metrics footer", bodies[i])
			}
			return
		}
	}
	t.Fatalf("expected fallback error edit request; requests=%v bodies=%v", reqs, bodies)
}

func TestWorkerFallbackTimeoutAbortsAgentAndAuditsTerminalState(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{askWaitForContext: true}
	sink := &recordingAuditSink{}
	w := newWorker("ch1", agent, 1, 1, 1, 1440, nil, "")
	w.escalationGrace = time.Minute
	w.SetAuditSink(sink)

	w.executeFallback(&Job{
		ChannelID: "ch1",
		MessageID: "m1",
		Prompt:    "hello",
		Session:   ds,
	}, nil)

	if agent.AbortCalls() != 1 {
		t.Fatalf("abort calls = %d, want 1", agent.AbortCalls())
	}
	_, bodies := rt.Snapshot()
	var timeoutReply bool
	for _, body := range bodies {
		if strings.Contains(body, L.Getf("worker.timeout", 1)) {
			timeoutReply = true
		}
	}
	if !timeoutReply {
		t.Fatalf("missing fallback timeout reply; bodies=%v", bodies)
	}

	var failed, response int
	for _, evt := range sink.Snapshot() {
		switch evt.Type {
		case "agent_job_failed":
			failed++
			if evt.Metadata["reason"] != "timeout" {
				t.Fatalf("terminal reason = %#v, want timeout; event=%+v", evt.Metadata["reason"], evt)
			}
		case "agent_response_sent":
			response++
		}
	}
	if failed != 1 || response != 1 {
		t.Fatalf("terminal audit counts failed=%d response=%d, want 1/1; events=%+v", failed, response, sink.Snapshot())
	}
}

func TestWorkerInlineAuditStoresPureResponseWithoutMetricsFooter(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{metrics: acp.TurnMetrics{
		MeteringUsage:  []acp.MeteringItem{{Value: 0.22, Unit: "credit"}},
		TurnDurationMs: 5000,
		ContextUsage:   11,
	}}
	sink := &recordingAuditSink{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "model-1")
	w.SetAuditSink(sink)

	w.executeInline(&Job{
		ChannelID:    "ch1",
		MessageID:    "m1",
		Prompt:       "hello",
		Session:      ds,
		DeliveryMode: DeliveryInline,
	})
	cb := agent.Callbacks()
	cb.OnComplete("final response", nil)

	for _, evt := range sink.Snapshot() {
		if evt.Type == "agent_response_sent" {
			if evt.Content != "final response" {
				t.Fatalf("audit response content = %q, want pure response", evt.Content)
			}
			if evt.Metadata["credits"] != float64(0.22) {
				t.Fatalf("audit metadata credits = %#v, want 0.22", evt.Metadata["credits"])
			}
			return
		}
	}
	t.Fatal("expected agent_response_sent audit event")
}

func TestWorkerInlineSendFailureAuditsError(t *testing.T) {
	L.Load("en")
	ds := testDiscordSession(failingRoundTripper{})
	agent := &fakeWorkerAgent{}
	sink := &recordingAuditSink{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "model-1")
	w.SetAuditSink(sink)

	w.executeInline(&Job{
		ChannelID:    "ch1",
		MessageID:    "m1",
		Prompt:       "hello",
		Session:      ds,
		DeliveryMode: DeliveryInline,
	})
	cb := agent.Callbacks()
	cb.OnComplete("final response", nil)

	var failed bool
	for _, evt := range sink.Snapshot() {
		if evt.Type == "agent_response_sent" && evt.Status == "success" {
			t.Fatalf("unexpected success audit for failed Discord send: %+v", evt)
		}
		if evt.Type == "agent_job_failed" && evt.Status == "error" {
			if evt.Metadata["delivery_error"] == "" {
				t.Fatalf("delivery error metadata missing: %+v", evt.Metadata)
			}
			failed = true
		}
	}
	if !failed {
		t.Fatal("expected agent_job_failed audit event")
	}
}

func TestWorkerAuditJobEventUsesThreadAsTargetWhenPresent(t *testing.T) {
	sink := &recordingAuditSink{}
	w := newWorker("ch1", &fakeWorkerAgent{}, 1, 30, 1, 1440, nil, "model-1")
	w.SetAuditSink(sink)

	w.auditJobEvent("agent_tool_call", &Job{
		GuildID:   "guild-1",
		ChannelID: "ch1",
		MessageID: "msg-1",
		UserID:    "user-1",
		Username:  "alice",
		Source:    "message",
	}, "thread-1", "", map[string]any{"tool_call_id": "tool-1"})

	events := sink.Snapshot()
	if len(events) != 1 {
		t.Fatalf("audit events = %d, want 1", len(events))
	}
	evt := events[0]
	if evt.TargetID != "thread-1" || evt.ThreadID != "thread-1" || evt.ChannelID != "ch1" {
		t.Fatalf("audit target fields = target:%q thread:%q channel:%q, want thread/thread/channel", evt.TargetID, evt.ThreadID, evt.ChannelID)
	}
	if evt.ParentChannelID != "ch1" {
		t.Fatalf("parent channel = %q, want ch1", evt.ParentChannelID)
	}
}

func TestWorkerInlineAuditRecordsToolEvents(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{}
	sink := &recordingAuditSink{}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "model-1")
	w.SetAuditSink(sink)

	w.executeInline(&Job{
		GuildID:      "guild-1",
		ChannelID:    "ch1",
		MessageID:    "m1",
		Prompt:       "hello",
		Session:      ds,
		UserID:       "user-1",
		Username:     "alice",
		Source:       "message",
		DeliveryMode: DeliveryInline,
	})
	cb := agent.Callbacks()
	cb.OnToolCall(acp.ToolCallEvent{Kind: "execute", Title: "Run tests", ToolCallID: "tool-1"})
	cb.OnToolResult(acp.ToolCallEvent{Kind: "execute", Title: "Run tests", ToolCallID: "tool-1", Status: "completed"})
	cb.OnComplete("done", nil)

	var sawCall, sawResult bool
	for _, evt := range sink.Snapshot() {
		switch evt.Type {
		case "agent_tool_call":
			sawCall = true
			if evt.TargetID != "ch1" || evt.Metadata["tool_call_id"] != "tool-1" || evt.Metadata["title"] != "Run tests" {
				t.Fatalf("tool call audit event = %+v", evt)
			}
		case "agent_tool_result":
			sawResult = true
			if evt.TargetID != "ch1" || evt.Status != "completed" || evt.Metadata["tool_call_id"] != "tool-1" {
				t.Fatalf("tool result audit event = %+v", evt)
			}
		}
	}
	if !sawCall || !sawResult {
		t.Fatalf("saw call/result = %v/%v; events=%+v", sawCall, sawResult, sink.Snapshot())
	}
}

func TestWorkerAuditEventsUseActiveAgentCurrentModel(t *testing.T) {
	sink := &recordingAuditSink{}
	w := newWorkerWithEngine("ch1", &fakeWorkerAgent{currentModel: "openai-codex/gpt-5.5"}, 1, 30, 1, 1440, nil, "default", acp.DialectOmp.String())
	w.SetAuditSink(sink)

	w.auditJobEvent("agent_job_completed", &Job{
		GuildID:   "guild-1",
		ChannelID: "ch1",
		MessageID: "m1",
		UserID:    "user-1",
		Username:  "alice",
		Source:    "message",
	}, "", "success", nil)

	events := sink.Snapshot()
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	if events[0].Model != "openai-codex/gpt-5.5" {
		t.Fatalf("event model = %q, want active agent current model", events[0].Model)
	}
}

func TestWorkerInlineLoggerStoresResponseWithoutMetricsFooter(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	ds := testDiscordSession(rt)
	logger := NewChatLogger(t.TempDir())
	defer logger.Close()
	agent := &fakeWorkerAgent{metrics: acp.TurnMetrics{
		MeteringUsage:  []acp.MeteringItem{{Value: 0.22, Unit: "credit"}},
		TurnDurationMs: 5000,
		ContextUsage:   11,
	}}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, logger, "model-1")

	w.executeInline(&Job{
		ChannelID:    "ch1",
		MessageID:    "m1",
		Prompt:       "hello",
		Session:      ds,
		DeliveryMode: DeliveryInline,
	})
	cb := agent.Callbacks()
	cb.OnComplete("final response", nil)

	history := logger.RecentHistory("ch1", 10)
	var assistantEntries []ChatEntry
	for _, entry := range history {
		if entry.Role == "assistant" {
			assistantEntries = append(assistantEntries, entry)
		}
	}
	if len(assistantEntries) != 1 {
		t.Fatalf("assistant history len = %d, want 1; history=%+v", len(assistantEntries), history)
	}
	if assistantEntries[0].Content != "final response" {
		t.Fatalf("assistant history content = %q, want response without metrics footer", assistantEntries[0].Content)
	}
}

func TestWorkerScheduleInterruptEscalationSendsInterruptAfterGrace(t *testing.T) {
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 1, 1, 1, 1440, nil, "")
	w.stopGrace = 200 * time.Millisecond

	_, cancel := context.WithCancel(context.Background())
	w.cancelMu.Lock()
	w.cancelFn = cancel
	w.currentJobID = "m1"
	w.currentJobSeq = 1
	w.currentJobActive = true
	w.cancelMu.Unlock()

	if !w.scheduleInterruptEscalation(1, 5*time.Millisecond, "test timeout") {
		t.Fatal("scheduleInterruptEscalation returned false for active job")
	}

	deadline := time.After(200 * time.Millisecond)
	for {
		if got := agent.InterruptCalls(); got == 1 {
			return
		} else if got > 1 {
			t.Fatalf("interrupt calls = %d, want 1", got)
		}
		select {
		case <-deadline:
			t.Fatalf("interrupt calls = %d, want 1", agent.InterruptCalls())
		default:
			time.Sleep(time.Millisecond)
		}
	}
}

func TestWorkerScheduleInterruptEscalationAbortsAgentIfStillActiveAfterInterrupt(t *testing.T) {
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 1, 1, 1, 1440, nil, "")
	w.stopGrace = 5 * time.Millisecond

	_, cancel := context.WithCancel(context.Background())
	w.cancelMu.Lock()
	w.cancelFn = cancel
	w.currentJobID = "m1"
	w.currentJobSeq = 1
	w.currentJobActive = true
	w.cancelMu.Unlock()

	if !w.scheduleInterruptEscalation(1, 5*time.Millisecond, "test timeout") {
		t.Fatal("scheduleInterruptEscalation returned false for active job")
	}

	deadline := time.After(200 * time.Millisecond)
	for {
		if got := agent.AbortCalls(); got == 1 {
			if ic := agent.InterruptCalls(); ic != 1 {
				t.Fatalf("interrupt calls = %d, want 1 before abort", ic)
			}
			return
		} else if got > 1 {
			t.Fatalf("abort calls = %d, want 1", got)
		}
		select {
		case <-deadline:
			t.Fatalf("abort calls = %d, want 1", agent.AbortCalls())
		default:
			time.Sleep(time.Millisecond)
		}
	}
}

func TestWorkerScheduleInterruptEscalationSkipsAbortAfterJobClears(t *testing.T) {
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 1, 1, 1, 1440, nil, "")
	w.stopGrace = 20 * time.Millisecond

	_, cancel := context.WithCancel(context.Background())
	w.cancelMu.Lock()
	w.cancelFn = cancel
	w.currentJobID = "m1"
	w.currentJobSeq = 1
	w.currentJobActive = true
	w.cancelMu.Unlock()

	if !w.scheduleInterruptEscalation(1, 5*time.Millisecond, "test timeout") {
		t.Fatal("scheduleInterruptEscalation returned false for active job")
	}

	deadline := time.After(200 * time.Millisecond)
	for {
		if got := agent.InterruptCalls(); got == 1 {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("interrupt calls = %d, want 1", agent.InterruptCalls())
		default:
			time.Sleep(time.Millisecond)
		}
	}

	w.cancelMu.Lock()
	w.cancelFn = nil
	w.currentJobActive = false
	w.cancelMu.Unlock()

	time.Sleep(50 * time.Millisecond)
	if got := agent.AbortCalls(); got != 0 {
		t.Fatalf("abort calls = %d, want 0 (job already cleared)", got)
	}
}

func TestWorkerScheduleInterruptEscalationSkipsInterruptAfterJobClears(t *testing.T) {
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 1, 1, 1, 1440, nil, "")

	_, cancel := context.WithCancel(context.Background())
	w.cancelMu.Lock()
	w.cancelFn = cancel
	w.currentJobID = "m1"
	w.currentJobSeq = 1
	w.currentJobActive = true
	w.cancelMu.Unlock()

	if !w.scheduleInterruptEscalation(1, 20*time.Millisecond, "test timeout") {
		t.Fatal("scheduleInterruptEscalation returned false for active job")
	}

	w.cancelMu.Lock()
	w.cancelFn = nil
	w.currentJobActive = false
	w.cancelMu.Unlock()

	time.Sleep(50 * time.Millisecond)
	if got := agent.InterruptCalls(); got != 0 {
		t.Fatalf("interrupt calls = %d, want 0 (job already cleared)", got)
	}
}

func TestWorkerTimeoutAndManualInterruptSharePendingEscalation(t *testing.T) {
	agent := &fakeWorkerAgent{}
	w := newWorker("ch1", agent, 1, 1, 1, 1440, nil, "")
	w.stopGrace = 200 * time.Millisecond

	_, cancel := context.WithCancel(context.Background())
	w.cancelMu.Lock()
	w.cancelFn = cancel
	w.currentJobID = "m1"
	w.currentJobSeq = 1
	w.currentJobActive = true
	w.cancelMu.Unlock()

	agent.CancelPrompt()
	if !w.scheduleInterruptEscalation(1, 20*time.Millisecond, "timeout cancel ineffective") {
		t.Fatal("timeout escalation was not scheduled")
	}
	if !w.InterruptCurrent(20 * time.Millisecond) {
		t.Fatal("InterruptCurrent returned false for active job")
	}

	time.Sleep(50 * time.Millisecond)
	if got := agent.CancelCalls(); got != 2 {
		t.Fatalf("cancel calls = %d, want 2 (timeout cancel plus manual cancel)", got)
	}
	if got := agent.InterruptCalls(); got != 1 {
		t.Fatalf("interrupt calls = %d, want 1 shared escalation", got)
	}
}

func TestWorkerInlineAppendsStopReasonNoticeOnMaxTokens(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{stopReason: acp.StopMaxTokens}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")

	w.executeInline(&Job{
		ChannelID:    "ch1",
		MessageID:    "m1",
		Prompt:       "hello",
		Session:      ds,
		DeliveryMode: DeliveryInline,
	})
	cb := agent.Callbacks()
	if cb.OnComplete == nil {
		t.Fatal("expected inline callbacks to be registered")
	}
	cb.OnComplete("partial answer", nil)

	reqs, bodies := rt.Snapshot()
	want := L.Get("worker.stop_max_tokens")
	found := false
	for i, req := range reqs {
		if strings.HasPrefix(req, "POST /api/") && strings.HasSuffix(req, "/channels/ch1/messages") {
			if strings.Contains(bodies[i], want) && strings.Contains(bodies[i], "partial answer") {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("expected final reply to contain stopReason notice %q and response; requests=%v bodies=%v", want, reqs, bodies)
	}
}

func TestWorkerInlineNoStopReasonNoticeOnEndTurn(t *testing.T) {
	L.Load("en")
	rt := &recordingRoundTripper{}
	ds := testDiscordSession(rt)
	agent := &fakeWorkerAgent{stopReason: acp.StopEndTurn}
	w := newWorker("ch1", agent, 1, 30, 1, 1440, nil, "")

	w.executeInline(&Job{
		ChannelID:    "ch1",
		MessageID:    "m1",
		Prompt:       "hello",
		Session:      ds,
		DeliveryMode: DeliveryInline,
	})
	cb := agent.Callbacks()
	cb.OnComplete("clean answer", nil)

	_, bodies := rt.Snapshot()
	for _, b := range bodies {
		if strings.Contains(b, L.Get("worker.stop_max_tokens")) ||
			strings.Contains(b, L.Get("worker.stop_refusal")) {
			t.Fatalf("end_turn should not append any stop reason notice; body=%q", b)
		}
	}
}

func TestFormatSubagentProgress(t *testing.T) {
	L.Load("en")
	if got := FormatSubagentProgress(acp.SubagentState{}); got != "" {
		t.Fatalf("no activity should yield empty string, got %q", got)
	}
	state := acp.SubagentState{
		Subagents:     []acp.SubagentEntry{{Name: "research-a", Status: "running"}, {}},
		PendingStages: []acp.SubagentEntry{{Name: "combine"}},
	}
	got := FormatSubagentProgress(state)
	if got == "" {
		t.Fatal("expected non-empty progress for active state")
	}
	if !strings.Contains(got, "research-a") || !strings.Contains(got, "running") {
		t.Fatalf("progress should include best-effort entry name/status: %q", got)
	}
}

func TestCompactToolStartMessageWithLocations(t *testing.T) {
	line10 := 10
	line42 := 42
	evt := acp.ToolCallEvent{
		Kind:  "edit",
		Title: "Editing files",
		Locations: []acp.ToolCallLocation{
			{Path: "src/main.go", Line: &line10},
			{Path: "src/handler.go", Line: &line42},
		},
	}
	got := CompactToolStartMessage("✏️", evt)
	if !strings.Contains(got, "src/main.go:10") {
		t.Fatalf("expected location with line number, got %q", got)
	}
	if !strings.Contains(got, "src/handler.go:42") {
		t.Fatalf("expected second location, got %q", got)
	}
	if !strings.Contains(got, "📁") {
		t.Fatalf("expected folder emoji, got %q", got)
	}
}

func TestCompactToolStartMessageLocationsNoLine(t *testing.T) {
	evt := acp.ToolCallEvent{
		Kind:  "read",
		Title: "Reading file",
		Locations: []acp.ToolCallLocation{
			{Path: "README.md"},
		},
	}
	got := CompactToolStartMessage("📖", evt)
	if !strings.Contains(got, "README.md") {
		t.Fatalf("expected path without line, got %q", got)
	}
	if strings.Contains(got, "README.md:") {
		t.Fatalf("should not have colon when line is nil, got %q", got)
	}
}

func TestCompactToolStartMessageNormalizesURLLikeLocations(t *testing.T) {
	line301 := 301
	evt := acp.ToolCallEvent{
		Kind:  "read",
		Title: "Reading repository metadata",
		Locations: []acp.ToolCallLocation{
			{Path: "/Users/chun/Projects/https:/api.github.com/repos/nczz/kiro-discord-bot", Line: &line301},
			{Path: "/Users/chun/Projects/https:/raw.githubusercontent.com/nczz/kiro-discord-bot/main/README.md"},
		},
	}
	got := CompactToolStartMessage("📖", evt)
	if strings.Contains(got, "/Users/chun/Projects/https:/") {
		t.Fatalf("location should not expose fake local URL path, got %q", got)
	}
	if !strings.Contains(got, "https://api.github.com/repos/nczz/kiro-discord-bot:301") {
		t.Fatalf("expected normalized GitHub API URL with line, got %q", got)
	}
	if !strings.Contains(got, "https://raw.githubusercontent.com/nczz/kiro-discord-bot/main/README.md") {
		t.Fatalf("expected normalized raw GitHub URL, got %q", got)
	}
}

func TestDisplayToolLocationPathNormalizesHTTPURLLikePath(t *testing.T) {
	got := displayToolLocationPath("/tmp/http:/example.com/resource", "/tmp")
	if got != "http://example.com/resource" {
		t.Fatalf("normalized path = %q, want http URL", got)
	}
}

func TestFormatToolLocationsStripsDisplayCWD(t *testing.T) {
	line12 := 12
	got := FormatToolLocations([]acp.ToolCallLocation{
		{Path: "/Users/chun/Projects/kiro-discord-bot/channel/worker.go", Line: &line12},
	}, true, "/Users/chun/Projects")
	if strings.Contains(got, "/Users/chun/Projects") {
		t.Fatalf("location should strip display cwd, got %q", got)
	}
	if !strings.Contains(got, "`kiro-discord-bot/channel/worker.go:12`") {
		t.Fatalf("location should keep cwd-relative suffix, got %q", got)
	}
}

func TestFormatToolLocationsKeepsOutsideCWDPath(t *testing.T) {
	got := FormatToolLocations([]acp.ToolCallLocation{
		{Path: "/var/log/system.log"},
	}, true, "/Users/chun/Projects")
	if !strings.Contains(got, "`/var/log/system.log`") {
		t.Fatalf("outside cwd path should remain absolute, got %q", got)
	}
}

func TestFormatToolLocationsNormalizesURLBeforeStrippingCWD(t *testing.T) {
	got := FormatToolLocations([]acp.ToolCallLocation{
		{Path: "/Users/chun/Projects/https:/api.github.com/repos/nczz/kiro-discord-bot"},
	}, false, "/Users/chun/Projects")
	if strings.Contains(got, "/Users/chun/Projects") {
		t.Fatalf("url-like location should not expose cwd, got %q", got)
	}
	if !strings.Contains(got, "https://api.github.com/repos/nczz/kiro-discord-bot") {
		t.Fatalf("url-like location should normalize to URL, got %q", got)
	}
}

func TestFormatToolLocationsBoundsAndEscapesFullMode(t *testing.T) {
	line1 := 1
	got := FormatToolLocations([]acp.ToolCallLocation{
		{Path: "a`tick.go", Line: &line1},
		{Path: "b.go", Line: &line1},
		{Path: "c.go", Line: &line1},
		{Path: "d.go", Line: &line1},
	}, true)
	if !strings.Contains(got, "`a'tick.go:1`") {
		t.Fatalf("expected inline-code-safe first location, got %q", got)
	}
	if strings.Contains(got, "d.go") {
		t.Fatalf("should not include fourth location, got %q", got)
	}
	if !strings.Contains(got, "...") {
		t.Fatalf("expected truncation marker, got %q", got)
	}
}

func TestCompactToolStartMessageLocationsTruncated(t *testing.T) {
	line1 := 1
	evt := acp.ToolCallEvent{
		Kind:  "edit",
		Title: "Editing many files",
		Locations: []acp.ToolCallLocation{
			{Path: "a.go", Line: &line1},
			{Path: "b.go", Line: &line1},
			{Path: "c.go", Line: &line1},
			{Path: "d.go", Line: &line1},
			{Path: "e.go", Line: &line1},
		},
	}
	got := CompactToolStartMessage("✏️", evt)
	if !strings.Contains(got, "...") {
		t.Fatalf("expected ellipsis for >3 locations, got %q", got)
	}
	if strings.Contains(got, "d.go") {
		t.Fatalf("should not show 4th location, got %q", got)
	}
}

func TestFormatToolOutputBlockSanitizesFenceAndBoundsOutput(t *testing.T) {
	got := FormatToolOutputBlock("before\n```\nafter", 20)
	if strings.Count(got, "```") != 2 {
		t.Fatalf("output block should only contain wrapper fences, got %q", got)
	}
	if strings.Contains(got, "before\n```\nafter") {
		t.Fatalf("raw fence should be sanitized, got %q", got)
	}
	if len(got) > 32 {
		t.Fatalf("output block unexpectedly long: len=%d got=%q", len(got), got)
	}
}

func TestFormatToolFailureMessageSanitizesRawOutput(t *testing.T) {
	got := FormatToolFailureMessage("Failed **tool**", "bad\n```\nspoof", 100)
	if strings.Contains(got, "**tool**") {
		t.Fatalf("title markdown should be escaped, got %q", got)
	}
	if strings.Count(got, "```") != 2 {
		t.Fatalf("failure output should only contain wrapper fences, got %q", got)
	}
}

func TestFormatSubagentProgressWithDescription(t *testing.T) {
	L.Load("en")
	state := acp.SubagentState{
		Subagents: []acp.SubagentEntry{
			{Name: "impl-agent", Status: "running", Description: "implementing auth module"},
		},
		PendingStages: []acp.SubagentEntry{},
	}
	got := FormatSubagentProgress(state)
	if !strings.Contains(got, "implementing auth module") {
		t.Fatalf("expected description in progress, got %q", got)
	}
	if !strings.Contains(got, "—") {
		t.Fatalf("expected em dash separator, got %q", got)
	}
}

func TestFormatSubagentProgressWithoutDescription(t *testing.T) {
	L.Load("en")
	state := acp.SubagentState{
		Subagents: []acp.SubagentEntry{
			{Name: "test-agent", Status: "done"},
		},
		PendingStages: []acp.SubagentEntry{},
	}
	got := FormatSubagentProgress(state)
	if strings.Contains(got, "—") {
		t.Fatalf("should not have em dash when description is empty, got %q", got)
	}
}

func TestFormatPlanUpdateEmpty(t *testing.T) {
	L.Load("en")
	got := FormatPlanUpdate(acp.PlanState{})
	if got != "" {
		t.Fatalf("empty plan should yield empty string, got %q", got)
	}
}

func TestFormatPlanUpdateChecklist(t *testing.T) {
	L.Load("en")
	state := acp.PlanState{
		Entries: []acp.PlanEntry{
			{Text: "Research API docs", Done: true},
			{Text: "Implement handler", Active: true},
			{Text: "Write tests"},
		},
	}
	got := FormatPlanUpdate(state)
	if got == "" {
		t.Fatal("expected non-empty plan output")
	}
	if !strings.Contains(got, "✅ Research API docs") {
		t.Fatalf("expected done entry with checkmark, got %q", got)
	}
	if !strings.Contains(got, "▶️ Implement handler") {
		t.Fatalf("expected active entry with play icon, got %q", got)
	}
	if !strings.Contains(got, "⬜ Write tests") {
		t.Fatalf("expected pending entry with empty box, got %q", got)
	}
	if !strings.Contains(got, "📋") {
		t.Fatalf("expected plan header, got %q", got)
	}
}

func TestFormatPlanUpdateEscapesMarkdown(t *testing.T) {
	L.Load("en")
	state := acp.PlanState{
		Entries: []acp.PlanEntry{
			{Text: "Fix **bold** issue", Done: false},
		},
	}
	got := FormatPlanUpdate(state)
	if strings.Contains(got, "**bold**") {
		t.Fatalf("markdown should be escaped, got %q", got)
	}
	if !strings.Contains(got, "\\*\\*bold\\*\\*") {
		t.Fatalf("expected escaped markdown, got %q", got)
	}
}

func TestFormatPlanUpdateBoundsLongPlans(t *testing.T) {
	L.Load("en")
	entries := make([]acp.PlanEntry, 0, 60)
	for i := 0; i < 60; i++ {
		entries = append(entries, acp.PlanEntry{Text: strings.Repeat("very long step ", 30)})
	}
	got := FormatPlanUpdate(acp.PlanState{Entries: entries})
	if len(got) > 1900+len("\n...") {
		t.Fatalf("plan update too long: len=%d", len(got))
	}
	if !strings.Contains(got, "...") {
		t.Fatalf("bounded plan should include truncation marker, got %q", got)
	}
}
