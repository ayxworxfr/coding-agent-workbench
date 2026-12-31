package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
	"github.com/ayxworxfr/coding-agent-workbench/internal/store"
)

var (
	ErrTaskNotFound        = errors.New("task not found")
	ErrTaskArchived        = errors.New("task archived")
	ErrTaskUnreachable     = errors.New("task unreachable")
	ErrTaskEmptyText       = errors.New("task message is empty")
	ErrTaskQueueFull       = errors.New("task queue full")
	ErrTaskCompacting      = errors.New("task compacting")
	ErrTaskBusy            = errors.New("task busy")
	ErrTaskStopUnconfirmed = errors.New("task stop unconfirmed")
	ErrTaskSelf            = errors.New("task cannot send to itself")
)

const agentSourceMarker = "【AI 转达】"

const (
	maxTaskListBytes     = 4096
	defaultTaskListLimit = 20
	maxTaskListLimit     = 50
	taskActiveWindow     = 24 * time.Hour
	stalledAfter         = 15 * time.Minute
	taskTitleMaxRunes    = 60
	taskInputMaxRunes    = 120
	taskOutputTailRunes  = 300
)

// TaskRoute is the chat route exposed to kernels. It intentionally omits the
// platform user id; task_id resolves the owning session internally.
type TaskRoute struct {
	Platform string `json:"platform"`
	ChatID   string `json:"chat_id"`
	ThreadID string `json:"thread_id"`
}

type TaskSummary struct {
	TaskID          string     `json:"task_id"`
	Title           string     `json:"title"`
	Chat            TaskRoute  `json:"chat"`
	RunStatus       string     `json:"run_status"`
	Queued          int        `json:"queued"`
	WaitingApproval bool       `json:"waiting_approval"`
	LastActivityAt  *time.Time `json:"last_activity_at,omitempty"`
	Stalled         bool       `json:"stalled"`
	IsSelf          bool       `json:"is_self"`
	KernelSessionID string     `json:"kernel_session_id"`
}

type TaskList struct {
	Tasks   []TaskSummary `json:"tasks"`
	HasMore bool          `json:"has_more"`
}

type TaskToolCall struct {
	Tool   string `json:"tool"`
	Input  string `json:"input"`
	Status string `json:"status"`
}

type TaskDetail struct {
	TaskSummary
	RecentTools []TaskToolCall `json:"recent_tools"`
	OutputTail  string         `json:"output_tail,omitempty"`
	Reason      string         `json:"reason,omitempty"`
}

type TaskFilter struct {
	State           string
	Query           string
	Limit           int
	IncludeArchived bool
	IncludeSelf     bool
	SelfTaskID      int64
}

type SendResult struct {
	TaskID    string `json:"task_id"`
	Queued    int    `json:"queued"`
	RunStatus string `json:"run_status"`
}

type StopResult struct {
	TaskID          string `json:"task_id"`
	Stopped         bool   `json:"stopped"`
	Cleared         int    `json:"cleared"`
	KernelConfirmed bool   `json:"kernel_confirmed"`
}

type ArchiveResult struct {
	TaskID   string `json:"task_id"`
	Archived bool   `json:"archived"`
}

// StopTask reuses stopSessionResult so an abort the kernel does not confirm
// is reported as a failure and leaves the run and its queue untouched.
func (s *Service) StopTask(ctx context.Context, taskID string) (StopResult, error) {
	id, err := parseTaskID(taskID)
	if err != nil {
		return StopResult{}, ErrTaskNotFound
	}
	row, err := s.store.GetSessionByID(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return StopResult{}, ErrTaskNotFound
	}
	if err != nil {
		return StopResult{}, err
	}
	in := domain.Inbound{
		Kind:     domain.InboundMessage,
		Platform: domain.Platform(row.Platform),
		UserID:   row.UserID,
		ChatID:   row.ChatID,
		ThreadID: row.ThreadID,
	}
	sess, err := s.sessionFor(ctx, in)
	if err != nil {
		return StopResult{}, err
	}
	res, err := s.stopSessionResult(ctx, sess)
	if err != nil {
		return StopResult{}, fmt.Errorf("%w: %v", ErrTaskStopUnconfirmed, err)
	}
	return StopResult{
		TaskID:          taskIDFor(id),
		Stopped:         res.stopped,
		Cleared:         res.cleared,
		KernelConfirmed: res.stopped,
	}, nil
}

