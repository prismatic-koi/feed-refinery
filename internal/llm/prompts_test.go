package llm_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/prismatic-koi/feed-refinery/internal/llm"
)

// ---------------------------------------------------------------------------
// BuildClassifyMessages
// ---------------------------------------------------------------------------

func TestBuildClassifyMessages_WithContext(t *testing.T) {
	sys, user, err := llm.BuildClassifyMessages(
		"Apple announced a new chip.",
		[]string{"apple-m4-launch-2025", "nvidia-rtx-blackwell-2025"},
		[]string{"ai", "hardware"},
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// System prompt must contain key instructions.
	if !strings.Contains(sys, "event key") {
		t.Error("system prompt missing 'event key' instruction")
	}
	if !strings.Contains(sys, "JSON") {
		t.Error("system prompt missing JSON instruction")
	}

	// User message must surface the supplied event keys and tags.
	if !strings.Contains(user, "apple-m4-launch-2025") {
		t.Error("user message missing expected event key")
	}
	if !strings.Contains(user, "nvidia-rtx-blackwell-2025") {
		t.Error("user message missing second event key")
	}
	if !strings.Contains(user, "ai") {
		t.Error("user message missing tag 'ai'")
	}
	if !strings.Contains(user, "hardware") {
		t.Error("user message missing tag 'hardware'")
	}
	if !strings.Contains(user, "Apple announced a new chip.") {
		t.Error("user message missing article text")
	}
}

func TestBuildClassifyMessages_NoContext(t *testing.T) {
	sys, user, err := llm.BuildClassifyMessages("Some article text.", nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if sys == "" {
		t.Error("system prompt should not be empty")
	}
	// Empty context should fall through to the "none yet" branch.
	if !strings.Contains(user, "none yet") {
		t.Error("user message should indicate no existing context")
	}
	if !strings.Contains(user, "Some article text.") {
		t.Error("user message should contain article text")
	}
}

func TestBuildClassifyMessages_TrimsArticleText(t *testing.T) {
	_, user, err := llm.BuildClassifyMessages("  trimmed  \n", nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Contains(user, "  trimmed  ") {
		t.Error("article text should be trimmed of leading/trailing whitespace")
	}
	if !strings.Contains(user, "trimmed") {
		t.Error("article text content should still be present after trimming")
	}
}

// ---------------------------------------------------------------------------
// BuildDedupMessages
// ---------------------------------------------------------------------------

func TestBuildDedupMessages_Basic(t *testing.T) {
	existingSummary := "Company X raised $100M in Series B."
	newArticle := "Company X has now closed its Series B round, raising $100M led by Acme Capital."

	sys, user, err := llm.BuildDedupMessages(existingSummary, newArticle)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !strings.Contains(sys, "has_new_info") {
		t.Error("system prompt should reference has_new_info field")
	}
	if !strings.Contains(user, existingSummary) {
		t.Error("user message should contain existing summary")
	}
	if !strings.Contains(user, newArticle) {
		t.Error("user message should contain new article text")
	}
}

func TestBuildDedupMessages_TrimsInputs(t *testing.T) {
	_, user, err := llm.BuildDedupMessages("  summary  \n", "\tarticle\n")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Contains(user, "  summary  ") {
		t.Error("summary should be trimmed")
	}
	if strings.Contains(user, "\tarticle\n") {
		t.Error("article text should be trimmed")
	}
}

// ---------------------------------------------------------------------------
// Type JSON round-trips
// ---------------------------------------------------------------------------

func TestClassifyResponse_JSONRoundTrip(t *testing.T) {
	raw := `{
		"event_key": "sec-coinbase-investigation-2026",
		"event_title": "SEC investigates Coinbase",
		"headline": "Regulators open inquiry into Coinbase trading practices",
		"summary": "The SEC has opened an inquiry into Coinbase.",
		"key_facts": ["SEC opened investigation", "Coinbase notified"],
		"implications": ["Potential enforcement action"],
		"topics": ["regulation", "finance"]
	}`
	var r llm.ClassifyResponse
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		t.Fatalf("unmarshal error: %v", err)
	}
	if r.EventKey != "sec-coinbase-investigation-2026" {
		t.Errorf("unexpected event_key: %s", r.EventKey)
	}
	if len(r.KeyFacts) != 2 {
		t.Errorf("expected 2 key_facts, got %d", len(r.KeyFacts))
	}
	if len(r.Topics) != 2 {
		t.Errorf("expected 2 topics, got %d", len(r.Topics))
	}
}

func TestDedupResponse_JSONRoundTrip_WithNewInfo(t *testing.T) {
	raw := `{
		"has_new_info": true,
		"reason": "New funding amount disclosed.",
		"updated_summary": "Company X raised $120M in Series B.",
		"new_facts": ["Round closed at $120M"],
		"new_implications": ["Valuation increased significantly"]
	}`
	var r llm.DedupResponse
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		t.Fatalf("unmarshal error: %v", err)
	}
	if !r.HasNewInfo {
		t.Error("expected has_new_info=true")
	}
	if r.UpdatedSummary == "" {
		t.Error("expected non-empty updated_summary")
	}
	if len(r.NewFacts) != 1 {
		t.Errorf("expected 1 new_fact, got %d", len(r.NewFacts))
	}
}

func TestDedupResponse_JSONRoundTrip_NoNewInfo(t *testing.T) {
	raw := `{
		"has_new_info": false,
		"reason": "Article is a recap with no new facts."
	}`
	var r llm.DedupResponse
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		t.Fatalf("unmarshal error: %v", err)
	}
	if r.HasNewInfo {
		t.Error("expected has_new_info=false")
	}
	if r.UpdatedSummary != "" {
		t.Errorf("expected empty updated_summary, got %q", r.UpdatedSummary)
	}
}
