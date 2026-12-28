package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/andreassag/starcurate/internal/config"
)

const (
	maxGraphQLResponseBytes = 16 * 1024 * 1024
	defaultMaxRetries       = 3
)

// Repo holds normalized repository metadata and a bounded README excerpt.
type Repo struct {
	NodeID      string    `json:"node_id"`
	FullName    string    `json:"full_name"`
	Description string    `json:"description,omitempty"`
	Language    string    `json:"language,omitempty"`
	License     string    `json:"license,omitempty"`
	PushedAt    time.Time `json:"pushed_at,omitzero"`
	StarredAt   time.Time `json:"starred_at"`
	Archived    bool      `json:"archived"`
	Topics      []string  `json:"topics,omitempty"`
	README      string    `json:"readme,omitempty"`
}

// UserList represents a GitHub Star List.
type UserList struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	IsPrivate   bool   `json:"isPrivate"`
}

// FetchOptions configures starred repository fetching and bounded README retrieval.
type FetchOptions struct {
	StopAt         map[string]struct{}
	MaxRepos       int
	IgnoreStopAt   bool
	ReadmeMaxBytes int
	Concurrency    int
}

// Client is a pure-stdlib GitHub GraphQL + REST client.
type Client struct {
	token      string
	apiURL     string
	httpClient *http.Client
	maxRetries int
}

