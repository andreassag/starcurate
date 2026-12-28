package httpapi

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/andreassag/starcurate/internal/pipeline"
)

const maxTriggerBodyBytes = 4096

// Runner abstracts pipeline operations served over HTTP.
type Runner interface {
	Submit(ctx context.Context, opts pipeline.SubmitOptions) (pipeline.SubmitSummary, error)
	Collect(ctx context.Context, opts pipeline.CollectOptions) (pipeline.CollectSummary, error)
}

// Server exposes /healthz, /submit, /collect, and body-dispatched POST /.
type Server struct {
	runner               Runner
	providerName         string
	triggerAuthToken     string
	allowUnauthenticated bool
	logger               *slog.Logger
	mux                  *http.ServeMux
}

// New constructs an HTTP handler server.
func New(runner Runner, providerName, triggerAuthToken string, allowUnauthenticated bool, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	s := &Server{
		runner:               runner,
		providerName:         providerName,
		triggerAuthToken:     triggerAuthToken,
		allowUnauthenticated: allowUnauthenticated,
		logger:               logger,
		mux:                  http.NewServeMux(),
	}
	s.mux.HandleFunc("GET /healthz", s.handleHealth)
	s.mux.HandleFunc("POST /submit", s.withAuth(s.handleSubmit))
	s.mux.HandleFunc("POST /collect", s.withAuth(s.handleCollect))
	s.mux.HandleFunc("POST /", s.withAuth(s.handleDispatch))
	return s
}

// Handler returns the underlying http.Handler.
func (s *Server) Handler() http.Handler {
	return s.mux
}

func (s *Server) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.allowUnauthenticated {
			got := extractToken(r)
			if s.triggerAuthToken == "" || subtle.ConstantTimeCompare([]byte(got), []byte(s.triggerAuthToken)) != 1 {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
				return
			}
		}
		next(w, r)
	}
}

func extractToken(r *http.Request) string {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	return strings.TrimSpace(r.Header.Get("X-Trigger-Token"))
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{
		"status":   "ok",
		"provider": s.providerName,
	})
}

func (s *Server) handleSubmit(w http.ResponseWriter, r *http.Request) {
	res, err := s.runner.Submit(r.Context(), pipeline.SubmitOptions{})
	if err != nil {
		s.logger.Error("submit failed", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleCollect(w http.ResponseWriter, r *http.Request) {
	res, err := s.runner.Collect(r.Context(), pipeline.CollectOptions{})
	if err != nil {
		s.logger.Error("collect failed", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDispatch(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxTriggerBodyBytes))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "failed to read body"})
		return
	}
	var payload struct {
		Action string `json:"action"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	switch strings.ToLower(strings.TrimSpace(payload.Action)) {
	case "submit":
		s.handleSubmit(w, r)
	case "collect":
		s.handleCollect(w, r)
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "action must be 'submit' or 'collect'"})
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