// ArchiveTask hides a task without deleting its row. A task with live work is
// rejected so archive cannot race with an active run or queue.
func (s *Service) ArchiveTask(ctx context.Context, taskID string) (ArchiveResult, error) {
	id, err := parseTaskID(taskID)
	if err != nil {
		return ArchiveResult{}, ErrTaskNotFound
	}
	row, err := s.store.GetSessionByID(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return ArchiveResult{}, ErrTaskNotFound
	}
	if err != nil {
		return ArchiveResult{}, err
	}
	if row.ArchivedAt != nil {
		return ArchiveResult{TaskID: taskIDFor(id), Archived: true}, nil
	}
	sess := s.sessionByID(id)
	if sess != nil {
		sess.mu.Lock()
		busy := sess.run != nil || sess.starting || sess.preparing > 0 || sess.queue.len() > 0 || sess.isCompacting() || sess.archiving
		if !busy {
			sess.archiving = true
		}
		sess.mu.Unlock()
		if busy {
			return ArchiveResult{}, ErrTaskBusy
		}
	}
	at := time.Now()
	if err := s.store.ArchiveSession(ctx, id, at); err != nil {
		if sess != nil {
			sess.mu.Lock()
			sess.archiving = false
			sess.mu.Unlock()
		}
		return ArchiveResult{}, err
	}
	if sess != nil {
		sess.mu.Lock()
		sess.row.ArchivedAt = &at
		sess.archiving = false
		sess.mu.Unlock()
	}
	return ArchiveResult{TaskID: taskIDFor(id), Archived: true}, nil
}

// SendToTask submits text to another task through the same startPrompt path
// as a human message: busy sessions queue, queue-full/compacting/archived/
// unreachable return errors, and no steering or priority is introduced.
func (s *Service) SendToTask(ctx context.Context, selfTaskID int64, taskID, text string) (SendResult, error) {
	id, err := parseTaskID(taskID)
	if err != nil {
		return SendResult{}, ErrTaskNotFound
	}
	if selfTaskID != 0 && id == selfTaskID {
		return SendResult{}, ErrTaskSelf
	}
	row, err := s.store.GetSessionByID(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return SendResult{}, ErrTaskNotFound
	}
	if err != nil {
		return SendResult{}, err
	}
	if row.ArchivedAt != nil {
		return SendResult{}, ErrTaskArchived
	}
	if s.isUnreachable(id) {
		return SendResult{}, ErrTaskUnreachable
	}
	if strings.TrimSpace(text) == "" {
		return SendResult{}, ErrTaskEmptyText
	}
	in := domain.Inbound{
		Kind:     domain.InboundMessage,
		Platform: domain.Platform(row.Platform),
		UserID:   row.UserID,
		ChatID:   row.ChatID,
		ThreadID: row.ThreadID,
	}
	if _, err := s.channel(in.Platform); err != nil {
		s.markUnreachable(id)
		return SendResult{}, fmt.Errorf("%w: %v", ErrTaskUnreachable, err)
	}
	if err := s.startPrompt(ctx, in, text, promptFromAgent); err != nil {
		if errors.Is(err, ErrTaskUnreachable) || isPermanentUnreachable(err) {
			s.markUnreachable(id)
			return SendResult{}, fmt.Errorf("%w: %v", ErrTaskUnreachable, err)
		}
		return SendResult{}, err
	}
	result := SendResult{TaskID: taskIDFor(id)}
	if sess := s.sessionByID(id); sess != nil {
		sess.mu.Lock()
		result.Queued = sess.queue.len()
		if sess.run != nil {
			result.RunStatus = sess.run.status
		}
		sess.mu.Unlock()
	}
	return result, nil
}

