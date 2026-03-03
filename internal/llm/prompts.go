package llm

import (
	"bytes"
	"fmt"
	"strings"
	"text/template"
)

// classifySystemPrompt is the system prompt for LLM Call #1 (Classify & Summarise).
// It instructs the model to extract verifiable facts, assign a normalised event key,
// and tag the article.
const classifySystemPrompt = `You are a news distillation assistant. Given a news article, extract only verifiable facts, remove sensationalist language and speculation, note important implications that follow logically from stated facts, and assign a normalised event key for deduplication.

Accuracy and completeness matter. Read the article carefully before summarising. Do not omit specific named figures, dates, monetary amounts, or sequences of events that are material to understanding what happened — these details are what distinguish a precise summary from a vague one. If the article contains a notable admission, reversal, or procedural detail (e.g. a defendant changing their plea mid-trial, a government body receiving no response to a submission), include it.

You will receive a list of recent event keys from this feed source. If this article is about one of those existing events, reuse that exact event key. Otherwise, create a new one.

Event keys should be lowercase, hyphenated, specific, and stable. Format:
<brief-topic>-<distinguishing-detail>-<year>
Examples: "sec-coinbase-investigation-2026", "eu-ai-act-enforcement-2026"

You will also receive a list of existing tags. Reuse existing tags wherever applicable for consistency. Assign two kinds of tags:

1. Broad topic/category tags — reusable across many articles (e.g. "crime", "courts", "climate", "regulation", "finance", "health"). Prefer reusing existing tags for these.
2. Specific entity tags — named people, organisations, places, legislation, court cases, or other proper nouns directly involved in this article (e.g. "howard-temple", "gloriavale", "high-court", "hmnzs-manawanui", "wellington-city-council"). Always create these even if they are new.

All tags lowercase and hyphenated. Assign 5-12 tags per article.

Respond in JSON only, with no markdown fencing or extra commentary:
{
  "event_key": "string",
  "event_title": "Short factual event title",
  "headline": "Factual, non-sensational headline for this article",
  "summary": "2-4 sentence factual summary",
  "key_facts": ["fact 1", "fact 2"],
  "implications": ["implication 1"],
  "topics": ["tag1", "tag2"]
}`

// classifyUserTemplate is the user-turn template for LLM Call #1.
// It receives the article text, recent event keys, and existing tags.
var classifyUserTemplate = template.Must(template.New("classify").Parse(`Recent event keys from this feed (reuse if applicable):
{{- if .EventKeys}}
{{range .EventKeys}}- {{.}}
{{end}}
{{- else}}
(none yet)
{{end}}
Existing tags (reuse where appropriate):
{{- if .ExistingTags}}
{{range .ExistingTags}}- {{.}}
{{end}}
{{- else}}
(none yet)
{{end}}
Article text:
---
{{.ArticleText}}
---`))

// classifyUserInput holds the template data for the classify user turn.
type classifyUserInput struct {
	EventKeys    []string
	ExistingTags []string
	ArticleText  string
}

// BuildClassifyMessages returns the system prompt and user message content
// for the classify-and-summarise LLM call.
func BuildClassifyMessages(articleText string, recentEventKeys, existingTags []string) (systemPrompt, userMessage string, err error) {
	var buf bytes.Buffer
	if err = classifyUserTemplate.Execute(&buf, classifyUserInput{
		EventKeys:    recentEventKeys,
		ExistingTags: existingTags,
		ArticleText:  strings.TrimSpace(articleText),
	}); err != nil {
		return "", "", fmt.Errorf("rendering classify user template: %w", err)
	}
	return classifySystemPrompt, buf.String(), nil
}

// dedupSystemPrompt is the system prompt for LLM Call #2 (Dedup & Update).
// It instructs the model to determine whether the new article adds new
// factual information beyond what the existing event summary already covers.
const dedupSystemPrompt = `You are comparing a new article against an existing event summary. Determine whether the new article provides substantively new factual information. Minor rewordings, opinion pieces, or recaps do not count as new information.

If there IS new information, produce an updated summary incorporating the new facts. If there is NOT new information, explain briefly why.

Respond in JSON only, with no markdown fencing or extra commentary:
{
  "has_new_info": true,
  "reason": "Brief explanation",
  "updated_summary": "Updated 2-4 sentence summary (only if has_new_info=true)",
  "new_facts": ["new fact 1"],
  "new_implications": ["new implication 1"]
}`

// dedupUserTemplate is the user-turn template for LLM Call #2.
var dedupUserTemplate = template.Must(template.New("dedup").Parse(`Existing event summary:
---
{{.ExistingSummary}}
---

New article text:
---
{{.NewArticleText}}
---`))

// dedupUserInput holds the template data for the dedup user turn.
type dedupUserInput struct {
	ExistingSummary string
	NewArticleText  string
}

// BuildDedupMessages returns the system prompt and user message content for
// the dedup-and-update LLM call.
func BuildDedupMessages(existingSummary, newArticleText string) (systemPrompt, userMessage string, err error) {
	var buf bytes.Buffer
	if err = dedupUserTemplate.Execute(&buf, dedupUserInput{
		ExistingSummary: strings.TrimSpace(existingSummary),
		NewArticleText:  strings.TrimSpace(newArticleText),
	}); err != nil {
		return "", "", fmt.Errorf("rendering dedup user template: %w", err)
	}
	return dedupSystemPrompt, buf.String(), nil
}
