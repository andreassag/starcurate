package classify

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/andreassag/starcurate/internal/config"
	"github.com/andreassag/starcurate/internal/github"
)

const (
	maxTags       = 5
	maxSummaryLen = 280
	maxLists      = 3
)

// Result is the validated structured output from the LLM classifier.
type Result struct {
	Lists   []string `json:"lists"`
	Tags    []string `json:"tags"`
	Summary string   `json:"summary"`
}

// Staleness captures deterministic archive/inactivity flags.
type Staleness struct {
	Archived bool
	Stale    bool
	Reason   string
}

// BuildSystemPrompt creates a compact system prompt grounded strictly in lists.
func BuildSystemPrompt(lists []config.ListSpec) string {
	var b strings.Builder
	b.WriteString("You categorize starred GitHub repositories into exact target lists.\n")
	b.WriteString("Return ONLY a valid JSON object with keys:\n")
	b.WriteString(`{"lists": ["..."], "tags": ["..."], "summary": "..."}` + "\n")
	b.WriteString("Rules:\n")
	b.WriteString("- Choose 1 to 3 list names from the allowed lists below. Never invent new list names.\n")
	b.WriteString("- Provide 2 to 5 concise lowercase kebab-case tags.\n")
	b.WriteString("- Write a 1-sentence summary (max 240 chars) explaining what problem the tool solves.\n")
	b.WriteString("- Do NOT assign an archived/stale list; lifecycle flags are handled separately.\n\n")
	b.WriteString("Allowed lists:\n")
	for _, l := range lists {
		if l.Description != "" {
			fmt.Fprintf(&b, "- %s: %s\n", l.Name, l.Description)
		} else {
			fmt.Fprintf(&b, "- %s\n", l.Name)
		}
	}
	return b.String()
}

// BuildUserPrompt formats compact repository metadata and bounded README text.
func BuildUserPrompt(repo github.Repo) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Repository: %s\n", repo.FullName)
	if repo.Description != "" {
		fmt.Fprintf(&b, "Description: %s\n", repo.Description)
	}
	if repo.Language != "" {
		fmt.Fprintf(&b, "Language: %s\n", repo.Language)
	}
	if repo.License != "" {
		fmt.Fprintf(&b, "License: %s\n", repo.License)
	}
	if len(repo.Topics) > 0 {
		fmt.Fprintf(&b, "Topics: %s\n", strings.Join(repo.Topics, ", "))
	}
	if !repo.PushedAt.IsZero() {
		fmt.Fprintf(&b, "Last push: %s\n", repo.PushedAt.UTC().Format("2006-01-02"))
	}
	fmt.Fprintf(&b, "Archived: %v\n", repo.Archived)
	if repo.README != "" {
		b.WriteString("\nREADME excerpt:\n")
		b.WriteString(repo.README)
		b.WriteByte('\n')
	}
	return b.String()
}

// ResponseSchema returns a JSON Schema constraining lists to the allowed names.
func ResponseSchema(lists []config.ListSpec) map[string]any {
	names := make([]string, 0, len(lists))
	for _, l := range lists {
		names = append(names, l.Name)
	}
	return map[string]any{
		"type": "OBJECT",
		"properties": map[string]any{
			"lists": map[string]any{
				"type": "ARRAY",
				"items": map[string]any{
					"type": "STRING",
					"enum": names,
				},
			},
			"tags": map[string]any{
				"type": "ARRAY",
				"items": map[string]any{
					"type": "STRING",
				},
			},
			"summary": map[string]any{
				"type": "STRING",
			},
		},
		"required": []string{"lists", "tags", "summary"},
	}
}

// ParseAndValidate parses the LLM JSON response and enforces allowed list membership.
func ParseAndValidate(raw string, allowed []config.ListSpec) (Result, error) {
	cleaned := stripMarkdownFences(strings.TrimSpace(raw))
	var parsed Result
	if err := json.Unmarshal([]byte(cleaned), &parsed); err != nil {
		return Result{}, fmt.Errorf("parse classification JSON: %w", err)
	}

	canonical := make(map[string]string, len(allowed))
	for _, l := range allowed {
		canonical[strings.ToLower(strings.TrimSpace(l.Name))] = l.Name
	}

	seenLists := make(map[string]struct{}, maxLists)
	var validLists []string
	for _, name := range parsed.Lists {
		key := strings.ToLower(strings.TrimSpace(name))
		canon, ok := canonical[key]
		if !ok {
			continue
		}
		if _, dup := seenLists[canon]; dup {
			continue
		}
		seenLists[canon] = struct{}{}
		validLists = append(validLists, canon)
		if len(validLists) == maxLists {
			break
		}
	}
	if len(validLists) == 0 {
		return Result{}, errors.New("classification returned zero valid allowed lists")
	}

	seenTags := make(map[string]struct{}, maxTags)
	var tags []string
	for _, t := range parsed.Tags {
		norm := normalizeTag(t)
		if norm == "" {
			continue
		}
		if _, dup := seenTags[norm]; dup {
			continue
		}
		seenTags[norm] = struct{}{}
		tags = append(tags, norm)
		if len(tags) == maxTags {
			break
		}
	}

	summary := strings.TrimSpace(parsed.Summary)
	if utf8.RuneCountInString(summary) > maxSummaryLen {
		runes := []rune(summary)
		summary = strings.TrimSpace(string(runes[:maxSummaryLen]))
	}

	return Result{
		Lists:   validLists,
		Tags:    tags,
		Summary: summary,
	}, nil
}

// EvaluateStaleness deterministically computes archived/stale flags from GitHub metadata.
func EvaluateStaleness(repo github.Repo, now time.Time, staleAfterDays int) Staleness {
	if repo.Archived {
		return Staleness{
			Archived: true,
			Stale:    true,
			Reason:   "archived on GitHub",
		}
	}
	if staleAfterDays > 0 && !repo.PushedAt.IsZero() {
		age := now.Sub(repo.PushedAt)
		threshold := time.Duration(staleAfterDays) * 24 * time.Hour
		if age > threshold {
			days := int(age.Hours() / 24)
			return Staleness{
				Archived: false,
				Stale:    true,
				Reason:   fmt.Sprintf("no push in %d days", days),
			}
		}
	}
	return Staleness{}
}

// MergeFinalLists appends staleListName alongside thematic lists when stale is true.
func MergeFinalLists(thematic []string, stale Staleness, staleListName string) []string {
	out := make([]string, 0, len(thematic)+1)
	seen := make(map[string]struct{}, len(thematic)+1)
	for _, l := range thematic {
		key := strings.ToLower(l)
		if _, ok := seen[key]; !ok {
			seen[key] = struct{}{}
			out = append(out, l)
		}
	}
	if stale.Stale && staleListName != "" {
		key := strings.ToLower(staleListName)
		if _, ok := seen[key]; !ok {
			out = append(out, staleListName)
		}
	}
	return out
}

func stripMarkdownFences(s string) string {
	if !strings.HasPrefix(s, "```") {
		return s
	}
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		s = s[idx+1:]
	}
	if idx := strings.LastIndex(s, "```"); idx >= 0 {
		s = s[:idx]
	}
	return strings.TrimSpace(s)
}

func normalizeTag(t string) string {
	t = strings.ToLower(strings.TrimSpace(t))
	var b strings.Builder
	prevDash := false
	for _, r := range t {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			prevDash = false
		case r == '-' || r == '_' || r == ' ':
			if b.Len() > 0 && !prevDash {
				b.WriteByte('-')
				prevDash = true
			}
		}
	}
	return strings.Trim(b.String(), "-")
}
