package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/Error-Tracer/internal/event"
	"github.com/soulteary/Error-Tracer/internal/store"
)

func TestIngestEvent(t *testing.T) {
	memory := store.NewMemory()
	app := New(Options{
		Store:     memory,
		ProjectID: "project-a",
		IngestKey: "0123456789abcdef",
	})
	receivedAt := time.Date(2026, time.August, 29, 2, 0, 0, 0, time.UTC)
	app.now = func() time.Time { return receivedAt }
	app.newID = func() (string, error) { return "evt_test", nil }

	body := `{
		"project_key":"0123456789abcdef",
		"event":{
			"id":"client-controlled",
			"kind":"error",
			"message":" boom ",
			"source_url":"https://example.com/app.js?v=1",
			"line":10,
			"received_at":"2020-01-01T00:00:00Z",
			"user_agent":"client-controlled"
		}
	}`
	request := httptest.NewRequest(http.MethodPost, "/api/v1/events", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", "test-agent")
	response := httptest.NewRecorder()

	app.Handler().ServeHTTP(response, request)

	if response.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d; body = %s", response.Code, http.StatusAccepted, response.Body.String())
	}
	var result ingestResponse
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if result.ID != "evt_test" || result.Fingerprint == "" {
		t.Fatalf("response = %#v, want server ID and fingerprint", result)
	}

	page, err := memory.ListIssues(context.Background(), "project-a", store.ListOptions{})
	if err != nil {
		t.Fatalf("list stored issues: %v", err)
	}
	if page.Total != 1 {
		t.Fatalf("stored issues = %d, want 1", page.Total)
	}
	stored := page.Issues[0].LastEvent
	if stored.ID != "evt_test" || !stored.ReceivedAt.Equal(receivedAt) || stored.UserAgent != "test-agent" {
		t.Fatalf("server-controlled fields = %#v, want overwritten values", stored)
	}
	if stored.Message != "boom" || stored.SourceURL != "https://example.com/app.js" {
		t.Fatalf("normalized event = %#v", stored)
	}
}

func TestIngestEventAcceptsBeaconTextPlain(t *testing.T) {
	app := newTestServer()
	body := `{"project_key":"0123456789abcdef","event":{"kind":"error","message":"boom"}}`
	request := httptest.NewRequest(http.MethodPost, "/api/v1/events", strings.NewReader(body))
	request.Header.Set("Content-Type", "text/plain;charset=UTF-8")
	response := httptest.NewRecorder()

	app.Handler().ServeHTTP(response, request)

	if response.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d; body = %s", response.Code, http.StatusAccepted, response.Body.String())
	}
}

func TestIngestBatchWritesEventsAtomically(t *testing.T) {
	memory := store.NewMemory()
	app := New(Options{
		Store:     memory,
		ProjectID: "project-a",
		IngestKey: "0123456789abcdef",
	})
	receivedAt := time.Date(2026, time.August, 29, 2, 0, 0, 0, time.UTC)
	app.now = func() time.Time { return receivedAt }
	ids := []string{"evt_first", "evt_second"}
	app.newID = func() (string, error) {
		id := ids[0]
		ids = ids[1:]
		return id, nil
	}

	body := `{
		"project_key":"0123456789abcdef",
		"events":[
			{"kind":"error","message":" first "},
			{"kind":"error","message":" second "}
		]
	}`
	request := httptest.NewRequest(
		http.MethodPost, "/api/v1/events/batch", strings.NewReader(body),
	)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", "batch-agent")
	response := httptest.NewRecorder()

	app.Handler().ServeHTTP(response, request)

	if response.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d; body = %s", response.Code, http.StatusAccepted, response.Body.String())
	}
	var result batchIngestResponse
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(result.Events) != 2 || result.Events[0].ID != "evt_first" ||
		result.Events[1].ID != "evt_second" {
		t.Fatalf("response = %#v, want two server-assigned IDs", result)
	}
	page, err := memory.ListIssues(context.Background(), "project-a", store.ListOptions{})
	if err != nil {
		t.Fatalf("list stored issues: %v", err)
	}
	if page.Total != 2 {
		t.Fatalf("stored issues = %d, want 2", page.Total)
	}
	for _, issue := range page.Issues {
		if !issue.LastEvent.ReceivedAt.Equal(receivedAt) ||
			issue.LastEvent.UserAgent != "batch-agent" {
			t.Fatalf("server-controlled batch fields = %#v", issue.LastEvent)
		}
	}
}

