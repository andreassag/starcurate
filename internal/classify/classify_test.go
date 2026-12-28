package classify

import (
	"strings"
	"testing"
	"time"

	"github.com/andreassag/starcurate/internal/config"
	"github.com/andreassag/starcurate/internal/github"
)

func TestParseAndValidate(t *testing.T) {
	allowed := []config.ListSpec{
		{Name: "Comparative & microbial genomics", Description: "Bacterial genomics"},
		{Name: "Containers & Infra"},
	}

	raw := "```json\n{\"lists\":[\"comparative & microbial genomics\",\"Unknown List\",\"Comparative & microbial genomics\"],\"tags\":[\"Pan Genome\",\"Bacteria\",\"pangenome\",\"CLI_tool\",\"a\",\"b\"],\"summary\":\"Builds pangenome graphs.\"}\n```"
	res, err := ParseAndValidate(raw, allowed)
	if err != nil {
		t.Fatalf("ParseAndValidate failed: %v", err)
	}
	if len(res.Lists) != 1 || res.Lists[0] != "Comparative & microbial genomics" {
		t.Fatalf("unexpected lists: %+v", res.Lists)
	}
	if len(res.Tags) != 5 || res.Tags[0] != "pan-genome" {
		t.Fatalf("unexpected tags: %+v", res.Tags)
	}
	if res.Summary != "Builds pangenome graphs." {
		t.Fatalf("unexpected summary: %q", res.Summary)
	}

	if _, err := ParseAndValidate(`{"lists":["Not Allowed"],"tags":[],"summary":"x"}`, allowed); err == nil {
		t.Fatal("expected error when no valid list returned")
	}

	sys := BuildSystemPrompt(allowed)
	if !strings.Contains(sys, "Comparative & microbial genomics: Bacterial genomics") {
		t.Fatalf("missing list description in prompt: %s", sys)
	}
	user := BuildUserPrompt(github.Repo{FullName: "org/repo", Description: "desc", Language: "Go", License: "MIT", Topics: []string{"cli"}, README: "hello"})
	if !strings.Contains(user, "Repository: org/repo") || !strings.Contains(user, "hello") {
		t.Fatalf("unexpected user prompt: %s", user)
	}
	schema := ResponseSchema(allowed)
	if schema["type"] != "OBJECT" {
		t.Fatalf("unexpected schema: %+v", schema)
	}
}

func TestStalenessAndMerge(t *testing.T) {
	now := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)

	arch := EvaluateStaleness(github.Repo{Archived: true}, now, 730)
	if !arch.Archived || !arch.Stale || arch.Reason != "archived on GitHub" {
		t.Fatalf("unexpected archived staleness: %+v", arch)
	}

	old := EvaluateStaleness(github.Repo{PushedAt: now.AddDate(-3, 0, 0)}, now, 730)
	if old.Archived || !old.Stale || !strings.Contains(old.Reason, "no push in") {
		t.Fatalf("unexpected old staleness: %+v", old)
	}

	fresh := EvaluateStaleness(github.Repo{PushedAt: now.AddDate(0, -2, 0)}, now, 730)
	if fresh.Stale {
		t.Fatalf("expected fresh repo not stale: %+v", fresh)
	}

	merged := MergeFinalLists([]string{"Containers & Infra"}, old, "Archived / Stale")
	if len(merged) != 2 || merged[1] != "Archived / Stale" {
		t.Fatalf("unexpected merged lists: %+v", merged)
	}
}
