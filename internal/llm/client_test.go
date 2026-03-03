package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	anthropic "github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
)

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// newTestClient creates an llm.Client pointed at the given test server URL.
func newTestClient(t *testing.T, baseURL string) *Client {
	t.Helper()
	ac := anthropic.NewClient(
		option.WithAPIKey("test-key"),
		option.WithBaseURL(baseURL),
		option.WithMaxRetries(0),
	)
	c := &Client{
		anthropic: ac,
		model:     "claude-test",
		maxTokens: 256,
		retry: RetryConfig{
			MaxAttempts:     3,
			InitialInterval: 1 * time.Millisecond, // fast for tests
			MaxInterval:     5 * time.Millisecond,
			Multiplier:      2.0,
		},
	}
	return c
}

// anthropicResponse builds a minimal valid Anthropic messages response body
// containing a single text block.
func anthropicResponse(text string) string {
	// The SDK validates the response shape, so we must match the real schema.
	resp := map[string]any{
		"id":    "msg_test",
		"type":  "message",
		"role":  "assistant",
		"model": "claude-test",
		"content": []map[string]any{
			{"type": "text", "text": text},
		},
		"stop_reason":   "end_turn",
		"stop_sequence": nil,
		"usage": map[string]any{
			"input_tokens":  10,
			"output_tokens": 20,
		},
	}
	b, _ := json.Marshal(resp)
	return string(b)
}

// ---------------------------------------------------------------------------
// validateClassifyResponse
// ---------------------------------------------------------------------------

