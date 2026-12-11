package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/zaiwuli/loom-sorter/internal/storage"
)

// loomNotifyField mirrors Loom's notifyField JSON contract.
type loomNotifyField struct {
	Label string `json:"label"`
	Value string `json:"value"`
	Code  bool   `json:"code,omitempty"`
}

// loomNotifyPayload mirrors Loom's linkNotifySendRequest.
type loomNotifyPayload struct {
	Source  string            `json:"source"`
	Event   string            `json:"event"`
	Level   string            `json:"level"` // done | failed | warn | info
	Title   string            `json:"title"`
	Summary string            `json:"summary,omitempty"`
	Fields  []loomNotifyField `json:"fields,omitempty"`
	TaskID  int64             `json:"task_id,omitempty"`
	PlanID  string            `json:"plan_id,omitempty"`
	RunID   string            `json:"run_id,omitempty"`
}

func (s *Server) notifyViaLoomEnabled() bool {
	st := s.loadAppSettings()
	return st.NotifyViaLoom == nil || *st.NotifyViaLoom
}

// notifyViaLoomAsync forwards a structured notification through Loom's
// configured channels (POST /api/v1/link/notify-send). It never blocks the
// caller and never fails a business operation: unpaired/unreachable Loom or
// a disabled toggle only produces a log line.
func (s *Server) notifyViaLoomAsync(p loomNotifyPayload) {
	if !s.notifyViaLoomEnabled() {
		return
	}
	linkCfg := s.loadLoomLinkConfig()
	if !linkCfg.Enabled || strings.TrimSpace(linkCfg.LoomURL) == "" {
		return
	}
	secret := s.linkSecret(linkCfg)
	if secret == "" {
		return
	}
	if p.Source == "" {
		p.Source = "sorter"
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		raw, _ := json.Marshal(p)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(linkCfg.LoomURL, "/")+"/api/v1/link/notify-send", bytes.NewReader(raw))
		if err != nil {
			s.logEvent("warn", "notify", "构造云锦通知请求失败："+err.Error())
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Link-Secret", secret)
		resp, err := noRedirectClient(5 * time.Second).Do(req)
		if err != nil {
			s.logEvent("warn", "notify", fmt.Sprintf("经云锦发送通知失败（%s）：%v", p.Title, err))
			return
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			s.logEvent("warn", "notify", fmt.Sprintf("经云锦发送通知失败（%s）：HTTP %d", p.Title, resp.StatusCode))
		}
	}()
}

// notifyRunFinished is the executor completion hook: reports run outcomes
// (all executions: manual, workbench, auto_safe, rollback) through Loom.
func (s *Server) notifyRunFinished(run storage.RunRecord, plan storage.PlanRecord) {
	// auto_safe executions are notified by the reconcile layer instead,
	// which knows the originating Loom task ID and archive name.
	if plan.ApprovedBy == "loom_link_auto_safe" {
		return
	}
	statsField := loomNotifyField{
		Label: "统计",
		Value: fmt.Sprintf("完成 %d · 跳过 %d · 失败 %d", run.Counters.Applied, run.Counters.Skipped, run.Counters.Failed),
	}
	fields := []loomNotifyField{
		{Label: "计划ID", Value: plan.ID, Code: true},
		statsField,
	}
	if run.ID != "" {
		fields = append(fields, loomNotifyField{Label: "运行ID", Value: run.ID, Code: true})
	}
	if plan.LibraryRoot != "" {
		fields = append(fields, loomNotifyField{Label: "目标目录", Value: plan.LibraryRoot, Code: true})
	}
	kindLabel := "整理"
	if plan.Kind == "rollback" {
		kindLabel = "回滚"
	}
	var level, title string
	switch {
	case run.Status == "completed" && run.Counters.Failed == 0:
		level, title = "done", kindLabel+"完成"
	case run.Status == "partial":
		level, title = "warn", kindLabel+"部分失败"
		if run.PauseReason != "" {
			fields = append(fields, loomNotifyField{Label: "原因", Value: run.PauseReason, Code: true})
		}
	default:
		level, title = "failed", kindLabel+"执行失败"
		reason := run.PauseReason
		if reason == "" {
			reason = run.Status
		}
		fields = append(fields, loomNotifyField{Label: "原因", Value: reason, Code: true})
	}
	s.notifyViaLoomAsync(loomNotifyPayload{
		Event:  "run_finished",
		Level:  level,
		Title:  title,
		Fields: fields,
		PlanID: plan.ID,
		RunID:  run.ID,
	})
}

// notifyRunPausedCircuit is the executor pause hook for run pauses
// (risk-control circuit, canary failure, stale-precondition threshold).
func (s *Server) notifyRunPausedCircuit(run storage.RunRecord, reason string) {
	title := "整理已暂停"
	switch {
	case strings.HasPrefix(reason, "LOOM_CIRCUIT_OPEN"), strings.HasPrefix(reason, "P115_RISK_STOPPED"):
		title = "整理已暂停（风控熔断）"
	case strings.HasPrefix(reason, "CANARY_FAILED"):
		title = "整理已暂停（首波校验失败）"
	case strings.HasPrefix(reason, "STALE_PRECONDITION_THRESHOLD"):
		title = "整理已暂停（状态漂移过多）"
	}
	s.notifyViaLoomAsync(loomNotifyPayload{
		Event: "run_paused",
		Level: "warn",
		Title: title,
		Fields: []loomNotifyField{
			{Label: "计划ID", Value: run.PlanID, Code: true},
			{Label: "运行ID", Value: run.ID, Code: true},
			{Label: "原因", Value: reason, Code: true},
		},
		PlanID: run.PlanID,
		RunID:  run.ID,
	})
}