func TestIngestBatchRejectsEntireInvalidBatch(t *testing.T) {
	memory := store.NewMemory()
	app := New(Options{
		Store:     memory,
		ProjectID: "project-a",
		IngestKey: "0123456789abcdef",
	})
	body := `{
		"project_key":"0123456789abcdef",
		"events":[
			{"kind":"error","message":"valid"},
			{"kind":"error"}
		]
	}`
	request := httptest.NewRequest(
		http.MethodPost, "/api/v1/events/batch", strings.NewReader(body),
	)
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()

	app.Handler().ServeHTTP(response, request)

	if response.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want %d; body = %s", response.Code, http.StatusUnprocessableEntity, response.Body.String())
	}
	var failure errorResponse
	if err := json.NewDecoder(response.Body).Decode(&failure); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if failure.Error != "invalid_event" || failure.Field != "events[1].message" {
		t.Fatalf("failure = %#v, want indexed validation error", failure)
	}
	page, err := memory.ListIssues(context.Background(), "project-a", store.ListOptions{})
	if err != nil {
		t.Fatalf("list stored issues: %v", err)
	}
	if page.Total != 0 {
		t.Fatalf("stored issues = %d, want no partial batch", page.Total)
	}
}

func TestIngestBatchEnforcesBounds(t *testing.T) {
	for _, count := range []int{0, maxBatchEvents + 1} {
		t.Run(fmt.Sprintf("%d events", count), func(t *testing.T) {
			events := make([]event.Event, count)
			body, err := json.Marshal(batchIngestRequest{
				ProjectKey: "0123456789abcdef",
				Events:     events,
			})
			if err != nil {
				t.Fatalf("encode request: %v", err)
			}
			request := httptest.NewRequest(
				http.MethodPost, "/api/v1/events/batch", bytes.NewReader(body),
			)
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()

			newTestServer().Handler().ServeHTTP(response, request)

			if response.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d, want %d; body = %s", response.Code, http.StatusUnprocessableEntity, response.Body.String())
			}
		})
	}
}

func TestIngestEventRejectsInvalidRequests(t *testing.T) {
	valid := `{"project_key":"0123456789abcdef","event":{"kind":"error","message":"boom"}}`
	tests := []struct {
		name        string
		body        string
		contentType string
		wantStatus  int
		wantError   string
	}{
		{name: "media type", body: valid, contentType: "application/xml", wantStatus: http.StatusUnsupportedMediaType, wantError: "unsupported_media_type"},
		{name: "invalid JSON", body: `{`, contentType: "application/json", wantStatus: http.StatusBadRequest, wantError: "invalid_json"},
		{name: "unknown field", body: `{"unknown":true}`, contentType: "application/json", wantStatus: http.StatusBadRequest, wantError: "invalid_json"},
		{name: "multiple values", body: valid + `{}`, contentType: "application/json", wantStatus: http.StatusBadRequest, wantError: "invalid_json"},
		{name: "project key", body: `{"project_key":"wrong","event":{"kind":"error","message":"boom"}}`, contentType: "application/json", wantStatus: http.StatusUnauthorized, wantError: "invalid_project_key"},
		{name: "event", body: `{"project_key":"0123456789abcdef","event":{"kind":"error"}}`, contentType: "application/json", wantStatus: http.StatusUnprocessableEntity, wantError: "invalid_event"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			app := newTestServer()
			request := httptest.NewRequest(http.MethodPost, "/api/v1/events", strings.NewReader(test.body))
			request.Header.Set("Content-Type", test.contentType)
			response := httptest.NewRecorder()

			app.Handler().ServeHTTP(response, request)

			if response.Code != test.wantStatus {
				t.Fatalf("status = %d, want %d; body = %s", response.Code, test.wantStatus, response.Body.String())
			}
			var result errorResponse
			if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
				t.Fatalf("decode error response: %v", err)
			}
			if result.Error != test.wantError {
				t.Fatalf("error = %q, want %q", result.Error, test.wantError)
			}
		})
	}
}

