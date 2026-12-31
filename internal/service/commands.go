package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ayxworxfr/coding-agent-workbench/internal/agent"
	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
)

const helpText = `可用命令：
/new          新建内核会话（下一条消息重新开始）
/clear        同 /new，清空当前上下文
/compact      压缩当前会话上下文（保留摘要）
/stop         停止当前任务并清空排队消息
/steer <内容> 把补充要求插入当前执行中的任务
/queue        查看排队消息（/queue clear 清空队列）
/status       查看会话、工作目录和任务状态
/cwd <绝对路径> 切换工作目录并新建会话
/help         显示帮助

直接发送文字或文件就是任务；文件会保存到工作目录供 AI 读取，AI 生成的文件可自动发回。`

func (s *Service) handleCommand(ctx context.Context, in domain.Inbound, text string) error {
	fields := strings.Fields(text)
	cmd := strings.ToLower(fields[0])
	switch cmd {
	case "/new", "/clear":
		sess, err := s.sessionFor(ctx, in)
		if err != nil {
			s.send(ctx, in, "初始化会话失败: "+err.Error())
			return nil
		}
		sess.mu.Lock()
		if sess.run != nil || sess.starting || sess.preparing > 0 || sess.queue.len() > 0 {
			sess.mu.Unlock()
			s.send(ctx, in, "当前任务还在执行，先 /stop。")
			return nil
		}
		if sess.isCompacting() {
			sess.mu.Unlock()
			s.send(ctx, in, "正在压缩上下文，请稍候。")
			return nil
		}
		sess.mu.Unlock()
		if err := s.clearKernel(ctx, sess); err != nil {
			s.send(ctx, in, "重置会话失败: "+err.Error())
			return nil
		}
		s.send(ctx, in, "已重置。下一条消息会新建内核会话。")
	case "/compact":
		sess, err := s.sessionFor(ctx, in)
		if err != nil {
			s.send(ctx, in, "初始化会话失败: "+err.Error())
			return nil
		}
		sess.mu.Lock()
		if sess.run != nil || sess.starting || sess.preparing > 0 || sess.queue.len() > 0 {
			sess.mu.Unlock()
			s.send(ctx, in, "当前任务还在执行，等它完成再 /compact；急停可以用 /stop。")
			return nil
		}
		if sess.isCompacting() {
			sess.mu.Unlock()
			s.send(ctx, in, "正在压缩上下文，请稍候。")
			return nil
		}
		kernelID := sess.row.KernelSessionID
		if kernelID == "" {
			sess.mu.Unlock()
			s.send(ctx, in, "当前还没有内核会话，没有可压缩的上下文。直接发送任务会新建会话。")
			return nil
		}
		sess.compacting = true
		sess.compactStartedAt = time.Now()
		sess.compactSeenStart = false
		sess.compactResultSeen = false
		sess.mu.Unlock()

		compactCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err = s.agent.Compact(compactCtx, kernelID)
		cancel()
		if err != nil {
			sess.mu.Lock()
			sess.clearCompactionLocked()
			sess.mu.Unlock()
			if errors.Is(err, agent.ErrCompactUnsupported) {
				s.send(ctx, in, "当前内核不支持压缩上下文，可以用 /clear 清空会话。")
			} else {
				s.send(ctx, in, "请求压缩上下文失败: "+err.Error())
			}
			return nil
		}
		s.send(ctx, in, "已开始压缩上下文，完成后会通知你。")
	case "/stop":
		sess, err := s.sessionFor(ctx, in)
		if err != nil {
			s.send(ctx, in, "初始化会话失败: "+err.Error())
			return nil
		}
		res, err := s.stopSessionResult(ctx, sess)
		switch {
		case errors.Is(err, errStopStarting):
			s.send(ctx, in, errStopStarting.Error())
		case err != nil:
			s.send(ctx, in, "停止请求未能确认: "+err.Error()+"\n任务可能仍在执行，请稍后重试 /stop。")
		case res.stopped:
			if res.cleared > 0 {
				s.send(ctx, in, fmt.Sprintf("已停止。已清空 %d 条排队消息。", res.cleared))
			} else {
				s.send(ctx, in, "已停止。")
			}
		case res.cleared > 0:
			s.send(ctx, in, fmt.Sprintf("当前没有执行中的任务，已清空 %d 条排队消息。", res.cleared))
		default:
			s.send(ctx, in, "当前没有执行中的任务。")
		}
	case "/steer":
		arg := strings.TrimSpace(strings.TrimPrefix(text, fields[0]))
		if arg == "" {
			s.send(ctx, in, "用法: /steer <内容>")
			return nil
		}
		return s.steerPrompt(ctx, in, arg)
	case "/queue":
		sess, err := s.sessionFor(ctx, in)
		if err != nil {
			s.send(ctx, in, "初始化会话失败: "+err.Error())
			return nil
		}
		if len(fields) >= 2 {
			if !strings.EqualFold(fields[1], "clear") {
				s.send(ctx, in, "用法: /queue 或 /queue clear")
				return nil
			}
			sess.mu.Lock()
			cleared := sess.queue.clear()
			sess.mu.Unlock()
			if cleared == 0 {
				s.send(ctx, in, "没有排队消息。")
			} else {
				s.send(ctx, in, fmt.Sprintf("已清空 %d 条排队消息。", cleared))
			}
			return nil
		}
		sess.mu.Lock()
		jobs := sess.queue.snapshot()
		sess.mu.Unlock()
		if len(jobs) == 0 {
			s.send(ctx, in, "没有排队消息。")
			return nil
		}
		lines := make([]string, 0, len(jobs)+1)
		lines = append(lines, fmt.Sprintf("排队消息（%d 条）:", len(jobs)))
		for i, job := range jobs {
			summary := oneLine(job.titleText, 100)
			if summary == "" {
				summary = "（无文本）"
			}
			lines = append(lines, fmt.Sprintf("%d. %s", i+1, summary))
		}
		s.send(ctx, in, strings.Join(lines, "\n"))
	case "/status":
		sess, err := s.sessionFor(ctx, in)
		if err != nil {
			s.send(ctx, in, "初始化会话失败: "+err.Error())
			return nil
		}
		sess.mu.Lock()
		row := sess.row
		run := sess.run
		status := "空闲"
		if run != nil {
			status = run.status
		} else if sess.isCompacting() {
			status = "压缩上下文中"
		} else if sess.starting {
			status = "启动中"
		}
		queued := sess.queue.len()
		sess.mu.Unlock()
		s.send(ctx, in, fmt.Sprintf("平台: %s\n会话 ID: %d\n后端: %s\n内核会话: %s\n工作目录: %s\n任务: %s\n队列: %d",
			row.Platform, row.ID, fallback(row.Backend, s.agent.Name()), fallback(row.KernelSessionID, "未创建"), row.Workdir, status, queued))
	case "/cwd":
		if len(fields) < 2 {
			s.send(ctx, in, "用法: /cwd /absolute/path")
			return nil
		}
		dir := strings.Join(fields[1:], " ")
		dir, err := filepath.Abs(dir)
		if err != nil {
			s.send(ctx, in, "路径无效: "+err.Error())
			return nil
		}
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			s.send(ctx, in, "目录不存在或不可访问: "+dir)
			return nil
		}
		sess, err := s.sessionFor(ctx, in)
		if err != nil {
			s.send(ctx, in, "初始化会话失败: "+err.Error())
			return nil
		}
		sess.mu.Lock()
		if sess.run != nil || sess.starting || sess.preparing > 0 || sess.queue.len() > 0 {
			sess.mu.Unlock()
			s.send(ctx, in, "当前任务还在执行，先 /stop。")
			return nil
		}
		if sess.isCompacting() {
			sess.mu.Unlock()
			s.send(ctx, in, "正在压缩上下文，请稍候。")
			return nil
		}
		sessionID := sess.row.ID
		sess.row.Workdir = dir
		sess.row.KernelSessionID = ""
		sess.resetUsageLocked()
		sess.mu.Unlock()
		if err := s.store.SetWorkdir(ctx, sessionID, dir); err != nil {
			s.send(ctx, in, "保存工作目录失败: "+err.Error())
			return nil
		}
		s.mu.Lock()
		for id, st := range s.byKernel {
			if st == sess {
				delete(s.byKernel, id)
			}
		}
		s.mu.Unlock()
		s.send(ctx, in, "工作目录已切换:\n"+dir+"\n下一条消息会新建内核会话。")
	case "/help", "/start":
		s.send(ctx, in, helpText)
	default:
		s.send(ctx, in, "未知命令 "+cmd+"\n\n"+helpText)
	}
	return nil
}

func fallback(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}
