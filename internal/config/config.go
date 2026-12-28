package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
)

const (
	// MaxGitHubLists is GitHub's hard limit on Star Lists per user.
	MaxGitHubLists = 32

	// Baked-in operational constants.
	GitHubAPIURL     = "https://api.github.com"
	FetchConcurrency = 2
	ReadmeMaxBytes   = 6144
	MaxBatchSize     = 50
	MaxPayloadBytes  = 16 * 1024 * 1024 // 16 MiB, safely under Gemini's 20 MB inline limit

	DefaultLLMConcurrentBatchRequests = 5
	DefaultLLMBatchEnqueuedTokens     = 3000000
	DefaultStaleListName              = "Archived / Stale"
	DefaultStaleAfterDays             = 730
	DefaultS3Region                   = "fr-par"
	DefaultS3Key                      = "starcurate/state.json"
	DefaultPort                       = "8080"
	DefaultLogLevel                   = "info"
	DefaultStateBackendCLI            = "file"
	DefaultStateBackendServe          = "s3"
)

// ListSpec represents a target GitHub Star List and optional inclusion guidance.
type ListSpec struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// Config holds all runtime configuration loaded from environment variables.
type Config struct {
	// GitHub
	GitHubToken        string
	GitHubListsPrivate bool

	// LLM
	LLMAPIKey                  string
	LLMModel                   string
	LLMConcurrentBatchRequests int
	LLMBatchEnqueuedTokens     int

	// Classification
	AllowedLists   []ListSpec
	StaleListName  string
	StaleAfterDays int

	// State backend
	StateBackend string
	StateFile    string
	S3Endpoint   string
	S3Region     string
	S3Bucket     string
	S3Key        string
	S3AccessKey  string
	S3SecretKey  string
	S3PathStyle  bool

	// HTTP server
	Port                 string
	TriggerAuthToken     string
	AllowUnauthenticated bool
	LogLevel             string
}