func taskIDFor(id int64) string {
	return strconv.FormatInt(id, 10)
}

func parseTaskID(taskID string) (int64, error) {
	id, err := strconv.ParseInt(strings.TrimSpace(taskID), 10, 64)
	if err != nil || id <= 0 {
		return 0, ErrTaskNotFound
	}
	return id, nil
}

func truncateRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func tailRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[len(r)-n:])
}

func (s *Service) sessionByID(id int64) *sessionState {
	s.mu.Lock()
	states := make([]*sessionState, 0, len(s.sessions))
	for _, st := range s.sessions {
		states = append(states, st)
	}
	s.mu.Unlock()
	for _, st := range states {
		st.mu.Lock()
		sid := st.row.ID
		st.mu.Unlock()
		if sid == id {
			return st
		}
	}
	return nil
}

func (s *Service) markUnreachable(id int64) {
	s.mu.Lock()
	s.unreachable[id] = struct{}{}
	s.mu.Unlock()
}

func (s *Service) isUnreachable(id int64) bool {
	s.mu.Lock()
	_, ok := s.unreachable[id]
	s.mu.Unlock()
	return ok
}

func (s *Service) clearUnreachable(id int64) {
	s.mu.Lock()
	delete(s.unreachable, id)
	s.mu.Unlock()
}

