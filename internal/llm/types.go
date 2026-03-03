// Package llm provides the Anthropic API client, prompt templates, and
// structured response types used by the feed-refinery processing pipeline.
package llm

// ClassifyResponse is the structured output from the Classify & Summarise LLM
// call (Prompt 1). All fields are required; the LLM is instructed to always
// return valid JSON matching this shape.
type ClassifyResponse struct {
	// EventKey is a normalised, stable, hyphenated identifier for the event,
	// e.g. "sec-coinbase-investigation-2026". Either a reused existing key or a
	// newly created one.
	EventKey string `json:"event_key"`

	// EventTitle is a short, factual human-readable title for the event.
	EventTitle string `json:"event_title"`

	// Headline is a factual, non-sensational headline for this specific article.
	Headline string `json:"headline"`

	// Summary is a 2–4 sentence factual summary of the article.
	Summary string `json:"summary"`

	// KeyFacts is a list of the most important verifiable facts from the article.
	KeyFacts []string `json:"key_facts"`

	// Implications is a list of logical implications that follow from the stated
	// facts (no speculation).
	Implications []string `json:"implications"`

	// Topics is the list of normalised lowercase topic tags assigned to the
	// article. Should contain 2–5 tags.
	Topics []string `json:"topics"`
}

// DedupResponse is the structured output from the Dedup & Update LLM call
// (Prompt 2). Only used when an article matches an existing event key.
type DedupResponse struct {
	// HasNewInfo indicates whether the new article contains substantively new
	// factual information not already captured in the existing event summary.
	HasNewInfo bool `json:"has_new_info"`

	// Reason is a brief explanation of why the article does or does not contain
	// new information.
	Reason string `json:"reason"`

	// UpdatedSummary is the revised 2–4 sentence summary incorporating the new
	// facts. Only populated when HasNewInfo is true.
	UpdatedSummary string `json:"updated_summary,omitempty"`

	// NewFacts lists any new verifiable facts introduced by this article. Only
	// populated when HasNewInfo is true.
	NewFacts []string `json:"new_facts,omitempty"`

	// NewImplications lists any new logical implications introduced by this
	// article. Only populated when HasNewInfo is true.
	NewImplications []string `json:"new_implications,omitempty"`
}
