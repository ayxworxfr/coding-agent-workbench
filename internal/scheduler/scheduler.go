// Package scheduler runs workbench's own cron-based tasks. Scheduling is
// independent of the configured agent backend: shell tasks need no kernel,
// and prompt tasks go through the same Service path as normal chat turns.
package scheduler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/ayxworxfr/coding-agent-workbench/internal/store"
)

const (
	taskTimeout   = 10 * time.Minute
	catchUpGrace  = 30 * time.Minute
	maxOutputSize = 64 << 10
)

// ErrSessionBusy is returned by PromptRunner when the target session already
// has an active turn. The scheduler retries for a short window before marking
// the run skipped instead of reporting success or failure.
var ErrSessionBusy = errors.New("session busy")

type Task struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Cron   string `json:"cron"`
	TZ     string `json:"tz"`
	Action Action `json:"action"`
}

type Action struct {
	Type     string `json:"type"`
	Command  string `json:"command,omitempty"`
	Prompt   string `json:"prompt,omitempty"`
	Platform string `json:"platform,omitempty"`
	UserID   string `json:"user_id,omitempty"`
	ChatID   string `json:"chat_id,omitempty"`
	ThreadID string `json:"thread_id,omitempty"`
}

type fileConfig struct {
	Tasks []Task `json:"tasks"`
}

// PromptRunner submits a scheduled prompt through the configured backend.
type PromptRunner func(ctx context.Context, action Action) error

type Scheduler struct {
	st      *store.Store
	log     *slog.Logger
	workdir string
	prompt  PromptRunner
	now     func() time.Time

	busyRetryFor   time.Duration
	busyRetryEvery time.Duration

	mu    sync.Mutex
	tasks []*runtimeTask
	wg    sync.WaitGroup
}

type runtimeTask struct {
	def     Task
	spec    *Schedule
	next    time.Time
	running bool
}

func LoadFile(path string) ([]Task, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read schedules: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var cfg fileConfig
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("parse schedules %s: %w", path, err)
	}
	if len(cfg.Tasks) == 0 {
		return nil, fmt.Errorf("parse schedules %s: no tasks configured", path)
	}
	return cfg.Tasks, nil
}

func New(tasks []Task, st *store.Store, workdir string, log *slog.Logger, prompt PromptRunner) (*Scheduler, error) {
	if log == nil {
		log = slog.Default()
	}
	if workdir == "" {
		workdir = "."
	}
	seen := make(map[string]bool, len(tasks))
	compiled := make([]*runtimeTask, 0, len(tasks))
	for i, task := range tasks {
		task.ID = strings.TrimSpace(task.ID)
		task.Name = strings.TrimSpace(task.Name)
		task.Cron = strings.TrimSpace(task.Cron)
		task.TZ = strings.TrimSpace(task.TZ)
		if task.ID == "" {
			return nil, fmt.Errorf("scheduled task #%d: id is required", i+1)
		}
		if seen[task.ID] {
			return nil, fmt.Errorf("scheduled task %q: duplicate id", task.ID)
		}
		seen[task.ID] = true
		if task.Name == "" {
			task.Name = task.ID
		}
		loc := time.Local
		if task.TZ != "" {
			var err error
			loc, err = time.LoadLocation(task.TZ)
			if err != nil {
				return nil, fmt.Errorf("scheduled task %q: invalid tz %q: %w", task.ID, task.TZ, err)
			}
		}
		spec, err := ParseSchedule(task.Cron, loc)
		if err != nil {
			return nil, fmt.Errorf("scheduled task %q: %w", task.ID, err)
		}
		task.Action.Type = strings.ToLower(strings.TrimSpace(task.Action.Type))
		switch task.Action.Type {
		case "shell":
			if strings.TrimSpace(task.Action.Command) == "" {
				return nil, fmt.Errorf("scheduled task %q: shell action requires command", task.ID)
			}
		case "prompt":
			if strings.TrimSpace(task.Action.Prompt) == "" {
				return nil, fmt.Errorf("scheduled task %q: prompt action requires prompt", task.ID)
			}
			if task.Action.Platform == "" || task.Action.UserID == "" || task.Action.ChatID == "" {
				return nil, fmt.Errorf("scheduled task %q: prompt action requires platform, user_id and chat_id", task.ID)
			}
			if prompt == nil {
				return nil, fmt.Errorf("scheduled task %q: prompt runner is not configured", task.ID)
			}
		default:
			return nil, fmt.Errorf("scheduled task %q: unsupported action type %q", task.ID, task.Action.Type)
		}
		compiled = append(compiled, &runtimeTask{def: task, spec: spec})
	}
	return &Scheduler{
		st:             st,
		log:            log,
		workdir:        workdir,
		prompt:         prompt,
		now:            time.Now,
		busyRetryFor:   15 * time.Minute,
		busyRetryEvery: 2 * time.Minute,
		tasks:          compiled,
	}, nil
}

func (s *Scheduler) Start(ctx context.Context) {
	if len(s.tasks) == 0 {
		return
	}
	now := s.now()
	for _, task := range s.tasks {
		task.next = s.initialNext(ctx, task, now)
		s.log.Info("scheduled task registered",
			"task", task.def.ID, "name", task.def.Name,
			"cron", task.def.Cron, "next", task.next.Format(time.RFC3339))
	}
	s.wg.Add(1)
	go s.loop(ctx)
}

