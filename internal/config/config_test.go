package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setBaseEnv(t *testing.T) {
	t.Helper()
	t.Setenv("GITHUB_TOKEN", "ghp_secret_token")
	t.Setenv("LLM_API_KEY", "llm_secret_key")
	t.Setenv("ALLOWED_LISTS", "Comparative & microbial genomics, Bio-Libraries & Formats")
	t.Setenv("STATE_BACKEND", "file")
	t.Setenv("STATE_FILE", "/tmp/state.json")
	t.Setenv("TRIGGER_AUTH_TOKEN", "trigger_secret")
	t.Setenv("ALLOWED_LISTS_JSON", "")
}

func TestLoadFromEnvValid(t *testing.T) {
	setBaseEnv(t)
	cfg, err := LoadFromEnv(DefaultStateBackendCLI)
	if err != nil {
		t.Fatalf("LoadFromEnv failed: %v", err)
	}
	if len(cfg.AllowedLists) != 2 {
		t.Fatalf("expected 2 allowed lists, got %d", len(cfg.AllowedLists))
	}
	if cfg.AllowedLists[0].Name != "Comparative & microbial genomics" {
		t.Fatalf("unexpected first list: %q", cfg.AllowedLists[0].Name)
	}
	if len(cfg.ManagedLists()) != 3 {
		t.Fatalf("expected 3 managed lists including stale list, got %d", len(cfg.ManagedLists()))
	}
	if err := cfg.ValidateServerAuth(); err != nil {
		t.Fatalf("expected valid server auth: %v", err)
	}
	if cfg.LLMConcurrentBatchRequests != DefaultLLMConcurrentBatchRequests {
		t.Fatalf("expected default concurrent batches %d, got %d", DefaultLLMConcurrentBatchRequests, cfg.LLMConcurrentBatchRequests)
	}
	if cfg.LLMBatchEnqueuedTokens != DefaultLLMBatchEnqueuedTokens {
		t.Fatalf("expected default enqueued tokens %d, got %d", DefaultLLMBatchEnqueuedTokens, cfg.LLMBatchEnqueuedTokens)
	}

	s := cfg.String()
	for _, secret := range []string{"ghp_secret_token", "llm_secret_key", "trigger_secret"} {
		if strings.Contains(s, secret) {
			t.Fatalf("secret %q leaked in String(): %s", secret, s)
		}
	}
	lv := cfg.LogValue().String()
	for _, secret := range []string{"ghp_secret_token", "llm_secret_key", "trigger_secret"} {
		if strings.Contains(lv, secret) {
			t.Fatalf("secret %q leaked in LogValue(): %s", secret, lv)
		}
	}
}

func TestLoadFromEnvJSONLists(t *testing.T) {
	setBaseEnv(t)
	t.Setenv("ALLOWED_LISTS_JSON", `[{"name":"Comparative & microbial genomics","description":"Prokaryotic genomics"},{"name":"Containers & Infra","description":"Runtimes"}]`)
	cfg, err := LoadFromEnv(DefaultStateBackendCLI)
	if err != nil {
		t.Fatalf("LoadFromEnv JSON failed: %v", err)
	}
	if len(cfg.AllowedLists) != 2 || cfg.AllowedLists[0].Description != "Prokaryotic genomics" {
		t.Fatalf("unexpected JSON lists: %+v", cfg.AllowedLists)
	}

	t.Setenv("ALLOWED_LISTS_JSON", `["List A", "List B", "List A"]`)
	cfg, err = LoadFromEnv(DefaultStateBackendCLI)
	if err != nil {
		t.Fatalf("LoadFromEnv string array JSON failed: %v", err)
	}
	if len(cfg.AllowedLists) != 2 {
		t.Fatalf("expected deduplicated 2 lists, got %+v", cfg.AllowedLists)
	}
}

func TestValidateErrors(t *testing.T) {
	setBaseEnv(t)
	t.Setenv("STATE_BACKEND", "s3")
	t.Setenv("S3_ENDPOINT", "")
	t.Setenv("S3_BUCKET", "")
	t.Setenv("S3_ACCESS_KEY", "")
	t.Setenv("S3_SECRET_KEY", "")
	if _, err := LoadFromEnv(DefaultStateBackendServe); err == nil {
		t.Fatal("expected error for missing S3 env vars")
	}

	setBaseEnv(t)
	t.Setenv("TRIGGER_AUTH_TOKEN", "")
	t.Setenv("ALLOW_UNAUTHENTICATED", "false")
	cfg, err := LoadFromEnv(DefaultStateBackendCLI)
	if err != nil {
		t.Fatalf("unexpected config error: %v", err)
	}
	if err := cfg.ValidateServerAuth(); err == nil {
		t.Fatal("expected ValidateServerAuth to fail closed")
	}

	t.Setenv("ALLOW_UNAUTHENTICATED", "true")
	cfg, err = LoadFromEnv(DefaultStateBackendCLI)
	if err != nil {
		t.Fatalf("unexpected config error: %v", err)
	}
	if err := cfg.ValidateServerAuth(); err != nil {
		t.Fatalf("expected ValidateServerAuth to allow unauthenticated: %v", err)
	}

	setBaseEnv(t)
	t.Setenv("LLM_CONCURRENT_BATCH_REQUESTS", "0")
	if _, err := LoadFromEnv(DefaultStateBackendCLI); err == nil {
		t.Fatal("expected error for LLM_CONCURRENT_BATCH_REQUESTS=0")
	}

	setBaseEnv(t)
	t.Setenv("LLM_BATCH_ENQUEUED_TOKENS", "-1")
	if _, err := LoadFromEnv(DefaultStateBackendCLI); err == nil {
		t.Fatal("expected error for LLM_BATCH_ENQUEUED_TOKENS=-1")
	}

	setBaseEnv(t)
	t.Setenv("LLM_CONCURRENT_BATCH_REQUESTS", "3")
	t.Setenv("LLM_BATCH_ENQUEUED_TOKENS", "0")
	cfg, err = LoadFromEnv(DefaultStateBackendCLI)
	if err != nil {
		t.Fatalf("expected unlimited enqueued tokens (0) to be valid: %v", err)
	}
	if cfg.LLMConcurrentBatchRequests != 3 || cfg.LLMBatchEnqueuedTokens != 0 {
		t.Fatalf("unexpected batch limits: concurrent=%d enqueued=%d", cfg.LLMConcurrentBatchRequests, cfg.LLMBatchEnqueuedTokens)
	}
}

func TestLoadDotEnv(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	content := "# comment\nSTARCURATE_TEST_A=\"hello\"\nexport STARCURATE_TEST_B=world\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STARCURATE_TEST_B", "preset")
	if err := LoadDotEnv(path); err != nil {
		t.Fatalf("LoadDotEnv failed: %v", err)
	}
	if got := os.Getenv("STARCURATE_TEST_A"); got != "hello" {
		t.Fatalf("expected hello, got %q", got)
	}
	if got := os.Getenv("STARCURATE_TEST_B"); got != "preset" {
		t.Fatalf("existing env var should not be overwritten, got %q", got)
	}
}
