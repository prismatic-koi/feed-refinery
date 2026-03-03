package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	anthropic "github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
)

// retryableStatusCodes are HTTP status codes from the Anthropic API that
// warrant an automatic retry with exponential back-off.
var retryableStatusCodes = map[int]bool{
	http.StatusTooManyRequests:     true, // 429 rate limited
	http.StatusInternalServerError: true, // 500 transient error
	http.StatusBadGateway:          true, // 502
	http.StatusServiceUnavailable:  true, // 503 overloaded
	http.StatusGatewayTimeout:      true, // 504
}

// defaultRetryConfig defines the retry behaviour used by Client.
var defaultRetryConfig = RetryConfig{
	MaxAttempts:     4,
	InitialInterval: 2 * time.Second,
	MaxInterval:     60 * time.Second,
	Multiplier:      2.0,
}

// RetryConfig controls exponential back-off retry behaviour.
type RetryConfig struct {
	// MaxAttempts is the total number of attempts (including the first try).
	MaxAttempts int
	// InitialInterval is the wait duration before the second attempt.
	InitialInterval time.Duration
	// MaxInterval caps the back-off duration.
	MaxInterval time.Duration
	// Multiplier is the factor applied to the interval on each retry.
	Multiplier float64
}

// Client is a thin wrapper around the Anthropic SDK that adds JSON parsing,
// exponential back-off retry logic, and context-aware cancellation.
type Client struct {
	anthropic anthropic.Client
	model     string
	maxTokens int64
	retry     RetryConfig
}

// NewClient creates a Client using the provided API key, model name, and token
// limit. The SDK's built-in retry is disabled in favour of our own logic so
// that we have full control over back-off timing and can respect context
// cancellation.
func NewClient(apiKey, model string, maxTokens int) *Client {
	ac := anthropic.NewClient(
		option.WithAPIKey(apiKey),
		option.WithMaxRetries(0), // We handle retries ourselves.
	)
	return &Client{
		anthropic: ac,
		model:     model,
		maxTokens: int64(maxTokens),
		retry:     defaultRetryConfig,
	}
}

// NewClientFromSDK creates a Client from an already-configured Anthropic SDK
// client, a model name, token limit, and a custom RetryConfig.  This is
// intended for testing, where the SDK client has been pointed at a test server.
func NewClientFromSDK(ac anthropic.Client, model string, maxTokens int, retry RetryConfig) *Client {
	return &Client{
		anthropic: ac,
		model:     model,
		maxTokens: int64(maxTokens),
		retry:     retry,
	}
}

// Classify calls the Anthropic API with Prompt 1 (Classify & Summarise) and
// returns a parsed ClassifyResponse. It retries on transient errors.
func (c *Client) Classify(ctx context.Context, articleText string, recentEventKeys, existingTags []string) (*ClassifyResponse, error) {
	systemPrompt, userMessage, err := BuildClassifyMessages(articleText, recentEventKeys, existingTags)
	if err != nil {
		return nil, err
	}

	raw, err := c.callWithRetry(ctx, systemPrompt, userMessage)
	if err != nil {
		return nil, fmt.Errorf("classify API call: %w", err)
	}

	var resp ClassifyResponse
	if err := json.Unmarshal([]byte(stripCodeFence(raw)), &resp); err != nil {
		return nil, fmt.Errorf("parsing classify response JSON: %w\nraw response: %s", err, raw)
	}
	if err := validateClassifyResponse(&resp); err != nil {
		return nil, fmt.Errorf("invalid classify response: %w\nraw response: %s", err, raw)
	}
	return &resp, nil
}

// Dedup calls the Anthropic API with Prompt 2 (Dedup & Update) and returns a
// parsed DedupResponse. It retries on transient errors.
func (c *Client) Dedup(ctx context.Context, existingSummary, newArticleText string) (*DedupResponse, error) {
	systemPrompt, userMessage, err := BuildDedupMessages(existingSummary, newArticleText)
	if err != nil {
		return nil, err
	}

	raw, err := c.callWithRetry(ctx, systemPrompt, userMessage)
	if err != nil {
		return nil, fmt.Errorf("dedup API call: %w", err)
	}

	var resp DedupResponse
	if err := json.Unmarshal([]byte(stripCodeFence(raw)), &resp); err != nil {
		return nil, fmt.Errorf("parsing dedup response JSON: %w\nraw response: %s", err, raw)
	}
	return &resp, nil
}

// callWithRetry sends a single-turn message to the Anthropic API and returns
// the text of the first content block. It retries on transient errors using
// exponential back-off, respecting context cancellation.
func (c *Client) callWithRetry(ctx context.Context, systemPrompt, userMessage string) (string, error) {
	params := anthropic.MessageNewParams{
		Model:     anthropic.Model(c.model),
		MaxTokens: c.maxTokens,
		System: []anthropic.TextBlockParam{
			{Text: systemPrompt},
		},
		Messages: []anthropic.MessageParam{
			anthropic.NewUserMessage(anthropic.NewTextBlock(userMessage)),
		},
	}

	interval := c.retry.InitialInterval
	var lastErr error

	for attempt := 0; attempt < c.retry.MaxAttempts; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(interval):
			}
			interval = time.Duration(math.Min(
				float64(interval)*c.retry.Multiplier,
				float64(c.retry.MaxInterval),
			))
		}

		msg, err := c.anthropic.Messages.New(ctx, params)
		if err == nil {
			text, extractErr := extractTextContent(msg)
			if extractErr != nil {
				return "", extractErr
			}
			return text, nil
		}

		lastErr = err

		// Only retry on transient/rate-limit errors.
		if !isRetryable(err) {
			return "", err
		}
	}

	return "", fmt.Errorf("all %d attempts failed: %w", c.retry.MaxAttempts, lastErr)
}

// extractTextContent pulls the text from the first TextBlock in the response.
// The Anthropic API always returns at least one content block for non-error
// responses.
func extractTextContent(msg *anthropic.Message) (string, error) {
	for _, block := range msg.Content {
		if block.Type == "text" {
			return block.Text, nil
		}
	}
	return "", errors.New("no text content block in Anthropic response")
}

// isRetryable returns true if the error represents a transient condition that
// is worth retrying.
func isRetryable(err error) bool {
	var apiErr *anthropic.Error
	if errors.As(err, &apiErr) {
		return retryableStatusCodes[apiErr.StatusCode]
	}
	return false
}

// stripCodeFence removes markdown code-fence wrappers that some LLMs add
// around JSON output despite being asked for raw JSON.  It handles both
// ```json ... ``` and plain ``` ... ``` variants, trimming surrounding
// whitespace before and after removal.
func stripCodeFence(s string) string {
	s = strings.TrimSpace(s)
	for _, prefix := range []string{"```json", "```"} {
		if strings.HasPrefix(s, prefix) {
			s = strings.TrimPrefix(s, prefix)
			s = strings.TrimSuffix(s, "```")
			return strings.TrimSpace(s)
		}
	}
	return s
}

// validateClassifyResponse returns an error if required fields are missing.
func validateClassifyResponse(r *ClassifyResponse) error {
	if r.EventKey == "" {
		return errors.New("event_key is empty")
	}
	if r.EventTitle == "" {
		return errors.New("event_title is empty")
	}
	if r.Summary == "" {
		return errors.New("summary is empty")
	}
	return nil
}
