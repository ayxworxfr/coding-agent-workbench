package service

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/ayxworxfr/coding-agent-workbench/internal/agent"
	"github.com/ayxworxfr/coding-agent-workbench/internal/domain"
)

// modelInfo is the part of the kernel's model catalog the status line needs.
type modelInfo struct {
	name         string
	contextLimit int64
	free         bool
}

type modelCatalog struct {
	byModel map[string]modelInfo // providerID + "\x00" + modelID
	byID    map[string]modelInfo
}

func modelCatalogKey(providerID, modelID string) string {
	return providerID + "\x00" + modelID
}

// loadModels caches the kernel's model names, context windows and pricing
// once. A failure is not fatal: the title/footer simply omit the unknown
// fields, and the next start retries.
func (s *Service) loadModels(ctx context.Context) {
	s.modelsMu.Lock()
	loaded := s.modelsLoaded
	s.modelsMu.Unlock()
	if loaded {
		return
	}
	loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	providers, err := s.agent.ListProviders(loadCtx)
	if err != nil {
		s.log.Warn("load model catalog failed; run stats will omit model details", "error", err)
		return
	}
	catalog := &modelCatalog{
		byModel: make(map[string]modelInfo),
		byID:    make(map[string]modelInfo),
	}
	modelCount := 0
	for _, provider := range providers {
		for _, model := range provider.Models {
			name := strings.TrimSpace(model.Name)
			if name == "" {
				name = model.ID
			}
			info := modelInfo{name: name, contextLimit: model.ContextLimit, free: model.Free}
			if model.ID == "" {
				continue
			}
			catalog.byModel[modelCatalogKey(provider.ID, model.ID)] = info
			catalog.byID[model.ID] = info
			modelCount++
		}
	}
	// The kernel can report healthy before its provider registry is populated.
	// Caching that empty answer would drop the context window (and the title's
	// percentage) for the rest of the process, so retry on the next run.
	if modelCount == 0 {
		s.log.Warn("model catalog is empty; run stats will retry on the next run")
		return
	}
	s.modelsMu.Lock()
	s.catalog = catalog
	s.modelsLoaded = true
	s.modelsMu.Unlock()
}

func (s *Service) lookupModel(ref agent.ModelRef) modelInfo {
	if ref.ID == "" {
		return modelInfo{}
	}
	s.modelsMu.Lock()
	catalog := s.catalog
	s.modelsMu.Unlock()
	if catalog != nil {
		if info, ok := catalog.byModel[modelCatalogKey(ref.ProviderID, ref.ID)]; ok {
			return info
		}
		if info, ok := catalog.byID[ref.ID]; ok {
			return info
		}
	}
	// The kernel told us which model produced the message, so at least show
	// its ID when the catalog cannot be matched.
	return modelInfo{name: ref.ID}
}

// applyUsage stores the kernel's cumulative session usage and refreshes the
// active run's cost delta. Caller holds sess.mu.
func (sess *sessionState) applyUsage(cost float64, tokens agent.TokenUsage) {
	sess.usage.Cost = cost
	sess.usage.Tokens = tokens
	sess.usageKnown = true
	if sess.run != nil {
		sess.run.updateRunCost(cost)
		sess.run.dirty = true
	}
}

// applyTokenUsage records the latest step's tokens (and model when the event
// carries one) so the title/footer can show context and cache stats. Caller
// holds sess.mu.
func (s *Service) applyTokenUsage(sess *sessionState, ev agent.Event) {
	if !ev.Model.Empty() {
		// The catalog can arrive after the model ref was first seen (startup
		// race). Re-resolve while the context window is still unknown so the
		// title recovers on the next step instead of keeping the fallback ID.
		if ev.Model != sess.modelRef || sess.contextMax == 0 {
			info := s.lookupModel(ev.Model)
			if info.contextLimit == 0 && ev.ContextLimit > 0 {
				info.contextLimit = ev.ContextLimit
			}
			sess.modelRef = ev.Model
			sess.modelName = info.name
			sess.contextMax = info.contextLimit
			sess.free = info.free
		}
	}
	sess.lastTokens = ev.Tokens
	sess.lastTokensKnown = true
	if sess.run != nil {
		sess.run.dirty = true
	}
}

// updateRunCost converts the latest cumulative session cost into this run's
// share. Caller holds the session mutex.
func (run *runState) updateRunCost(total float64) {
	if !run.costBaseKnown {
		return
	}
	cost := total - run.costBase
	if cost < 0 {
		cost = 0
	}
	run.runCost = cost
	run.runCostKnown = true
}

// resetUsageLocked clears stats when the kernel session is replaced. Caller
// holds sess.mu.
func (sess *sessionState) resetUsageLocked() {
	sess.usage = agent.SessionUsage{}
	sess.usageKnown = false
	sess.lastTokens = agent.TokenUsage{}
	sess.lastTokensKnown = false
	sess.modelRef = agent.ModelRef{}
	sess.modelName = ""
	sess.contextMax = 0
	sess.free = false
}

// usageStats is the immutable set of numbers rendered in the title and footer.
type usageStats struct {
	modelName    string
	contextUsed  int64
	contextMax   int64
	cacheRate    int
	cacheKnown   bool
	sessionCost  float64
	sessionKnown bool
	runCost      float64
	runKnown     bool
	free         bool
}