// LoadFromEnv reads and validates configuration from process environment variables.
// defaultStateBackend is used when STATE_BACKEND is unset (e.g. "s3" for server, "file" for CLI).
func LoadFromEnv(defaultStateBackend string) (*Config, error) {
	cfg := &Config{
		GitHubToken:                strings.TrimSpace(os.Getenv("GITHUB_TOKEN")),
		GitHubListsPrivate:         envBool("GITHUB_LISTS_PRIVATE", false),
		LLMAPIKey:                  strings.TrimSpace(os.Getenv("LLM_API_KEY")),
		LLMModel:                   strings.TrimSpace(os.Getenv("LLM_MODEL")),
		LLMConcurrentBatchRequests: envInt("LLM_CONCURRENT_BATCH_REQUESTS", DefaultLLMConcurrentBatchRequests),
		LLMBatchEnqueuedTokens:     envInt("LLM_BATCH_ENQUEUED_TOKENS", DefaultLLMBatchEnqueuedTokens),
		StaleAfterDays:             envInt("STALE_AFTER_DAYS", DefaultStaleAfterDays),
		StateBackend:               strings.ToLower(envOrDefault("STATE_BACKEND", defaultStateBackend)),
		StateFile:                  strings.TrimSpace(os.Getenv("STATE_FILE")),
		S3Endpoint:                 strings.TrimSpace(os.Getenv("S3_ENDPOINT")),
		S3Region:                   envOrDefault("S3_REGION", DefaultS3Region),
		S3Bucket:                   strings.TrimSpace(os.Getenv("S3_BUCKET")),
		S3Key:                      envOrDefault("S3_KEY", DefaultS3Key),
		S3AccessKey:                strings.TrimSpace(os.Getenv("S3_ACCESS_KEY")),
		S3SecretKey:                strings.TrimSpace(os.Getenv("S3_SECRET_KEY")),
		S3PathStyle:                envBool("S3_PATH_STYLE", true),
		Port:                       envOrDefault("PORT", DefaultPort),
		TriggerAuthToken:           strings.TrimSpace(os.Getenv("TRIGGER_AUTH_TOKEN")),
		AllowUnauthenticated:       envBool("ALLOW_UNAUTHENTICATED", false),
		LogLevel:                   strings.ToLower(envOrDefault("LOG_LEVEL", DefaultLogLevel)),
	}

	if v, ok := os.LookupEnv("STALE_LIST_NAME"); ok {
		cfg.StaleListName = strings.TrimSpace(v)
	} else {
		cfg.StaleListName = DefaultStaleListName
	}

	lists, err := parseAllowedLists(os.Getenv("ALLOWED_LISTS_JSON"), os.Getenv("ALLOWED_LISTS"))
	if err != nil {
		return nil, err
	}
	cfg.AllowedLists = lists

	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// Validate checks configuration constraints and required secrets.
func (c *Config) Validate() error {
	var errs []string

	if c.GitHubToken == "" {
		errs = append(errs, "GITHUB_TOKEN is required")
	}
	if c.LLMAPIKey == "" {
		errs = append(errs, "LLM_API_KEY is required")
	}
	if c.LLMConcurrentBatchRequests < 1 {
		errs = append(errs, "LLM_CONCURRENT_BATCH_REQUESTS must be >= 1")
	}
	if c.LLMBatchEnqueuedTokens < 0 {
		errs = append(errs, "LLM_BATCH_ENQUEUED_TOKENS must be >= 0")
	}
	if c.StaleAfterDays <= 0 {
		errs = append(errs, "STALE_AFTER_DAYS must be > 0")
	}
	if len(c.AllowedLists) == 0 {
		errs = append(errs, "ALLOWED_LISTS or ALLOWED_LISTS_JSON must specify at least one list")
	}
	if total := len(c.ManagedLists()); total > MaxGitHubLists {
		errs = append(errs, fmt.Sprintf("total managed GitHub lists (%d including STALE_LIST_NAME) exceeds GitHub limit of %d", total, MaxGitHubLists))
	}

	switch c.StateBackend {
	case "s3":
		if c.S3Endpoint == "" {
			errs = append(errs, "S3_ENDPOINT is required when STATE_BACKEND=s3")
		}
		if c.S3Bucket == "" {
			errs = append(errs, "S3_BUCKET is required when STATE_BACKEND=s3")
		}
		if c.S3AccessKey == "" {
			errs = append(errs, "S3_ACCESS_KEY is required when STATE_BACKEND=s3")
		}
		if c.S3SecretKey == "" {
			errs = append(errs, "S3_SECRET_KEY is required when STATE_BACKEND=s3")
		}
	case "file":
		if c.StateFile == "" {
			errs = append(errs, "STATE_FILE is required when STATE_BACKEND=file")
		}
	default:
		errs = append(errs, fmt.Sprintf("STATE_BACKEND must be 's3' or 'file' (got %q)", c.StateBackend))
	}

	if len(errs) > 0 {
		return errors.New("invalid configuration: " + strings.Join(errs, "; "))
	}
	return nil
}

// ValidateServerAuth enforces fail-closed authentication for the HTTP server.
func (c *Config) ValidateServerAuth() error {
	if !c.AllowUnauthenticated && c.TriggerAuthToken == "" {
		return errors.New("TRIGGER_AUTH_TOKEN is required unless ALLOW_UNAUTHENTICATED=true")
	}
	return nil
}

// ManagedLists returns AllowedLists plus StaleListName (if non-empty and not already present).
func (c *Config) ManagedLists() []ListSpec {
	out := make([]ListSpec, 0, len(c.AllowedLists)+1)
	seen := make(map[string]struct{}, len(c.AllowedLists)+1)
	for _, l := range c.AllowedLists {
		out = append(out, l)
		seen[strings.ToLower(l.Name)] = struct{}{}
	}
	if c.StaleListName != "" {
		if _, ok := seen[strings.ToLower(c.StaleListName)]; !ok {
			out = append(out, ListSpec{
				Name:        c.StaleListName,
				Description: "Repositories archived on GitHub or inactive beyond STALE_AFTER_DAYS.",
			})
		}
	}
	return out
}

// String implements fmt.Stringer with all secrets redacted.
func (c *Config) String() string {
	return fmt.Sprintf(
		"Config{GitHubToken:%s, LLMAPIKey:%s, LLMModel:%q, ConcurrentBatches:%d, EnqueuedTokens:%d, AllowedLists:%d, StaleList:%q, StaleDays:%d, StateBackend:%q, S3Bucket:%q, S3Key:%q, S3SecretKey:%s, TriggerAuth:%s, AllowUnauth:%v, Port:%q}",
		redact(c.GitHubToken),
		redact(c.LLMAPIKey),
		c.LLMModel,
		c.LLMConcurrentBatchRequests,
		c.LLMBatchEnqueuedTokens,
		len(c.AllowedLists),
		c.StaleListName,
		c.StaleAfterDays,
		c.StateBackend,
		c.S3Bucket,
		c.S3Key,
		redact(c.S3SecretKey),
		redact(c.TriggerAuthToken),
		c.AllowUnauthenticated,
		c.Port,
	)
}

// LogValue implements slog.LogValuer with all secrets redacted.
func (c *Config) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("github_token", redact(c.GitHubToken)),
		slog.String("llm_api_key", redact(c.LLMAPIKey)),
		slog.String("llm_model", c.LLMModel),
		slog.Int("llm_concurrent_batch_requests", c.LLMConcurrentBatchRequests),
		slog.Int("llm_batch_enqueued_tokens", c.LLMBatchEnqueuedTokens),
		slog.Int("allowed_lists_count", len(c.AllowedLists)),
		slog.String("stale_list_name", c.StaleListName),
		slog.Int("stale_after_days", c.StaleAfterDays),
		slog.String("state_backend", c.StateBackend),
		slog.String("s3_bucket", c.S3Bucket),
		slog.String("s3_key", c.S3Key),
		slog.String("s3_secret_key", redact(c.S3SecretKey)),
		slog.String("trigger_auth_token", redact(c.TriggerAuthToken)),
		slog.Bool("allow_unauthenticated", c.AllowUnauthenticated),
		slog.String("port", c.Port),
	)
}

