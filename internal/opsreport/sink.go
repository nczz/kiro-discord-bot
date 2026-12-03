package opsreport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/nczz/kiro-discord-bot/internal/discordfmt"
	"github.com/nczz/kiro-discord-bot/internal/textutil"
	L "github.com/nczz/kiro-discord-bot/locale"
)

const maxResponseBody = 64 * 1024

type Sink interface {
	Deliver(context.Context, Report) (DeliveryResult, error)
}

type DeliveryResult struct {
	StatusCode     int
	PartsDelivered int
}

type DeliveryError struct {
	Code       string
	StatusCode int
	Retryable  bool
	RetryAfter time.Duration
	cause      error
}

func (e *DeliveryError) Error() string {
	if e == nil {
		return "ops report delivery failed"
	}
	if e.StatusCode > 0 {
		return fmt.Sprintf("ops report delivery failed: %s (HTTP %d)", e.Code, e.StatusCode)
	}
	return "ops report delivery failed: " + e.Code
}

func (e *DeliveryError) Unwrap() error { return e.cause }

type WebhookSink struct {
	config Config
	client *http.Client
}

func NewWebhookSink(config Config) (*WebhookSink, error) {
	config = config.Normalized()
	if err := config.Validate(); err != nil {
		return nil, err
	}
	client := &http.Client{
		Timeout: config.Timeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return &WebhookSink{config: config, client: client}, nil
}

func newWebhookSinkWithClient(config Config, client *http.Client) (*WebhookSink, error) {
	config = config.Normalized()
	if err := config.Validate(); err != nil {
		return nil, err
	}
	if client == nil {
		return nil, errors.New("HTTP client is required")
	}
	return &WebhookSink{config: config, client: client}, nil
}

func (s *WebhookSink) Deliver(ctx context.Context, report Report) (DeliveryResult, error) {
	if s == nil || s.client == nil {
		return DeliveryResult{}, &DeliveryError{Code: "not_configured"}
	}
	switch s.config.Transport {
	case TransportDiscordWebhook:
		return s.deliverDiscord(ctx, report)
	case TransportHTTPWebhook:
		body, err := json.Marshal(report)
		if err != nil {
			return DeliveryResult{}, &DeliveryError{Code: "encode_payload", cause: err}
		}
		return s.post(ctx, s.config.Endpoint, body, "application/json", s.config.BearerToken)
	default:
		return DeliveryResult{}, &DeliveryError{Code: "unsupported_transport"}
	}
}

func (s *WebhookSink) deliverDiscord(ctx context.Context, report Report) (DeliveryResult, error) {
	endpoint, err := url.Parse(s.config.Endpoint)
	if err != nil {
		return DeliveryResult{}, &DeliveryError{Code: "invalid_endpoint", cause: err}
	}
	query := endpoint.Query()
	query.Set("wait", "true")
	endpoint.RawQuery = query.Encode()

	parts := renderDiscordReport(report)
	result := DeliveryResult{}
	for i, part := range parts {
		if len(parts) > 1 {
			part = discordfmt.WithPartPrefix(part, i, len(parts))
		}
		payload := struct {
			Content         string `json:"content"`
			Username        string `json:"username,omitempty"`
			AllowedMentions struct {
				Parse []string `json:"parse"`
			} `json:"allowed_mentions"`
		}{Content: part, Username: s.config.DisplayName}
		payload.AllowedMentions.Parse = []string{}
		body, marshalErr := json.Marshal(payload)
		if marshalErr != nil {
			return result, &DeliveryError{Code: "encode_payload", cause: marshalErr}
		}
		partResult, postErr := s.post(ctx, endpoint.String(), body, "application/json", "")
		if postErr != nil {
			return result, postErr
		}
		result.StatusCode = partResult.StatusCode
		result.PartsDelivered++
	}
	return result, nil
}

func (s *WebhookSink) post(ctx context.Context, endpoint string, body []byte, contentType, bearer string) (DeliveryResult, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return DeliveryResult{}, &DeliveryError{Code: "create_request", cause: err}
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("User-Agent", "kiro-discord-bot-ops-report/1")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return DeliveryResult{}, &DeliveryError{Code: "network", Retryable: true, cause: err}
	}
	defer resp.Body.Close()
	responseBody, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody))
	if readErr != nil {
		return DeliveryResult{StatusCode: resp.StatusCode}, &DeliveryError{Code: "read_response", StatusCode: resp.StatusCode, Retryable: true, cause: readErr}
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return DeliveryResult{StatusCode: resp.StatusCode, PartsDelivered: 1}, nil
	}
	retryable := resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode == http.StatusTooEarly || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
	code := "http_rejected"
	if retryable {
		code = "http_retryable"
	}
	return DeliveryResult{StatusCode: resp.StatusCode}, &DeliveryError{
		Code:       code,
		StatusCode: resp.StatusCode,
		Retryable:  retryable,
		RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After"), responseBody),
	}
}

