package httpapi

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/ayxworxfr/coding-agent-workbench/internal/service"
)

// TaskController is the service surface behind the task control endpoints.
type TaskController interface {
	ListTasks(ctx context.Context, filter service.TaskFilter) (service.TaskList, error)
	GetTaskDetail(ctx context.Context, taskID string) (service.TaskDetail, error)
	SendToTask(ctx context.Context, taskID, text string) (service.SendResult, error)
	StopTask(ctx context.Context, taskID string) (service.StopResult, error)
	ArchiveTask(ctx context.Context, taskID string) (service.ArchiveResult, error)
}

type apiError struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

func (s *Server) requireToken(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		const prefix = "Bearer "
		header := r.Header.Get("Authorization")
		got := ""
		if strings.HasPrefix(header, prefix) {
			got = strings.TrimPrefix(header, prefix)
		}
		if s.token == "" || subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) != 1 {
			writeJSON(w, http.StatusUnauthorized, apiError{Code: "unauthorized", Error: "invalid or missing bearer token"})
			return
		}
		next(w, r)
	}
}

func writeTaskError(w http.ResponseWriter, err error) {
	status, code := http.StatusInternalServerError, "internal"
	switch {
	case errors.Is(err, service.ErrTaskNotFound):
		status, code = http.StatusNotFound, "not_found"
	case errors.Is(err, service.ErrTaskArchived):
		status, code = http.StatusGone, "archived"
	case errors.Is(err, service.ErrTaskUnreachable):
		status, code = http.StatusGone, "unreachable"
	case errors.Is(err, service.ErrTaskQueueFull):
		status, code = http.StatusConflict, "queue_full"
	case errors.Is(err, service.ErrTaskBusy):
		status, code = http.StatusConflict, "busy"
	case errors.Is(err, service.ErrTaskStopUnconfirmed):
		status, code = http.StatusConflict, "stop_unconfirmed"
	case errors.Is(err, service.ErrTaskCompacting):
		status, code = http.StatusServiceUnavailable, "compacting"
	case errors.Is(err, service.ErrTaskEmptyText):
		status, code = http.StatusBadRequest, "bad_request"
	}
	writeJSON(w, status, apiError{Code: code, Error: err.Error()})
}

func (s *Server) tasksList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	state := strings.TrimSpace(q.Get("state"))
	if state == "" {
		state = "active"
	}
	if state != "active" && state != "all" {
		writeJSON(w, http.StatusBadRequest, apiError{Code: "bad_request", Error: "state must be active or all"})
		return
	}
	limit := 0
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			writeJSON(w, http.StatusBadRequest, apiError{Code: "bad_request", Error: "limit must be a positive integer"})
			return
		}
		limit = n
	}
	includeArchived := false
	if raw := q.Get("include_archived"); raw != "" {
		b, err := strconv.ParseBool(raw)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, apiError{Code: "bad_request", Error: "include_archived must be a boolean"})
			return
		}
		includeArchived = b
	}
	filter := service.TaskFilter{State: state, Query: q.Get("query"), Limit: limit, IncludeArchived: includeArchived}
	list, err := s.tasks.ListTasks(r.Context(), filter)
	if err != nil {
		writeTaskError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) tasksDetail(w http.ResponseWriter, r *http.Request) {
	detail, err := s.tasks.GetTaskDetail(r.Context(), r.PathValue("id"))
	if err != nil {
		writeTaskError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

func (s *Server) tasksPrompt(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Text string `json:"text"`
	}
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Code: "bad_request", Error: "invalid JSON body"})
		return
	}
	text := strings.TrimSpace(body.Text)
	if text == "" {
		writeJSON(w, http.StatusBadRequest, apiError{Code: "bad_request", Error: "text is required"})
		return
	}
	res, err := s.tasks.SendToTask(r.Context(), r.PathValue("id"), text)
	if err != nil {
		writeTaskError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) tasksStop(w http.ResponseWriter, r *http.Request) {
	res, err := s.tasks.StopTask(r.Context(), r.PathValue("id"))
	if err != nil {
		writeTaskError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) tasksArchive(w http.ResponseWriter, r *http.Request) {
	res, err := s.tasks.ArchiveTask(r.Context(), r.PathValue("id"))
	if err != nil {
		writeTaskError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}