func TestValidateClassifyResponse_Valid(t *testing.T) {
	r := &ClassifyResponse{
		EventKey:   "sec-probe-2026",
		EventTitle: "SEC Investigation",
		Summary:    "The SEC launched an investigation.",
	}
	if err := validateClassifyResponse(r); err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestValidateClassifyResponse_MissingFields(t *testing.T) {
	cases := []struct {
		name    string
		modify  func(*ClassifyResponse)
		wantErr string
	}{
		{
			name:    "missing event_key",
			modify:  func(r *ClassifyResponse) { r.EventKey = "" },
			wantErr: "event_key",
		},
		{
			name:    "missing event_title",
			modify:  func(r *ClassifyResponse) { r.EventTitle = "" },
			wantErr: "event_title",
		},
		{
			name:    "missing summary",
			modify:  func(r *ClassifyResponse) { r.Summary = "" },
			wantErr: "summary",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := &ClassifyResponse{
				EventKey:   "key",
				EventTitle: "title",
				Summary:    "summary",
			}
			tc.modify(r)
			err := validateClassifyResponse(r)
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error %q does not mention %q", err.Error(), tc.wantErr)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// isRetryable
// ---------------------------------------------------------------------------

func TestIsRetryable(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		expected bool
	}{
		{
			name:     "nil error",
			err:      nil,
			expected: false,
		},
		{
			name:     "non-API error",
			err:      errors.New("connection refused"),
			expected: false,
		},
		{
			name:     "429 is retryable",
			err:      &anthropic.Error{StatusCode: http.StatusTooManyRequests},
			expected: true,
		},
		{
			name:     "500 is retryable",
			err:      &anthropic.Error{StatusCode: http.StatusInternalServerError},
			expected: true,
		},
		{
			name:     "502 is retryable",
			err:      &anthropic.Error{StatusCode: http.StatusBadGateway},
			expected: true,
		},
		{
			name:     "503 is retryable",
			err:      &anthropic.Error{StatusCode: http.StatusServiceUnavailable},
			expected: true,
		},
		{
			name:     "504 is retryable",
			err:      &anthropic.Error{StatusCode: http.StatusGatewayTimeout},
			expected: true,
		},
		{
			name:     "400 is not retryable",
			err:      &anthropic.Error{StatusCode: http.StatusBadRequest},
			expected: false,
		},
		{
			name:     "401 is not retryable",
			err:      &anthropic.Error{StatusCode: http.StatusUnauthorized},
			expected: false,
		},
		{
			name:     "404 is not retryable",
			err:      &anthropic.Error{StatusCode: http.StatusNotFound},
			expected: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := isRetryable(tc.err)
			if got != tc.expected {
				t.Errorf("isRetryable(%v) = %v, want %v", tc.err, got, tc.expected)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Classify — success path
// ---------------------------------------------------------------------------

func TestClassify_Success(t *testing.T) {
	want := ClassifyResponse{
		EventKey:     "sec-probe-2026",
		EventTitle:   "SEC Investigation",
		Headline:     "SEC Opens Investigation",
		Summary:      "The SEC has opened an investigation into trading practices.",
		KeyFacts:     []string{"SEC filed complaint", "Trading halted"},
		Implications: []string{"Market volatility expected"},
		Topics:       []string{"finance", "regulation"},
	}
	body, _ := json.Marshal(want)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintln(w, anthropicResponse(string(body)))
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL)
	got, err := c.Classify(t.Context(), "article text", []string{"existing-key"}, []string{"finance"})
	if err != nil {
		t.Fatalf("Classify: %v", err)
	}
	if got.EventKey != want.EventKey {
		t.Errorf("EventKey = %q, want %q", got.EventKey, want.EventKey)
	}
	if got.Summary != want.Summary {
		t.Errorf("Summary = %q, want %q", got.Summary, want.Summary)
	}
	if len(got.Topics) != 2 {
		t.Errorf("Topics = %v, want 2 items", got.Topics)
	}
}

// ---------------------------------------------------------------------------
// Classify — invalid JSON response
// ---------------------------------------------------------------------------

func TestClassify_InvalidJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintln(w, anthropicResponse("not valid json at all"))
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL)
	_, err := c.Classify(t.Context(), "text", nil, nil)
	if err == nil {
		t.Fatal("expected error for invalid JSON, got nil")
	}
	if !strings.Contains(err.Error(), "parsing classify response JSON") {
		t.Errorf("unexpected error message: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Classify — missing required fields
// ---------------------------------------------------------------------------

func TestClassify_MissingRequiredFields(t *testing.T) {
	incomplete := `{"event_key":"","event_title":"","summary":""}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintln(w, anthropicResponse(incomplete))
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL)
	_, err := c.Classify(t.Context(), "text", nil, nil)
	if err == nil {
		t.Fatal("expected validation error, got nil")
	}
	if !strings.Contains(err.Error(), "invalid classify response") {
		t.Errorf("unexpected error: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Classify — retry on 429, then success
// ---------------------------------------------------------------------------

func TestClassify_RetryOn429ThenSuccess(t *testing.T) {
	var attempts atomic.Int32
	want := ClassifyResponse{
		EventKey:   "retry-event-2026",
		EventTitle: "Retry Test",
		Summary:    "This succeeded after a retry.",
	}
	body, _ := json.Marshal(want)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n < 2 {
			// First attempt: return 429.
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprintln(w, `{"type":"error","error":{"type":"rate_limit_error","message":"rate limited"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintln(w, anthropicResponse(string(body)))
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL)
	got, err := c.Classify(t.Context(), "text", nil, nil)
	if err != nil {
		t.Fatalf("Classify after retry: %v", err)
	}
	if got.EventKey != want.EventKey {
		t.Errorf("EventKey = %q, want %q", got.EventKey, want.EventKey)
	}
	if attempts.Load() != 2 {
		t.Errorf("expected 2 attempts, got %d", attempts.Load())
	}
}

// ---------------------------------------------------------------------------
// Classify — exhaust all retries
// ---------------------------------------------------------------------------

func TestClassify_ExhaustRetries(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprintln(w, `{"type":"error","error":{"type":"overloaded_error","message":"overloaded"}}`)
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL)
	_, err := c.Classify(t.Context(), "text", nil, nil)
	if err == nil {
		t.Fatal("expected error after all retries exhausted")
	}
	if attempts.Load() != int32(c.retry.MaxAttempts) {
		t.Errorf("expected %d attempts, got %d", c.retry.MaxAttempts, attempts.Load())
	}
}

// ---------------------------------------------------------------------------
// Classify — non-retryable error stops immediately
// ---------------------------------------------------------------------------

func TestClassify_NonRetryableStopsImmediately(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintln(w, `{"type":"error","error":{"type":"invalid_request_error","message":"bad request"}}`)
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL)
	_, err := c.Classify(t.Context(), "text", nil, nil)
	if err == nil {
		t.Fatal("expected error for 400")
	}
	if attempts.Load() != 1 {
		t.Errorf("expected exactly 1 attempt for non-retryable error, got %d", attempts.Load())
	}
}

// ---------------------------------------------------------------------------
// Dedup — success with new info
// ---------------------------------------------------------------------------

func TestDedup_HasNewInfo(t *testing.T) {
	want := DedupResponse{
		HasNewInfo:     true,
		Reason:         "New arrest reported",
		UpdatedSummary: "Updated summary with new facts.",
		NewFacts:       []string{"Suspect arrested"},
	}
	body, _ := json.Marshal(want)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintln(w, anthropicResponse(string(body)))
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL)
	got, err := c.Dedup(t.Context(), "existing summary", "new article text")
	if err != nil {
		t.Fatalf("Dedup: %v", err)
	}
	if !got.HasNewInfo {
		t.Error("HasNewInfo should be true")
	}
	if got.UpdatedSummary != want.UpdatedSummary {
		t.Errorf("UpdatedSummary = %q, want %q", got.UpdatedSummary, want.UpdatedSummary)
	}
}

// ---------------------------------------------------------------------------
// Dedup — no new info
// ---------------------------------------------------------------------------

func TestDedup_NoNewInfo(t *testing.T) {
	want := DedupResponse{
		HasNewInfo: false,
		Reason:     "Same facts already covered.",
	}
	body, _ := json.Marshal(want)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintln(w, anthropicResponse(string(body)))
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL)
	got, err := c.Dedup(t.Context(), "existing summary", "new article text")
	if err != nil {
		t.Fatalf("Dedup: %v", err)
	}
	if got.HasNewInfo {
		t.Error("HasNewInfo should be false")
	}
}

// ---------------------------------------------------------------------------
// Context cancellation
// ---------------------------------------------------------------------------

func TestClassify_ContextCancelled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Hang until the client gives up.
		<-r.Context().Done()
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel immediately

	c := newTestClient(t, srv.URL)
	_, err := c.Classify(ctx, "text", nil, nil)
	if err == nil {
		t.Fatal("expected error for cancelled context")
	}
}

// ---------------------------------------------------------------------------
// stripCodeFence
// ---------------------------------------------------------------------------

func TestStripCodeFence(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "no fence",
			input: `{"key":"value"}`,
			want:  `{"key":"value"}`,
		},
		{
			name:  "json fence",
			input: "```json\n{\"key\":\"value\"}\n```",
			want:  `{"key":"value"}`,
		},
		{
			name:  "plain fence",
			input: "```\n{\"key\":\"value\"}\n```",
			want:  `{"key":"value"}`,
		},
		{
			name:  "fence with surrounding whitespace",
			input: "  ```json\n{\"key\":\"value\"}\n```  ",
			want:  `{"key":"value"}`,
		},
		{
			name:  "empty string",
			input: "",
			want:  "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := stripCodeFence(tc.input)
			if got != tc.want {
				t.Errorf("stripCodeFence(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Classify — code-fence-wrapped JSON response
// ---------------------------------------------------------------------------

func TestClassify_CodeFenceWrappedResponse(t *testing.T) {
	want := ClassifyResponse{
		EventKey:   "fence-test-2026",
		EventTitle: "Code Fence Test",
		Summary:    "Claude wrapped its response in markdown fences.",
	}
	body, _ := json.Marshal(want)
	fenced := "```json\n" + string(body) + "\n```"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintln(w, anthropicResponse(fenced))
	}))
	defer srv.Close()

	c := newTestClient(t, srv.URL)
	got, err := c.Classify(t.Context(), "article text", nil, nil)
	if err != nil {
		t.Fatalf("Classify with fenced response: %v", err)
	}
	if got.EventKey != want.EventKey {
		t.Errorf("EventKey = %q, want %q", got.EventKey, want.EventKey)
	}
	if got.Summary != want.Summary {
		t.Errorf("Summary = %q, want %q", got.Summary, want.Summary)
	}
}