// usageStatsFor snapshots the session and run. Caller holds the session mutex.
func usageStatsFor(sess *sessionState, run *runState) usageStats {
	var stats usageStats
	if sess != nil {
		stats.modelName = sess.modelName
		stats.contextMax = sess.contextMax
		stats.free = sess.free
		if sess.lastTokensKnown {
			stats.contextUsed = sess.lastTokens.Total()
			stats.cacheRate, stats.cacheKnown = sess.lastTokens.CacheRate()
		}
		if sess.usageKnown {
			stats.sessionCost = sess.usage.Cost
			stats.sessionKnown = true
		}
	}
	if run != nil && run.runCostKnown {
		stats.runCost = run.runCost
		stats.runKnown = true
	}
	return stats
}

func (u usageStats) hasAny() bool {
	// A known cost baseline alone is not enough to replace the status title;
	// wait until the first assistant message names the model.
	return u.modelName != "" || u.contextMax > 0
}

func (u usageStats) contextPercent() string {
	if u.contextMax <= 0 || u.contextUsed <= 0 {
		return ""
	}
	percent := float64(u.contextUsed) / float64(u.contextMax) * 100
	if percent > 0 && percent < 1 {
		return "<1%"
	}
	return fmt.Sprintf("%d%%", int(math.Round(percent)))
}

func (u usageStats) sessionCostText() string {
	if !u.sessionKnown {
		return ""
	}
	if u.sessionCost == 0 && u.free {
		return "免费"
	}
	return formatUSD(u.sessionCost)
}

// statusVisual is the icon and fallback label for a run status.
type statusVisual struct {
	icon  string
	label string
}

func statusVisualFor(status string) (statusVisual, domain.Tone) {
	switch status {
	case "done":
		return statusVisual{icon: "✅", label: "已完成"}, domain.ToneSuccess
	case "aborted":
		return statusVisual{icon: "⛔", label: "已停止"}, domain.ToneMuted
	case "error":
		return statusVisual{icon: "❌", label: "执行失败"}, domain.ToneError
	case "timeout":
		return statusVisual{icon: "⌛", label: "执行超时"}, domain.ToneWarning
	default:
		return statusVisual{icon: "⏳", label: "执行中"}, domain.ToneRunning
	}
}

// buildTitle turns the status plus available usage into the card/message
// title. Completion and running states rely on the icon and tone; failures
// keep an explicit status word. Without usage data it falls back to the old
// "✅ 已完成" / "⏳ 执行中" titles.
func buildTitle(status string, u usageStats) (string, domain.Tone) {
	visual, tone := statusVisualFor(status)
	if !u.hasAny() {
		return visual.icon + " " + visual.label, tone
	}
	parts := make([]string, 0, 4)
	if status != "done" && status != "running" {
		parts = append(parts, visual.label)
	}
	if name := strings.TrimSpace(u.modelName); name != "" {
		parts = append(parts, truncate(name, 28))
	}
	if percent := u.contextPercent(); percent != "" {
		parts = append(parts, percent)
	}
	if cost := u.sessionCostText(); cost != "" {
		parts = append(parts, "会话 "+cost)
	}
	if len(parts) == 0 {
		return visual.icon + " " + visual.label, tone
	}
	return visual.icon + " " + strings.Join(parts, " · "), tone
}

// buildFooter renders the secondary line. Missing metrics are omitted rather
// than rendered as placeholders.
func buildFooter(run *runState, u usageStats) string {
	parts := make([]string, 0, 4)
	if u.contextMax > 0 && u.contextUsed > 0 {
		parts = append(parts, "上下文 "+formatTokens(u.contextUsed)+"/"+formatTokens(u.contextMax))
	}
	if u.cacheKnown {
		parts = append(parts, fmt.Sprintf("缓存 %d%%", u.cacheRate))
	}
	if u.runKnown {
		if u.runCost == 0 && u.free {
			parts = append(parts, "本轮 免费")
		} else {
			parts = append(parts, "本轮 "+formatUSD(u.runCost))
		}
	}
	if run.final {
		if elapsed := time.Since(run.started).Round(time.Second); elapsed >= time.Second {
			parts = append(parts, "用时 "+elapsed.String())
		}
	}
	return strings.Join(parts, " · ")
}

// formatUSD keeps small model costs readable. Values below half a mill show
// "<$0.001" instead of a misleading "$0.000".
func formatUSD(cost float64) string {
	switch {
	case cost <= 0:
		return "$0.000"
	case cost < 0.0005:
		return "<$0.001"
	case cost < 1:
		return fmt.Sprintf("$%.3f", cost)
	default:
		return fmt.Sprintf("$%.2f", cost)
	}
}

// formatTokens compacts token counts for the footer: 999, 2.1K, 19K, 1M.
func formatTokens(n int64) string {
	switch {
	case n < 1000:
		return strconv.FormatInt(n, 10)
	case n < 999_500:
		return trimDecimal(float64(n)/1000) + "K"
	default:
		return trimDecimal(float64(n)/1_000_000) + "M"
	}
}

func trimDecimal(value float64) string {
	return strings.TrimSuffix(strconv.FormatFloat(value, 'f', 1, 64), ".0")
}