// isPermanentUnreachable classifies channel errors that mean the target chat
// itself is gone. Transient network/disconnect/rate-limit errors must not hide
// a task for the lifetime of the process.
func isPermanentUnreachable(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, needle := range []string{
		"chat not found",
		"bot was blocked",
		"bot was kicked",
		"kicked from the group",
		"not enough rights",
		"have no rights",
		"user is deactivated",
		"group chat was deactivated",
		"topic deleted",
		"topic closed",
		"thread not found",
		"message thread not found",
		"chat_admin_required",
		"peer_id_invalid",
		"bot is not a member",
		"not a member of the chat",
	} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

// notePromptAccepted updates the task title and activity timestamp for an
// accepted prompt. The title is the last prompt's one-line summary, capped at
// 60 runes and persisted for list_tasks.
func (s *Service) notePromptAccepted(ctx context.Context, sess *sessionState, titleText string) {
	title := truncateRunes(strings.Join(strings.Fields(titleText), " "), taskTitleMaxRunes)
	now := time.Now()
	sess.mu.Lock()
	sess.lastActivityAt = now
	if title != "" {
		sess.row.Title = title
	}
	id := sess.row.ID
	titleToSave := sess.row.Title
	sess.mu.Unlock()
	if err := s.store.SetSessionTitle(ctx, id, titleToSave); err != nil {
		s.log.Warn("save task title failed", "session", id, "error", err)
	}
}

func (s *Service) waitingForInput(sess *sessionState) bool {
	if sess == nil {
		return false
	}
	s.approvalsMu.Lock()
	for _, p := range s.approvals {
		if p.session == sess && !p.resolved {
			s.approvalsMu.Unlock()
			return true
		}
	}
	s.approvalsMu.Unlock()
	s.formsMu.Lock()
	defer s.formsMu.Unlock()
	for _, p := range s.forms {
		if p.session == sess && !p.resolved {
			return true
		}
	}
	return false
}

// buildTaskSummary snapshots a task. active reports whether the session has
// live runtime work so callers can apply the default list filter without
// re-locking session state.
func (s *Service) buildTaskSummary(ctx context.Context, sess *sessionState, row store.Session, now time.Time) (TaskSummary, bool, error) {
	var (
		active       bool
		hasRun       bool
		runStatus    string
		queued       int
		lastActivity time.Time
	)
	if sess != nil {
		sess.mu.Lock()
		queued = sess.queue.len()
		lastActivity = sess.lastActivityAt
		if sess.run != nil {
			hasRun = true
			active = true
			runStatus = sess.run.status
		}
		if sess.starting || sess.preparing > 0 || queued > 0 || sess.isCompacting() {
			active = true
		}
		sess.mu.Unlock()
	}
	if !hasRun {
		latest, ok, err := s.store.LatestRun(ctx, row.ID)
		if err != nil {
			return TaskSummary{}, false, err
		}
		if ok {
			runStatus = latest.Status
		} else {
			runStatus = "idle"
		}
	}
	waiting := s.waitingForInput(sess)
	if waiting {
		active = true
	}
	var activity *time.Time
	if !lastActivity.IsZero() {
		t := lastActivity
		activity = &t
	}
	stalled := runStatus == "running" && activity != nil && now.Sub(*activity) > stalledAfter
	summary := TaskSummary{
		TaskID:          taskIDFor(row.ID),
		Title:           truncateRunes(row.Title, taskTitleMaxRunes),
		Chat:            TaskRoute{Platform: row.Platform, ChatID: row.ChatID, ThreadID: row.ThreadID},
		RunStatus:       runStatus,
		Queued:          queued,
		WaitingApproval: waiting,
		LastActivityAt:  activity,
		Stalled:         stalled,
		KernelSessionID: row.KernelSessionID,
	}
	return summary, active, nil
}

func taskPriority(t TaskSummary) int {
	switch {
	case t.WaitingApproval:
		return 0
	case t.RunStatus == "error" || t.RunStatus == "timeout":
		return 1
	case t.Stalled:
		return 2
	case t.RunStatus == "running":
		return 3
	default:
		return 4
	}
}

func (s *Service) ListTasks(ctx context.Context, filter TaskFilter) (TaskList, error) {
	state := strings.ToLower(strings.TrimSpace(filter.State))
	if state == "" {
		state = "active"
	}
	if state != "active" && state != "all" {
		return TaskList{}, fmt.Errorf("invalid task state %q", filter.State)
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = defaultTaskListLimit
	}
	if limit > maxTaskListLimit {
		limit = maxTaskListLimit
	}
	now := time.Now()
	since := time.Time{}
	if state == "active" {
		since = now.Add(-taskActiveWindow)
	}
	rows, err := s.store.ListTaskSessions(ctx, since, filter.IncludeArchived, 500)
	if err != nil {
		return TaskList{}, err
	}

	type candidate struct {
		sess *sessionState
		row  store.Session
	}
	byID := make(map[int64]candidate, len(rows))
	for _, row := range rows {
		byID[row.ID] = candidate{row: row}
	}
	s.mu.Lock()
	mem := make([]*sessionState, 0, len(s.sessions))
	for _, st := range s.sessions {
		mem = append(mem, st)
	}
	s.mu.Unlock()
	for _, st := range mem {
		st.mu.Lock()
		row := st.row
		st.mu.Unlock()
		if c, ok := byID[row.ID]; ok {
			c.sess = st
			byID[row.ID] = c
			continue
		}
		fresh, err := s.store.GetSessionByID(ctx, row.ID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return TaskList{}, err
		}
		byID[row.ID] = candidate{sess: st, row: fresh}
	}

	query := strings.ToLower(strings.TrimSpace(filter.Query))
	matched := make([]TaskSummary, 0, len(byID))
	for _, c := range byID {
		if c.row.ArchivedAt != nil && !filter.IncludeArchived {
			continue
		}
		if s.isUnreachable(c.row.ID) {
			continue
		}
		isSelf := filter.SelfTaskID != 0 && c.row.ID == filter.SelfTaskID
		if isSelf && !filter.IncludeSelf {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(c.row.Title), query) {
			continue
		}
		summary, active, err := s.buildTaskSummary(ctx, c.sess, c.row, now)
		if err != nil {
			return TaskList{}, err
		}
		summary.IsSelf = isSelf
		if state == "active" && !active {
			activity := c.row.UpdatedAt
			if summary.LastActivityAt != nil && summary.LastActivityAt.After(activity) {
				activity = *summary.LastActivityAt
			}
			if activity.Before(since) {
				continue
			}
		}
		matched = append(matched, summary)
	}
	sort.SliceStable(matched, func(i, j int) bool {
		pi, pj := taskPriority(matched[i]), taskPriority(matched[j])
		if pi != pj {
			return pi < pj
		}
		var ti, tj time.Time
		if matched[i].LastActivityAt != nil {
			ti = *matched[i].LastActivityAt
		}
		if matched[j].LastActivityAt != nil {
			tj = *matched[j].LastActivityAt
		}
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return matched[i].TaskID > matched[j].TaskID
	})
	list := TaskList{Tasks: matched}
	if len(matched) > limit {
		list.Tasks = matched[:limit]
		list.HasMore = true
	}
	if list.Tasks == nil {
		list.Tasks = []TaskSummary{}
	}
	fitTaskListBudget(&list)
	return list, nil
}

// fitTaskListBudget enforces the 4 KB tool-response budget by stripping
// optional fields from the tail and, if needed, dropping tail tasks. task_id
// and title are kept as long as possible.
func fitTaskListBudget(list *TaskList) {
	raw, err := json.Marshal(*list)
	if err != nil || len(raw) <= maxTaskListBytes {
		return
	}
	list.HasMore = true
	for i := len(list.Tasks) - 1; i >= 0; i-- {
		t := &list.Tasks[i]
		t.LastActivityAt = nil
		t.Stalled = false
		t.KernelSessionID = ""
		t.Chat = TaskRoute{}
		t.Queued = 0
		t.WaitingApproval = false
		t.RunStatus = ""
		raw, err = json.Marshal(*list)
		if err != nil || len(raw) <= maxTaskListBytes {
			return
		}
	}
	for len(list.Tasks) > 0 {
		list.Tasks = list.Tasks[:len(list.Tasks)-1]
		list.HasMore = true
		raw, err = json.Marshal(*list)
		if err != nil || len(raw) <= maxTaskListBytes {
			return
		}
	}
}

func (s *Service) GetTaskDetail(ctx context.Context, selfTaskID int64, taskID string) (TaskDetail, error) {
	id, err := parseTaskID(taskID)
	if err != nil {
		return TaskDetail{}, ErrTaskNotFound
	}
	row, err := s.store.GetSessionByID(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return TaskDetail{}, ErrTaskNotFound
	}
	if err != nil {
		return TaskDetail{}, err
	}
	sess := s.sessionByID(id)
	summary, _, err := s.buildTaskSummary(ctx, sess, row, time.Now())
	if err != nil {
		return TaskDetail{}, err
	}
	summary.IsSelf = selfTaskID != 0 && id == selfTaskID
	detail := TaskDetail{
		TaskSummary: summary,
		RecentTools: []TaskToolCall{},
		Reason:      "no active run",
	}
	if sess != nil {
		sess.mu.Lock()
		run := sess.run
		if run != nil && !run.final {
			detail.Reason = ""
			start := 0
			if len(run.tools) > 3 {
				start = len(run.tools) - 3
			}
			for _, line := range run.tools[start:] {
				detail.RecentTools = append(detail.RecentTools, TaskToolCall{
					Tool:   line.Tool,
					Input:  oneLine(line.Input, taskInputMaxRunes),
					Status: line.Status,
				})
			}
			if len(run.tools) > 0 {
				last := run.tools[len(run.tools)-1]
				out := last.Output
				if out == "" {
					out = last.Error
				}
				detail.OutputTail = tailRunes(out, taskOutputTailRunes)
			}
		}
		sess.mu.Unlock()
	}
	return detail, nil
}
