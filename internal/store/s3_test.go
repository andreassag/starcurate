package store

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestS3StoreLoadSaveSigV4AndConflict(t *testing.T) {
	var (
		mu      sync.Mutex
		saved   []byte
		curETag string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=SCWACCESS/20261228/fr-par/s3/aws4_request") {
			t.Errorf("unexpected Authorization header: %q", r.Header.Get("Authorization"))
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.Header.Get("X-Amz-Date") != "20261228T120000Z" {
			t.Errorf("unexpected X-Amz-Date: %q", r.Header.Get("X-Amz-Date"))
		}
		if r.URL.Path != "/my-bucket/starcurate/state.json" {
			t.Errorf("unexpected path: %q", r.URL.Path)
		}

		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			if len(saved) == 0 {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("ETag", curETag)
			_, _ = w.Write(saved)
		case http.MethodPut:
			if im := r.Header.Get("If-Match"); im != "" && im != curETag {
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
			body, _ := io.ReadAll(r.Body)
			saved = body
			curETag = `"etag-v1"`
			w.Header().Set("ETag", curETag)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	s := NewS3Store(S3Config{
		Endpoint:  srv.URL,
		Region:    "fr-par",
		Bucket:    "my-bucket",
		Key:       "starcurate/state.json",
		AccessKey: "SCWACCESS",
		SecretKey: "SCWSECRET",
		PathStyle: true,
		Now:       func() time.Time { return time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC) },
	})

	ctx := context.Background()
	st, etag, err := s.Load(ctx)
	if err != nil {
		t.Fatalf("Load 404 failed: %v", err)
	}
	if etag != "" || len(st.Repos) != 0 {
		t.Fatalf("expected empty state on 404")
	}

	st.ActiveJobs = []ActiveJob{{JobID: "batches/123", Provider: "gemini", Model: "gemini-2.5-flash", EstimatedTokens: 420}}
	etag1, err := s.Save(ctx, st, "")
	if err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	if etag1 != `"etag-v1"` {
		t.Fatalf("unexpected etag: %q", etag1)
	}

	loaded, etag2, err := s.Load(ctx)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if etag2 != etag1 || len(loaded.ActiveJobs) != 1 || loaded.ActiveJobs[0].JobID != "batches/123" || loaded.EnqueuedTokens() != 420 {
		t.Fatalf("unexpected loaded state: %+v etag=%q", loaded, etag2)
	}

	if _, err := s.Save(ctx, loaded, `"wrong-etag"`); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict, got %v", err)
	}

	// Virtual-hosted-style URL and query canonicalization.
	vh := NewS3Store(S3Config{
		Endpoint:  "https://s3.fr-par.scw.cloud",
		Bucket:    "my-bucket",
		Key:       "dir/state.json",
		PathStyle: false,
	})
	gotURL, gotHost, err := vh.objectURL()
	if err != nil || gotHost != "my-bucket.s3.fr-par.scw.cloud" || gotURL != "https://my-bucket.s3.fr-par.scw.cloud/dir/state.json" {
		t.Fatalf("unexpected vhost url: %q host=%q err=%v", gotURL, gotHost, err)
	}
	if qs := canonicalQueryString(map[string][]string{"b": {"2"}, "a": {"1"}}); qs != "a=1&b=2" {
		t.Fatalf("unexpected canonical query: %q", qs)
	}
}
