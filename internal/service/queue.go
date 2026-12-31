package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ayxworxfr/coding-agent-workbench/internal/agent"
	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
	"github.com/ayxworxfr/coding-agent-workbench/internal/store"
)

const maxQueuedPrompts = 20

// promptJob is a prompt prepared before it enters the queue or starts a run.
// Inbound files are downloaded while the channel callback is still valid, so
// a queued job never retains lazy download closures.
type promptJob struct {
	in         domain.Inbound
	origin     promptOrigin
	promptText string
	titleText  string
	queuedAt   time.Time
}

// promptQueue is a small FIFO value owned by sessionState. Callers hold
// sessionState.mu around every operation so run/starting/stop checks and queue
// mutation happen atomically.
type promptQueue struct {
	items []promptJob
}

func (q *promptQueue) len() int { return len(q.items) }

func (q *promptQueue) push(job promptJob) {
	q.items = append(q.items, job)
}

func (q *promptQueue) pushFront(job promptJob) {
	q.items = append([]promptJob{job}, q.items...)
}

func (q *promptQueue) pop() (promptJob, bool) {
	if len(q.items) == 0 {
		return promptJob{}, false
	}
	job := q.items[0]
	q.items[0] = promptJob{}
	q.items = q.items[1:]
	if len(q.items) == 0 {
		q.items = nil
	}
	return job, true
}

func (q *promptQueue) clear() int {
	n := len(q.items)
	q.items = nil
	return n
}

func (q *promptQueue) snapshot() []promptJob {
	return append([]promptJob(nil), q.items...)
}

// preparePrompt turns an inbound message into a self-contained job. File
// downloads run against the caller's still-valid context; the job keeps only
// routing fields and the fully built prompt text.
func (s *Service) preparePrompt(ctx context.Context, sess *sessionState, in domain.Inbound, text string, origin promptOrigin) (promptJob, error) {
	sess.mu.Lock()
	workdir := sess.row.Workdir
	sess.mu.Unlock()

	savedFiles, err := s.saveInboundFiles(ctx, workdir, in.Files)
	if err != nil {
		return promptJob{}, err
	}
	promptText := buildPromptText(workdir, text, savedFiles)
	titleText := text
	if origin == promptFromSendFileRetry {
		titleText = "文件发送重试"
	}
	if strings.TrimSpace(titleText) == "" && len(savedFiles) > 0 {
		titleText = "查看文件 " + savedFiles[0].Name
	}
	route := domain.Inbound{
		Kind:      in.Kind,
		Platform:  in.Platform,
		UserID:    in.UserID,
		ChatID:    in.ChatID,
		ThreadID:  in.ThreadID,
		MessageID: in.MessageID,
	}
	return promptJob{
		in:         route,
		origin:     origin,
		promptText: promptText,
		titleText:  titleText,
		queuedAt:   time.Now(),
	}, nil
}