func (s *Scheduler) Wait() { s.wg.Wait() }

func (s *Scheduler) loop(ctx context.Context) {
	defer s.wg.Done()
	for {
		if ctx.Err() != nil {
			return
		}
		now := s.now()
		var earliest time.Time
		type dueTask struct {
			task  *runtimeTask
			start time.Time
		}
		var due []dueTask

		s.mu.Lock()
		for _, task := range s.tasks {
			if !task.next.After(now) {
				start := now
				task.next = task.spec.Next(now)
				if task.next.IsZero() {
					task.next = now.AddDate(10, 0, 0)
				}
				if task.running {
					s.log.Warn("scheduled task skipped: previous run still active", "task", task.def.ID)
				} else {
					task.running = true
					due = append(due, dueTask{task: task, start: start})
				}
				continue
			}
			if earliest.IsZero() || task.next.Before(earliest) {
				earliest = task.next
			}
		}
		s.mu.Unlock()

		if len(due) > 0 {
			for _, item := range due {
				s.saveState(ctx, item.task.def.ID, item.start, "running")
				s.wg.Add(1)
				go s.execute(ctx, item.task, item.start)
			}
			continue
		}

		wait := time.Until(earliest)
		if wait < 0 {
			wait = 0
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (s *Scheduler) initialNext(ctx context.Context, task *runtimeTask, now time.Time) time.Time {
	if s.st == nil {
		return task.spec.Next(now)
	}
	state, found, err := s.st.GetScheduledTaskState(ctx, task.def.ID)
	if err != nil {
		s.log.Warn("load scheduled task state failed", "task", task.def.ID, "error", err)
		return task.spec.Next(now)
	}
	if !found || state.LastRunAt.IsZero() {
		return task.spec.Next(now)
	}
	next := task.spec.Next(state.LastRunAt)
	if next.IsZero() {
		return task.spec.Next(now)
	}
	if next.After(now) {
		return next
	}
	if now.Sub(next) <= catchUpGrace {
		s.log.Info("catching up missed scheduled task", "task", task.def.ID, "scheduled", next.Format(time.RFC3339))
		return now
	}
	s.log.Info("skipping stale missed scheduled runs", "task", task.def.ID, "scheduled", next.Format(time.RFC3339))
	return task.spec.Next(now)
}

func (s *Scheduler) execute(ctx context.Context, task *runtimeTask, start time.Time) {
	defer s.wg.Done()
	defer func() {
		s.mu.Lock()
		task.running = false
		s.mu.Unlock()
	}()

	var err error
	switch task.def.Action.Type {
	case "shell":
		err = s.runShell(ctx, task.def)
	case "prompt":
		err = s.runPrompt(ctx, task)
	}
	status := "ok"
	switch {
	case err == nil:
		s.log.Info("scheduled task finished", "task", task.def.ID, "type", task.def.Action.Type)
	case errors.Is(err, ErrSessionBusy):
		status = "skipped"
		s.log.Warn("scheduled task skipped: session busy", "task", task.def.ID, "type", task.def.Action.Type)
	default:
		status = "failed"
		s.log.Warn("scheduled task failed", "task", task.def.ID, "type", task.def.Action.Type, "error", err)
	}
	s.saveState(ctx, task.def.ID, start, status)
}

func (s *Scheduler) runPrompt(ctx context.Context, task *runtimeTask) error {
	deadline := s.now().Add(s.busyRetryFor)
	for {
		err := s.prompt(ctx, task.def.Action)
		if err == nil || !errors.Is(err, ErrSessionBusy) {
			return err
		}
		if s.now().Add(s.busyRetryEvery).After(deadline) {
			return err
		}
		s.log.Info("scheduled prompt waiting for busy session",
			"task", task.def.ID, "retry_in", s.busyRetryEvery)
		timer := time.NewTimer(s.busyRetryEvery)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (s *Scheduler) runShell(ctx context.Context, task Task) error {
	runCtx, cancel := context.WithTimeout(ctx, taskTimeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "bash", "-c", task.Action.Command)
	cmd.Dir = s.workdir
	cmd.Env = append(os.Environ(), "WORKBENCH_SCHEDULED_TASK="+task.ID)
	out := &limitedBuffer{limit: maxOutputSize}
	cmd.Stdout = out
	cmd.Stderr = out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("shell command failed: %w (output %d bytes)", err, out.Len())
	}
	return nil
}

func (s *Scheduler) saveState(ctx context.Context, taskID string, runAt time.Time, status string) {
	if s.st == nil {
		return
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	err := s.st.SaveScheduledTaskState(saveCtx, store.ScheduledTaskState{
		TaskID:     taskID,
		LastRunAt:  runAt,
		LastStatus: status,
	})
	if err != nil {
		s.log.Warn("save scheduled task state failed", "task", taskID, "error", err)
	}
}

type limitedBuffer struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.buf.Len() < b.limit {
		room := b.limit - b.buf.Len()
		if len(p) > room {
			p = p[:room]
		}
		_, _ = b.buf.Write(p)
	}
	return n, nil
}

func (b *limitedBuffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Len()
}