func parseRetryAfter(header string, body []byte) time.Duration {
	header = strings.TrimSpace(header)
	if header != "" {
		if seconds, err := strconv.ParseFloat(header, 64); err == nil && seconds >= 0 {
			return time.Duration(seconds * float64(time.Second))
		}
		if when, err := http.ParseTime(header); err == nil {
			if wait := time.Until(when); wait > 0 {
				return wait
			}
		}
	}
	var payload struct {
		RetryAfter float64 `json:"retry_after"`
	}
	if json.Unmarshal(body, &payload) == nil && payload.RetryAfter > 0 {
		return time.Duration(payload.RetryAfter * float64(time.Second))
	}
	return 0
}

func renderDiscordReport(report Report) []string {
	var sb strings.Builder
	sb.WriteString(L.Getf("ops_report.title", report.DisplayName) + "\n")
	sb.WriteString(L.Getf("ops_report.generated", report.GeneratedAt.Format("2006-01-02 15:04:05"), report.Timezone) + "\n")
	sb.WriteString(L.Getf("ops_report.runtime", report.BotVersion, textutil.FormatUptime(time.Duration(report.UptimeSeconds)*time.Second), localizedState("ops_report.gateway.", report.Runtime.GatewayStatus)) + "\n")
	sb.WriteString(L.Getf("ops_report.agents", report.Runtime.ActiveChannelAgents, report.Runtime.ActiveThreadAgents, report.Runtime.BusyWorkers, report.Runtime.QueuedJobs) + "\n")
	sb.WriteString(L.Getf("ops_report.usage_db", localizedState("ops_report.usage_db.", report.Runtime.UsageDatabaseStatus)) + "\n")
	appendDiscordWindow(&sb, "ops_report.window.day", report.Usage.DayToDate)
	appendDiscordWindow(&sb, "ops_report.window.week", report.Usage.WeekToDate)
	appendDiscordWindow(&sb, "ops_report.window.month", report.Usage.MonthToDate)
	if buckets := formatBuckets(report.Usage.MonthEngines); buckets != "" {
		sb.WriteString(L.Getf("ops_report.month_engines", buckets) + "\n")
	}
	if buckets := formatBuckets(report.Usage.MonthSources); buckets != "" {
		sb.WriteString(L.Getf("ops_report.month_sources", buckets) + "\n")
	}
	sb.WriteString(L.Getf("ops_report.event_id", report.EventID))
	return discordfmt.Split(sb.String(), 2000)
}

func appendDiscordWindow(sb *strings.Builder, labelKey string, window WindowStats) {
	sb.WriteString("\n" + L.Get(labelKey) + "\n")
	sb.WriteString(L.Getf("ops_report.window.summary", window.Turns, window.Users, window.Targets, window.SuccessTurns, window.ErrorTurns, window.OtherTurns) + "\n")
	sb.WriteString(L.Getf("ops_report.window.metering", window.Credits, window.CostUSD, window.MeteredTurns, window.Turns, time.Duration(window.DurationMS)*time.Millisecond) + "\n")
}

func formatBuckets(buckets []Bucket) string {
	if len(buckets) == 0 {
		return ""
	}
	parts := make([]string, 0, len(buckets))
	for _, bucket := range buckets {
		name := strings.TrimSpace(bucket.Name)
		if name == "" {
			name = "unknown"
		}
		parts = append(parts, fmt.Sprintf("%s=%d", name, bucket.Turns))
	}
	return strings.Join(parts, ", ")
}

func localizedState(prefix, value string) string {
	key := prefix + strings.TrimSpace(value)
	translated := L.Get(key)
	if translated == key {
		return L.Get(prefix + "unknown")
	}
	return translated
}