func parseAllowedLists(jsonRaw, csvRaw string) ([]ListSpec, error) {
	jsonRaw = strings.TrimSpace(jsonRaw)
	if jsonRaw != "" {
		// Try array of objects first.
		var objs []ListSpec
		if err := json.Unmarshal([]byte(jsonRaw), &objs); err == nil {
			return normalizeLists(objs)
		}
		// Fallback to array of strings.
		var strs []string
		if err := json.Unmarshal([]byte(jsonRaw), &strs); err == nil {
			specs := make([]ListSpec, 0, len(strs))
			for _, s := range strs {
				specs = append(specs, ListSpec{Name: s})
			}
			return normalizeLists(specs)
		}
		return nil, errors.New("ALLOWED_LISTS_JSON must be a JSON array of strings or {name, description} objects")
	}

	csvRaw = strings.TrimSpace(csvRaw)
	if csvRaw == "" {
		return nil, nil
	}
	parts := strings.Split(csvRaw, ",")
	specs := make([]ListSpec, 0, len(parts))
	for _, p := range parts {
		specs = append(specs, ListSpec{Name: p})
	}
	return normalizeLists(specs)
}

func normalizeLists(in []ListSpec) ([]ListSpec, error) {
	out := make([]ListSpec, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, item := range in {
		name := strings.TrimSpace(item.Name)
		if name == "" {
			continue
		}
		key := strings.ToLower(name)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, ListSpec{
			Name:        name,
			Description: strings.TrimSpace(item.Description),
		})
	}
	return out, nil
}

func envOrDefault(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}

func envBool(key string, def bool) bool {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return def
	}
	return b
}

func redact(secret string) string {
	if secret == "" {
		return ""
	}
	return "[REDACTED]"
}