// launchPrompt owns the session's starting flag. The caller has already set
// starting=true under sess.mu; launchPrompt releases it and pumps the queue if
// startup did not create a run.
func (s *Service) launchPrompt(ctx context.Context, sess *sessionState, job promptJob) error {
	defer func() {
		sess.mu.Lock()
		sess.starting = false
		sess.mu.Unlock()
		s.pumpQueue(s.serviceContext(), sess)
	}()

	sess.mu.Lock()
	sessionID := sess.row.ID
	kernelID := sess.row.KernelSessionID
	workdir := sess.row.Workdir
	sess.mu.Unlock()

	if kernelID == "" {
		created, err := s.agent.CreateSession(ctx, titleFor(job.in, job.titleText), workdir)
		if err != nil {
			return s.promptFailed(ctx, job.in, job.origin, "创建内核会话失败: "+err.Error(), err)
		}
		kernelID = created.ID
		if err := s.setKernel(ctx, sess, kernelID); err != nil {
			return s.promptFailed(ctx, job.in, job.origin, "保存内核会话失败: "+err.Error(), err)
		}
	}
	s.clearOrphanForms(ctx, kernelID)
	s.loadModels(ctx)

	run := &runState{
		id:          uuid.NewString(),
		sessionID:   sessionID,
		session:     sess,
		agentOrigin: job.origin == promptFromAgent,
		status:      "running",
		started:     time.Now(),
		dirty:       true,
		done:        make(chan struct{}),
		autoRetry:   job.origin == promptFromSendFileRetry,
	}
	if err := s.store.CreateRun(ctx, store.Run{
		ID:        run.id,
		SessionID: sessionID,
		Status:    "running",
		StartedAt: run.started,
	}); err != nil {
		return s.promptFailed(ctx, job.in, job.origin, "记录任务失败: "+err.Error(), err)
	}

	sess.mu.Lock()
	sess.run = run
	sess.lastActivityAt = time.Now()
	initialTitle, initialTone := buildTitle("running", usageStatsFor(sess, nil))
	sess.mu.Unlock()

	ch, err := s.channel(job.in.Platform)
	if err != nil {
		s.finishRun(ctx, sess, run, "error", err.Error())
		if job.origin == promptFromAgent {
			return fmt.Errorf("%w: %v", ErrTaskUnreachable, err)
		}
		return err
	}
	progressText := "已收到，正在处理…"
	if job.origin == promptFromSendFileRetry {
		progressText = "文件路径有误，正在自动修正…"
	}
	if job.origin == promptFromAgent {
		progressText = agentSourceMarker + " " + progressText
	}
	ref, err := ch.Send(ctx, domain.ChatRef{Platform: job.in.Platform, ChatID: job.in.ChatID, ThreadID: job.in.ThreadID},
		domain.Outbound{Title: initialTitle, Tone: initialTone, Text: progressText, Markdown: true})
	if err != nil {
		s.finishRun(ctx, sess, run, "error", "发送消息失败: "+err.Error())
		if job.origin == promptFromAgent {
			return fmt.Errorf("%w: %v", ErrTaskUnreachable, err)
		}
		return err
	}
	sess.mu.Lock()
	run.message = ref
	run.hasMsg = true
	run.dirty = false
	sess.mu.Unlock()
	s.logRun(run, "run.started", "platform", job.in.Platform)

	// Capture the cumulative session cost before this prompt. The run cost is
	// the difference between the latest total and this baseline. The kernel
	// reports usage for calls made before the prompt (session title, earlier
	// turns), so this must happen before Prompt. The session model also comes
	// from here; a null model is left for the first step to fill in.
	baseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	usage, usageErr := s.agent.SessionInfo(baseCtx, kernelID)
	cancel()
	if usageErr != nil {
		s.log.Debug("session usage baseline unavailable", "kernel_session", kernelID, "error", usageErr)
	} else {
		info := s.lookupModel(usage.Model)
		sess.mu.Lock()
		run.costBase = usage.Cost
		run.costBaseKnown = true
		sess.usage = usage
		sess.usageKnown = true
		if !usage.Model.Empty() {
			sess.modelRef = usage.Model
			sess.modelName = info.name
			sess.contextMax = info.contextLimit
			sess.free = info.free
		}
		run.dirty = true
		sess.mu.Unlock()
	}

	go s.flushLoop(ctx, run)
	go s.runTimeout(ctx, run)

	if err := s.agent.Prompt(ctx, agent.Session{ID: kernelID, Directory: workdir}, job.promptText); err != nil {
		msg := "提交任务失败: " + err.Error()
		s.finishRun(ctx, sess, run, "error", msg)
		if job.origin == promptFromScheduler {
			return errors.New(msg)
		}
		return nil
	}
	return nil
}

// pumpQueue starts the next queued job when the session is idle. The pop and
// starting=true transition share sess.mu, so concurrent pumps can never start
// two runs for the same session.
func (s *Service) pumpQueue(ctx context.Context, sess *sessionState) {
	sess.mu.Lock()
	if sess.run != nil || sess.starting || sess.stopPending || sess.isCompacting() || sess.queue.len() == 0 {
		sess.mu.Unlock()
		return
	}
	job, ok := sess.queue.pop()
	if !ok {
		sess.mu.Unlock()
		return
	}
	sess.starting = true
	sessionID := sess.row.ID
	sess.mu.Unlock()

	go func() {
		if err := s.launchPrompt(ctx, sess, job); err != nil {
			s.log.Warn("queued prompt failed", "session", sessionID, "error", err)
		}
	}()
}

// compactingPrompt handles a prompt that arrived while compaction owns the
// session. Scheduled prompts stay busy; interactive prompts are rejected so
// they are not queued behind the compaction gate.
func (s *Service) compactingPrompt(ctx context.Context, in domain.Inbound, origin promptOrigin, sessionID int64) error {
	switch origin {
	case promptFromScheduler:
		return ErrSessionBusy
	case promptFromSendFileRetry:
		s.log.Info("send-file retry skipped: session compacting", "session", sessionID)
		return nil
	case promptFromAgent:
		s.send(ctx, in, "正在压缩上下文，请稍候再发送。")
		return ErrTaskCompacting
	default:
		s.send(ctx, in, "正在压缩上下文，请稍候再发送。")
		return nil
	}
}

func queueAck(position int) string {
	return fmt.Sprintf("已加入排队（第 %d 条），当前任务完成后会按顺序处理。", position)
}

func queueFullNotice() string {
	return fmt.Sprintf("排队消息已达上限（%d 条），请等待当前任务完成或发送 /stop。", maxQueuedPrompts)
}
