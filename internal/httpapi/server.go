package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/ayxworxfr/coding-agent-workbench/internal/agent"
	"github.com/ayxworxfr/coding-agent-workbench/internal/store"
)

type Server struct {
	addr  string
	log   *slog.Logger
	store *store.Store
	agent agent.Agent
	tasks TaskController
	token string
	srv   *http.Server
}

func New(addr string, log *slog.Logger, st *store.Store, ag agent.Agent, tasks TaskController, token string) *Server {
	s := &Server{addr: addr, log: log, store: st, agent: ag, tasks: tasks, token: token}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("GET /readyz", s.ready)
	mux.HandleFunc("GET /api/v1/sessions", s.sessions)
	mux.HandleFunc("GET /api/v1/providers", s.providers)
	mux.HandleFunc("GET /api/v1/tasks", s.requireToken(s.tasksList))
	mux.HandleFunc("GET /api/v1/tasks/{id}", s.requireToken(s.tasksDetail))
	mux.HandleFunc("POST /api/v1/tasks/{id}/prompt", s.requireToken(s.tasksPrompt))
	mux.HandleFunc("POST /api/v1/tasks/{id}/stop", s.requireToken(s.tasksStop))
	mux.HandleFunc("POST /api/v1/tasks/{id}/archive", s.requireToken(s.tasksArchive))
	s.srv = &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	return s
}

func (s *Server) Run(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.addr)
	if err != nil {
		return err
	}
	s.log.Info("http api listening", "addr", ln.Addr().String())
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = s.srv.Shutdown(shutdownCtx)
	}()
	if err := s.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"time":   time.Now().UTC().Format(time.RFC3339),
	})
}

func (s *Server) ready(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	version, err := s.agent.Health(ctx)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "not_ready", "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ready", "backend": s.agent.Name(), "kernel_version": version})
}

func (s *Server) sessions(w http.ResponseWriter, r *http.Request) {
	rows, err := s.store.ListSessions(r.Context(), 100)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if rows == nil {
		rows = []store.Session{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": rows})
}

func (s *Server) providers(w http.ResponseWriter, r *http.Request) {
	providers, err := s.agent.ListProviders(r.Context())
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	if providers == nil {
		providers = []agent.Provider{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"providers": providers})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