// NewClient constructs a GitHub API client.
func NewClient(apiURL, token string, httpClient *http.Client) *Client {
	if apiURL == "" {
		apiURL = config.DefaultGitHubAPIURL
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	return &Client{
		token:      token,
		apiURL:     strings.TrimRight(apiURL, "/"),
		httpClient: httpClient,
		maxRetries: defaultMaxRetries,
	}
}

const starredReposQuery = `
query($cursor: String) {
  viewer {
    starredRepositories(first: 50, after: $cursor, orderBy: {field: STARRED_AT, direction: DESC}) {
      pageInfo {
        hasNextPage
        endCursor
      }
      edges {
        starredAt
        node {
          id
          nameWithOwner
          description
          primaryLanguage { name }
          licenseInfo { spdxId }
          pushedAt
          isArchived
          repositoryTopics(first: 15) {
            nodes { topic { name } }
          }
          readme: object(expression: "HEAD:README.md") {
            ... on Blob {
              text
              byteSize
              isTruncated
            }
          }
        }
      }
    }
  }
}`

type starredReposResponse struct {
	Viewer struct {
		StarredRepositories struct {
			PageInfo struct {
				HasNextPage bool   `json:"hasNextPage"`
				EndCursor   string `json:"endCursor"`
			} `json:"pageInfo"`
			Edges []struct {
				StarredAt time.Time `json:"starredAt"`
				Node      struct {
					ID              string `json:"id"`
					NameWithOwner   string `json:"nameWithOwner"`
					Description     string `json:"description"`
					PrimaryLanguage *struct {
						Name string `json:"name"`
					} `json:"primaryLanguage"`
					LicenseInfo *struct {
						SPDXID string `json:"spdxId"`
					} `json:"licenseInfo"`
					PushedAt         time.Time `json:"pushedAt"`
					IsArchived       bool      `json:"isArchived"`
					RepositoryTopics struct {
						Nodes []struct {
							Topic struct {
								Name string `json:"name"`
							} `json:"topic"`
						} `json:"nodes"`
					} `json:"repositoryTopics"`
					Readme *struct {
						Text string `json:"text"`
					} `json:"readme"`
				} `json:"node"`
			} `json:"edges"`
		} `json:"starredRepositories"`
	} `json:"viewer"`
}

// FetchStarredRepos retrieves starred repositories ordered newest-first,
// stopping early when encountering a repo already in opts.StopAt (unless IgnoreStopAt is set).
func (c *Client) FetchStarredRepos(ctx context.Context, opts FetchOptions) ([]Repo, error) {
	if opts.ReadmeMaxBytes <= 0 {
		opts.ReadmeMaxBytes = config.DefaultReadmeMaxBytes
	}
	if opts.Concurrency <= 0 {
		opts.Concurrency = config.DefaultFetchConcurrency
	}

	var repos []Repo
	var cursor *string
	stop := false

	for !stop {
		vars := map[string]any{"cursor": nil}
		if cursor != nil {
			vars["cursor"] = *cursor
		}
		var resp starredReposResponse
		if err := c.doGraphQL(ctx, starredReposQuery, vars, &resp); err != nil {
			return nil, fmt.Errorf("fetch starred repos: %w", err)
		}

		sr := resp.Viewer.StarredRepositories
		for _, edge := range sr.Edges {
			name := edge.Node.NameWithOwner
			if !opts.IgnoreStopAt && len(opts.StopAt) > 0 {
				if _, seen := opts.StopAt[name]; seen {
					stop = true
					break
				}
			}
			r := Repo{
				NodeID:      edge.Node.ID,
				FullName:    name,
				Description: strings.TrimSpace(edge.Node.Description),
				PushedAt:    edge.Node.PushedAt,
				StarredAt:   edge.StarredAt,
				Archived:    edge.Node.IsArchived,
			}
			if edge.Node.PrimaryLanguage != nil {
				r.Language = edge.Node.PrimaryLanguage.Name
			}
			if edge.Node.LicenseInfo != nil && edge.Node.LicenseInfo.SPDXID != "NOASSERTION" {
				r.License = edge.Node.LicenseInfo.SPDXID
			}
			for _, tn := range edge.Node.RepositoryTopics.Nodes {
				if tn.Topic.Name != "" {
					r.Topics = append(r.Topics, tn.Topic.Name)
				}
			}
			if edge.Node.Readme != nil && edge.Node.Readme.Text != "" {
				r.README = TruncateUTF8(edge.Node.Readme.Text, opts.ReadmeMaxBytes)
			}
			repos = append(repos, r)
			if opts.MaxRepos > 0 && len(repos) >= opts.MaxRepos {
				stop = true
				break
			}
		}

		if !sr.PageInfo.HasNextPage || sr.PageInfo.EndCursor == "" {
			break
		}
		next := sr.PageInfo.EndCursor
		cursor = &next
	}

	// Fallback REST README fetch for repos missing HEAD:README.md text.
	if err := c.fillMissingREADMEs(ctx, repos, opts.ReadmeMaxBytes, opts.Concurrency); err != nil {
		return nil, err
	}
	return repos, nil
}

func (c *Client) fillMissingREADMEs(ctx context.Context, repos []Repo, maxBytes, concurrency int) error {
	var missing []int
	for i := range repos {
		if repos[i].README == "" {
			missing = append(missing, i)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	if concurrency > len(missing) {
		concurrency = len(missing)
	}

	jobs := make(chan int, len(missing))
	for _, idx := range missing {
		jobs <- idx
	}
	close(jobs)

	var wg sync.WaitGroup
	for range concurrency {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				if ctx.Err() != nil {
					return
				}
				txt, err := c.FetchREADME(ctx, repos[idx].FullName, maxBytes)
				if err == nil && txt != "" {
					repos[idx].README = txt
				}
			}
		}()
	}
	wg.Wait()
	return ctx.Err()
}

// FetchREADME downloads raw README content via GitHub REST using a bounded io.LimitReader.
func (c *Client) FetchREADME(ctx context.Context, fullName string, maxBytes int) (string, error) {
	if maxBytes <= 0 {
		maxBytes = config.DefaultReadmeMaxBytes
	}
	owner, repo, ok := strings.Cut(fullName, "/")
	if !ok || owner == "" || repo == "" {
		return "", fmt.Errorf("invalid repo name %q", fullName)
	}
	endpoint := fmt.Sprintf("%s/repos/%s/%s/readme", c.apiURL, owner, repo)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/vnd.github.raw+json")
	req.Header.Set("User-Agent", "starcurate")

	resp, err := c.doWithRetry(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotFound {
		return "", nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("readme GET status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, int64(maxBytes)))
	if err != nil {
		return "", err
	}
	return TruncateUTF8(string(data), maxBytes), nil
}

const listUserListsQuery = `
query {
  viewer {
    lists(first: 32) {
      nodes {
        id
        name
        description
        isPrivate
      }
    }
  }
}`

type listUserListsResponse struct {
	Viewer struct {
		Lists struct {
			Nodes []UserList `json:"nodes"`
		} `json:"lists"`
	} `json:"viewer"`
}

// ListUserLists fetches up to 32 GitHub Star Lists for the authenticated viewer.
func (c *Client) ListUserLists(ctx context.Context) ([]UserList, error) {
	var resp listUserListsResponse
	if err := c.doGraphQL(ctx, listUserListsQuery, nil, &resp); err != nil {
		return nil, fmt.Errorf("list user lists: %w", err)
	}
	return resp.Viewer.Lists.Nodes, nil
}

const createUserListMutation = `
mutation($input: CreateUserListInput!) {
  createUserList(input: $input) {
    list {
      id
      name
      description
      isPrivate
    }
  }
}`

type createUserListResponse struct {
	CreateUserList struct {
		List UserList `json:"list"`
	} `json:"createUserList"`
}

// CreateUserList creates a new GitHub Star List.
func (c *Client) CreateUserList(ctx context.Context, name, description string, isPrivate bool) (UserList, error) {
	input := map[string]any{
		"name":        name,
		"description": description,
		"isPrivate":   isPrivate,
	}
	var resp createUserListResponse
	if err := c.doGraphQL(ctx, createUserListMutation, map[string]any{"input": input}, &resp); err != nil {
		return UserList{}, fmt.Errorf("create user list %q: %w", name, err)
	}
	return resp.CreateUserList.List, nil
}

// EnsureLists ensures every configured list exists on GitHub, creating missing ones,
// and returns a map of canonical list name -> GitHub UserList node ID.
func (c *Client) EnsureLists(ctx context.Context, specs []config.ListSpec, isPrivate bool) (map[string]string, error) {
	existing, err := c.ListUserLists(ctx)
	if err != nil {
		return nil, err
	}
	byLower := make(map[string]UserList, len(existing))
	for _, l := range existing {
		byLower[strings.ToLower(strings.TrimSpace(l.Name))] = l
	}

	out := make(map[string]string, len(specs))
	for _, spec := range specs {
		key := strings.ToLower(strings.TrimSpace(spec.Name))
		if found, ok := byLower[key]; ok {
			out[spec.Name] = found.ID
			continue
		}
		created, err := c.CreateUserList(ctx, spec.Name, spec.Description, isPrivate)
		if err != nil {
			return nil, err
		}
		out[spec.Name] = created.ID
		byLower[key] = created
	}
	return out, nil
}

const updateUserListsMutation = `
mutation($input: UpdateUserListsForItemInput!) {
  updateUserListsForItem(input: $input) {
    item {
      __typename
    }
  }
}`

// UpdateUserListsForItem replaces a repository's Star List memberships with listIDs.
func (c *Client) UpdateUserListsForItem(ctx context.Context, repoNodeID string, listIDs []string) error {
	if repoNodeID == "" {
		return errors.New("repoNodeID is required")
	}
	if len(listIDs) == 0 {
		return errors.New("at least one listID is required for strict-replace")
	}
	input := map[string]any{
		"itemId":  repoNodeID,
		"listIds": listIDs,
	}
	var resp map[string]any
	if err := c.doGraphQL(ctx, updateUserListsMutation, map[string]any{"input": input}, &resp); err != nil {
		return fmt.Errorf("update user lists for %s: %w", repoNodeID, err)
	}
	return nil
}

func (c *Client) doGraphQL(ctx context.Context, query string, variables map[string]any, out any) error {
	payload, err := json.Marshal(map[string]any{
		"query":     query,
		"variables": variables,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.apiURL+"/graphql", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "starcurate")

	resp, err := c.doWithRetry(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("github graphql status %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxGraphQLResponseBytes))
	if err != nil {
		return err
	}

	var env struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return fmt.Errorf("decode graphql envelope: %w", err)
	}
	if len(env.Errors) > 0 {
		msgs := make([]string, 0, len(env.Errors))
		for _, e := range env.Errors {
			msgs = append(msgs, e.Message)
		}
		return fmt.Errorf("github graphql errors: %s", strings.Join(msgs, "; "))
	}
	if out != nil && len(env.Data) > 0 {
		if err := json.Unmarshal(env.Data, out); err != nil {
			return fmt.Errorf("decode graphql data: %w", err)
		}
	}
	return nil
}

func (c *Client) doWithRetry(req *http.Request) (*http.Response, error) {
	var bodyBytes []byte
	if req.Body != nil {
		var err error
		bodyBytes, err = io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		_ = req.Body.Close()
	}

	var lastErr error
	for attempt := 0; attempt <= c.maxRetries; attempt++ {
		if attempt > 0 {
			delay := time.Duration(1<<(attempt-1)) * 250 * time.Millisecond
			select {
			case <-req.Context().Done():
				return nil, req.Context().Err()
			case <-time.After(delay):
			}
		}
		cloned := req.Clone(req.Context())
		if bodyBytes != nil {
			cloned.Body = io.NopCloser(bytes.NewReader(bodyBytes))
			cloned.ContentLength = int64(len(bodyBytes))
		}
		resp, err := c.httpClient.Do(cloned)
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			lastErr = fmt.Errorf("http %d", resp.StatusCode)
			if ra := resp.Header.Get("Retry-After"); ra != "" {
				if secs, parseErr := strconv.Atoi(ra); parseErr == nil && secs > 0 && secs <= 5 {
					_ = resp.Body.Close()
					select {
					case <-req.Context().Done():
						return nil, req.Context().Err()
					case <-time.After(time.Duration(secs) * time.Second):
					}
					continue
				}
			}
			_ = resp.Body.Close()
			continue
		}
		return resp, nil
	}
	return nil, lastErr
}

// TruncateUTF8 trims s to at most maxBytes without splitting a multi-byte UTF-8 rune
// and strips NUL bytes.
func TruncateUTF8(s string, maxBytes int) string {
	s = strings.ReplaceAll(s, "\x00", "")
	if len(s) <= maxBytes {
		return s
	}
	b := []byte(s[:maxBytes])
	for len(b) > 0 && !utf8.Valid(b) {
		b = b[:len(b)-1]
	}
	return string(b)
}