func TestIngestEventRejectsOversizedBody(t *testing.T) {
	app := newTestServer()
	body := append([]byte(`{"project_key":"0123456789abcdef","event":{"kind":"error","message":"`), bytes.Repeat([]byte("x"), maxEventBodySize+1)...)
	body = append(body, []byte(`"}}`)...)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/events", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()

	app.Handler().ServeHTTP(response, request)

	if response.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want %d; body = %s", response.Code, http.StatusRequestEntityTooLarge, response.Body.String())
	}
}

func TestIngestEndpointsRejectOversizedTrailingData(t *testing.T) {
	tests := []struct {
		name      string
		path      string
		body      string
		limit     int
		wantError string
	}{
		{
			name:      "single event",
			path:      "/api/v1/events",
			body:      `{"project_key":"0123456789abcdef","event":{"kind":"error","message":"boom"}}`,
			limit:     maxEventBodySize,
			wantError: "event_too_large",
		},
		{
			name:      "event batch",
			path:      "/api/v1/events/batch",
			body:      `{"project_key":"0123456789abcdef","events":[{"kind":"error","message":"boom"}]}`,
			limit:     maxBatchBodySize,
			wantError: "batch_too_large",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			body := test.body + strings.Repeat(" ", test.limit)
			request := httptest.NewRequest(http.MethodPost, test.path, strings.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()

			newTestServer().Handler().ServeHTTP(response, request)

			if response.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("status = %d, want %d; body = %s", response.Code, http.StatusRequestEntityTooLarge, response.Body.String())
			}
			var result errorResponse
			if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if result.Error != test.wantError {
				t.Fatalf("error = %q, want %q", result.Error, test.wantError)
			}
		})
	}
}

func TestIngestEventRejectsUnconfiguredServer(t *testing.T) {
	app := New(Options{})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/events", strings.NewReader(`{}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()

	app.Handler().ServeHTTP(response, request)

	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusServiceUnavailable)
	}
}

func TestIngestEventReturnsValidationField(t *testing.T) {
	app := newTestServer()
	body := `{"project_key":"0123456789abcdef","event":{"kind":"error"}}`
	request := httptest.NewRequest(http.MethodPost, "/api/v1/events", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()

	app.Handler().ServeHTTP(response, request)

	var result errorResponse
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if result.Field != "message" {
		t.Fatalf("field = %q, want %q", result.Field, "message")
	}
}

func TestIngestMethodIsRestricted(t *testing.T) {
	app := newTestServer()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/events", nil)
	response := httptest.NewRecorder()

	app.Handler().ServeHTTP(response, request)

	if response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusMethodNotAllowed)
	}
}

func TestRandomEventID(t *testing.T) {
	id, err := randomEventID()
	if err != nil {
		t.Fatalf("randomEventID() error = %v", err)
	}
	if !strings.HasPrefix(id, "evt_") || len(id) != len("evt_")+32 {
		t.Fatalf("id = %q, want evt_ followed by 32 hex characters", id)
	}
}

func TestIngestNormalizesBeforeValidation(t *testing.T) {
	captured := event.Event{Kind: event.KindError, Message: " boom "}
	captured.Normalize()
	if err := captured.Validate(); err != nil {
		t.Fatalf("normalized event validation: %v", err)
	}
}

func TestConstantTimeEqualSupportsVariableLengthCredentials(t *testing.T) {
	tests := []struct {
		name  string
		left  string
		right string
		want  bool
	}{
		{name: "equal", left: "0123456789abcdef", right: "0123456789abcdef", want: true},
		{name: "same length mismatch", left: "0123456789abcdef", right: "0123456789abcdeg"},
		{name: "short mismatch", left: "short", right: "0123456789abcdef"},
		{name: "long mismatch", left: "0123456789abcdef-extra", right: "0123456789abcdef"},
		{name: "empty values", left: "", right: "", want: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := constantTimeEqual(test.left, test.right); got != test.want {
				t.Fatalf("constantTimeEqual() = %v, want %v", got, test.want)
			}
		})
	}
}

type recordFailureStore struct {
	store.Store
	err error
}

func (s *recordFailureStore) Record(
	context.Context, string, event.Event,
) (store.Issue, error) {
	return store.Issue{}, s.err
}

func (s *recordFailureStore) RecordBatch(
	context.Context, string, []event.Event,
) ([]store.Issue, error) {
	return nil, s.err
}

