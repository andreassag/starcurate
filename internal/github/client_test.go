package github

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/andreassag/starcurate/internal/config"
)

func TestFetchStarredReposAndEnsureLists(t *testing.T) {
	created := 0
	var updatedInput map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/owner/no-readme-gql/readme" {
			_, _ = w.Write([]byte(strings.Repeat("a", 2000)))
			return
		}
		if r.URL.Path != "/graphql" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		_ = json.Unmarshal(body, &req)

		switch {
		case strings.Contains(req.Query, "starredRepositories"):
			_, _ = w.Write([]byte(`{
				"data": {
					"viewer": {
						"starredRepositories": {
							"pageInfo": {"hasNextPage": false, "endCursor": ""},
							"edges": [
								{
									"starredAt": "2026-12-20T10:00:00Z",
									"node": {
										"id": "R_1",
										"nameWithOwner": "owner/has-readme",
										"description": "Cool tool",
										"primaryLanguage": {"name": "Go"},
										"licenseInfo": {"spdxId": "Apache-2.0"},
										"pushedAt": "2026-12-19T10:00:00Z",
										"isArchived": false,
										"repositoryTopics": {"nodes": [{"topic": {"name": "cli"}}]},
										"readme": {"text": "# Hello"}
									}
								},
								{
									"starredAt": "2026-12-18T10:00:00Z",
									"node": {
										"id": "R_2",
										"nameWithOwner": "owner/no-readme-gql",
										"description": "Fallback readme",
										"pushedAt": "2022-01-01T00:00:00Z",
										"isArchived": true,
										"repositoryTopics": {"nodes": []},
										"readme": null
									}
								}
							]
						}
					}
				}
			}`))
		case strings.Contains(req.Query, "lists(first: 32)"):
			_, _ = w.Write([]byte(`{"data":{"viewer":{"lists":{"nodes":[{"id":"UL_1","name":"Existing List","isPrivate":false}]}}}}`))
		case strings.Contains(req.Query, "createUserList"):
			created++
			_, _ = w.Write([]byte(`{"data":{"createUserList":{"list":{"id":"UL_2","name":"New List","isPrivate":false}}}}`))
		case strings.Contains(req.Query, "updateUserListsForItem"):
			updatedInput = req.Variables["input"].(map[string]any)
			_, _ = w.Write([]byte(`{"data":{"updateUserListsForItem":{"item":{"__typename":"Repository"}}}}`))
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "ghp_test", srv.Client())
	ctx := context.Background()

	repos, err := c.FetchStarredRepos(ctx, FetchOptions{ReadmeMaxBytes: 1024, Concurrency: 2})
	if err != nil {
		t.Fatalf("FetchStarredRepos failed: %v", err)
	}
	if len(repos) != 2 {
		t.Fatalf("expected 2 repos, got %d", len(repos))
	}
	if repos[0].README != "# Hello" || repos[0].License != "Apache-2.0" {
		t.Fatalf("unexpected repo[0]: %+v", repos[0])
	}
	if len(repos[1].README) != 1024 || !repos[1].Archived {
		t.Fatalf("expected REST fallback readme truncated to 1024 bytes, got len=%d", len(repos[1].README))
	}

	// Skip test: skipping the newest repo still returns subsequent stars.
	skipped, err := c.FetchStarredRepos(ctx, FetchOptions{
		Skip: map[string]struct{}{"owner/has-readme": {}},
	})
	if err != nil {
		t.Fatalf("Skip fetch failed: %v", err)
	}
	if len(skipped) != 1 || skipped[0].FullName != "owner/no-readme-gql" {
		t.Fatalf("unexpected Skip result: %+v", skipped)
	}

	ids, err := c.EnsureLists(ctx, []config.ListSpec{
		{Name: "Existing List"},
		{Name: "New List", Description: "desc"},
	}, false)
	if err != nil {
		t.Fatalf("EnsureLists failed: %v", err)
	}
	if created != 1 || ids["Existing List"] != "UL_1" || ids["New List"] != "UL_2" {
		t.Fatalf("unexpected EnsureLists result: created=%d ids=%+v", created, ids)
	}

	if err := c.UpdateUserListsForItem(ctx, "R_1", []string{"UL_1", "UL_2"}); err != nil {
		t.Fatalf("UpdateUserListsForItem failed: %v", err)
	}
	if updatedInput["itemId"] != "R_1" {
		t.Fatalf("unexpected mutation input: %+v", updatedInput)
	}

	if got := TruncateUTF8("hello 🌍", 8); got != "hello " {
		t.Fatalf("expected UTF-8 safe truncation, got %q", got)
	}
	_ = time.Second
}
