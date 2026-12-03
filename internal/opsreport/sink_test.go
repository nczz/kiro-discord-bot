package opsreport

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	L "github.com/nczz/kiro-discord-bot/locale"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestHTTPWebhookDeliversCanonicalReportWithBearer(t *testing.T) {
	var got Report
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("Authorization") != "Bearer secret" {
			t.Fatalf("Authorization = %q", req.Header.Get("Authorization"))
		}
		if err := json.NewDecoder(req.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		return &http.Response{StatusCode: http.StatusAccepted, Body: io.NopCloser(strings.NewReader("ok")), Header: make(http.Header)}, nil
	})}
	sink, err := newWebhookSinkWithClient(Config{Transport: TransportHTTPWebhook, Endpoint: "https://collector.example/reports", DisplayName: "deployment", BearerToken: "secret"}, client)
	if err != nil {
		t.Fatal(err)
	}
	report := Report{SchemaVersion: SchemaVersion, EventID: "event-1", DisplayName: "deployment"}
	result, err := sink.Deliver(context.Background(), report)
	if err != nil {
		t.Fatal(err)
	}
	if result.StatusCode != http.StatusAccepted || got.EventID != report.EventID || got.DisplayName != report.DisplayName {
		t.Fatalf("result/report = %+v / %+v", result, got)
	}
}

func TestDiscordWebhookUsesWaitAndDisablesMentions(t *testing.T) {
	L.Load("en")
	var body map[string]any
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Query().Get("wait") != "true" {
			t.Fatalf("wait = %q", req.URL.Query().Get("wait"))
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"id":"1"}`)), Header: make(http.Header)}, nil
	})}
	sink, err := newWebhookSinkWithClient(Config{Transport: TransportDiscordWebhook, Endpoint: "https://discord.com/api/webhooks/123/token", DisplayName: "deployment"}, client)
	if err != nil {
		t.Fatal(err)
	}
	report := Report{SchemaVersion: SchemaVersion, EventID: "event-1", DisplayName: "deployment", GeneratedAt: time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC), Timezone: "UTC", BotVersion: "v1", Runtime: RuntimeStats{GatewayStatus: "healthy", UsageDatabaseStatus: "healthy"}}
	if _, err := sink.Deliver(context.Background(), report); err != nil {
		t.Fatal(err)
	}
	allowed, ok := body["allowed_mentions"].(map[string]any)
	if !ok {
		t.Fatalf("allowed_mentions = %#v", body["allowed_mentions"])
	}
	parse, ok := allowed["parse"].([]any)
	if !ok || len(parse) != 0 {
		t.Fatalf("allowed_mentions.parse = %#v", allowed["parse"])
	}
	content, _ := body["content"].(string)
	if !strings.Contains(content, "deployment") || !strings.Contains(content, "event-1") {
		t.Fatalf("content = %q", content)
	}
}

func TestWebhookClassifiesRetryableResponse(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{"Retry-After": []string{"2.5"}}, Body: io.NopCloser(strings.NewReader(`{"retry_after":2.5}`))}, nil
	})}
	sink, err := newWebhookSinkWithClient(Config{Transport: TransportHTTPWebhook, Endpoint: "https://collector.example/reports", DisplayName: "deployment"}, client)
	if err != nil {
		t.Fatal(err)
	}
	_, err = sink.Deliver(context.Background(), Report{})
	var deliveryErr *DeliveryError
	if !errorsAs(err, &deliveryErr) || !deliveryErr.Retryable || deliveryErr.RetryAfter != 2500*time.Millisecond {
		t.Fatalf("error = %#v", err)
	}
}

func TestConfigRequiresDisplayNameOnlyWhenEnabled(t *testing.T) {
	if err := (Config{}).Validate(); err != nil {
		t.Fatalf("disabled config: %v", err)
	}
	if err := (Config{Endpoint: "https://collector.example/reports", Transport: TransportHTTPWebhook}).Validate(); err == nil {
		t.Fatal("expected missing display name error")
	}
	if err := (Config{Endpoint: "https://example.com/api/webhooks/1/token", Transport: TransportDiscordWebhook, DisplayName: "deployment"}).Validate(); err == nil {
		t.Fatal("expected non-Discord host rejection")
	}
}

func errorsAs(err error, target any) bool {
	return errors.As(err, target)
}