func TestIngestLogsStoreFailures(t *testing.T) {
	// The ingest path discarded every store error, so a full disk or a
	// read-only database looked identical to a healthy service from the
	// server side.
	tests := []struct {
		name string
		path string
		body string
		want string
	}{
		{
			name: "single event",
			path: "/api/v1/events",
			body: `{"project_key":"0123456789abcdef","event":{"kind":"error","message":"boom"}}`,
			want: "record event",
		},
		{
			name: "event batch",
			path: "/api/v1/events/batch",
			body: `{"project_key":"0123456789abcdef","events":[{"kind":"error","message":"boom"}]}`,
			want: "record event batch",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var logs bytes.Buffer
			restore := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(restore) })

			app := New(Options{
				Store:     &recordFailureStore{Store: store.NewMemory(), err: errors.New("disk is full")},
				ProjectID: "project-a",
				IngestKey: "0123456789abcdef",
			})
			request := httptest.NewRequest(http.MethodPost, test.path, strings.NewReader(test.body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()

			app.Handler().ServeHTTP(response, request)

			if response.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d, want %d", response.Code, http.StatusInternalServerError)
			}
			var failure errorResponse
			if err := json.NewDecoder(response.Body).Decode(&failure); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if failure.Error != "internal_error" {
				t.Fatalf("error = %q, want %q", failure.Error, "internal_error")
			}
			if !strings.Contains(logs.String(), test.want) ||
				!strings.Contains(logs.String(), "disk is full") {
				t.Fatalf("logs = %q, want %q and the underlying error", logs.String(), test.want)
			}
		})
	}
}

func TestIngestTruncatesServerAssignedUserAgent(t *testing.T) {
	// user_agent is assigned by the collector from a request header the client
	// cannot shorten, so an oversized header used to reject an otherwise valid
	// event with 422 invalid_event naming a field the client never sent.
	memory := store.NewMemory()
	app := New(Options{
		Store:     memory,
		ProjectID: "project-a",
		IngestKey: "0123456789abcdef",
	})
	body := `{"project_key":"0123456789abcdef","event":{"kind":"error","message":"boom"}}`
	request := httptest.NewRequest(http.MethodPost, "/api/v1/events", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", strings.Repeat("u", 1100))
	response := httptest.NewRecorder()

	app.Handler().ServeHTTP(response, request)

	if response.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d; body = %s",
			response.Code, http.StatusAccepted, response.Body.String())
	}
	page, err := memory.ListIssues(context.Background(), "project-a", store.ListOptions{})
	if err != nil {
		t.Fatalf("list stored issues: %v", err)
	}
	if page.Total != 1 {
		t.Fatalf("stored issues = %d, want 1", page.Total)
	}
	if got := len(page.Issues[0].LastEvent.UserAgent); got != 1024 {
		t.Fatalf("stored user_agent length = %d, want 1024", got)
	}
}

func TestBatchIngestRejectsInvalidEnvelopeAndIDFailure(t *testing.T) {
	valid := `{"project_key":"0123456789abcdef","events":[{"kind":"error","message":"batch error"}]}`
	for _, tc := range []struct {
		name, body, media    string
		configured, brokenID bool
		status               int
		message              string
	}{
		{"unconfigured", valid, "application/json", false, false, 503, "ingest_unavailable"},
		{"wrong media", valid, "application/octet-stream", true, false, 415, "unsupported_media_type"},
		{"invalid JSON", "{", "application/json", true, false, 400, "invalid_json"},
		{"extra document", valid + "{}", "application/json", true, false, 400, "invalid_json"},
		{"wrong key", strings.Replace(valid, "0123456789abcdef", "unrecognized-key", 1), "application/json", true, false, 401, "invalid_project_key"},
		{"ID failure", valid, "application/json", true, true, 500, "internal_error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := New(Options{})
			if tc.configured {
				app = New(Options{Store: store.NewMemory(), ProjectID: "test", IngestKey: "0123456789abcdef"})
			}
			if tc.brokenID {
				app.newID = func() (string, error) { return "", errors.New("ID generator unavailable") }
			}
			req := httptest.NewRequest(http.MethodPost, "/api/v1/events/batch", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", tc.media)
			rec := httptest.NewRecorder()
			app.Handler().ServeHTTP(rec, req)
			var fail errorResponse
			if err := json.NewDecoder(rec.Body).Decode(&fail); err != nil || rec.Code != tc.status || fail.Error != tc.message {
				t.Fatalf("response = %d %+v, decode %v", rec.Code, fail, err)
			}
		})
	}
}
