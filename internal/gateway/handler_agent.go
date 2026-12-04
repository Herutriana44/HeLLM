package gateway

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/Herutriana44/HeLLM/internal/agent"
	"github.com/Herutriana44/HeLLM/internal/auth"
	"github.com/Herutriana44/HeLLM/internal/models"
)

func (s *Server) handleAgentRun(w http.ResponseWriter, r *http.Request) {
	ws := auth.MustFromContext(r.Context())
	var req agent.TaskRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, r, models.ErrInvalidRequest(err))
		return
	}
	req.WorkspaceID = ws.ID
	maxIter := req.Config.MaxIterations
	if maxIter <= 0 {
		maxIter = s.cfg.Agent.MaxIterations
	}
	maxStep := req.Config.MaxTokensPerStep
	if maxStep <= 0 {
		maxStep = s.cfg.Agent.MaxTokensPerStep
	}
	model := req.Config.Model
	if model == "" {
		model = s.cfg.Agent.DefaultModel
	}
	estimate := int64(maxIter) * int64(maxStep)
	if _, err := s.billing.Reserve(ws.ID, estimate); err != nil {
		writeError(w, r, err)
		return
	}

	taskID := agent.NewTaskID()
	req.ID = taskID
	s.agentMu.Lock()
	s.agentReservations[taskID] = agentReservation{
		workspaceID: ws.ID, reserved: estimate, model: model,
	}
	s.agentMu.Unlock()

	task, err := s.agent.Submit(req)
	if err != nil {
		s.agentMu.Lock()
		delete(s.agentReservations, taskID)
		s.agentMu.Unlock()
		s.billing.Release(ws.ID, estimate)
		writeError(w, r, models.ErrInvalidRequest(err))
		return
	}
	writeJSON(w, http.StatusAccepted, task)
}

func (s *Server) agentTask(w http.ResponseWriter, r *http.Request) (*agent.Task, bool) {
	ws := auth.MustFromContext(r.Context())
	id := pathParam(r, "task_id")
	task, ok := s.agent.Get(id)
	if !ok {
		writeError(w, r, models.NewError(http.StatusNotFound, "not_found", "task not found", nil))
		return nil, false
	}
	if task.WorkspaceID != ws.ID {
		writeError(w, r, models.ErrForbidden(nil))
		return nil, false
	}
	return task, true
}

func (s *Server) handleAgentStatus(w http.ResponseWriter, r *http.Request) {
	task, ok := s.agentTask(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, task)
}

func (s *Server) handleAgentResult(w http.ResponseWriter, r *http.Request) {
	task, ok := s.agentTask(w, r)
	if !ok {
		return
	}
	switch task.Status {
	case "queued", "running":
		writeError(w, r, models.NewError(http.StatusConflict, "task_not_finished", "task is still running", nil))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"task_id":      task.ID,
		"status":       task.Status,
		"result":       task.Result,
		"total_steps":  task.TotalSteps,
		"total_tokens": task.TotalTokens,
		"steps":        task.Steps,
		"error":        task.Error,
	})
}

func (s *Server) handleAgentCancel(w http.ResponseWriter, r *http.Request) {
	task, ok := s.agentTask(w, r)
	if !ok {
		return
	}
	if task.Status != "queued" && task.Status != "running" {
		writeJSON(w, http.StatusOK, map[string]any{"task_id": task.ID, "status": task.Status})
		return
	}
	if err := s.agent.Cancel(task.ID); err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"task_id": task.ID, "status": "cancelling"})
}

func (s *Server) handleAgentStream(w http.ResponseWriter, r *http.Request) {
	task, ok := s.agentTask(w, r)
	if !ok {
		return
	}
	ch, unsubscribe, err := s.agent.Subscribe(task.ID)
	if err != nil {
		writeError(w, r, models.NewError(http.StatusNotFound, "not_found", "task not found", err))
		return
	}
	defer unsubscribe()
	sse, err := newSSE(w)
	if err != nil {
		writeError(w, r, err)
		return
	}
	for ev := range ch {
		if err := sse.send(ev); err != nil {
			return
		}
		if ev.Type == "task_complete" || ev.Type == "task_error" {
			return
		}
	}
}

// onAgentFinish settles the reservation made when the task was submitted.
func (s *Server) onAgentFinish(task *agent.Task) {
	s.metrics.Observe("agent_task_duration_seconds", map[string]string{"status": task.Status}, time.Since(task.CreatedAt).Seconds())
	s.metrics.Inc("agent_tasks_total", map[string]string{"status": task.Status})
	s.agentMu.Lock()
	res, ok := s.agentReservations[task.ID]
	delete(s.agentReservations, task.ID)
	s.agentMu.Unlock()

	if ok {
		if err := s.billing.Settle(task.WorkspaceID, res.reserved, int64(task.TotalTokens), task.Model); err != nil {
			s.logger.Error("agent billing settle failed", "workspace", task.WorkspaceID, "task", task.ID, "error", err)
		}
	} else if task.TotalTokens > 0 {
		// Fallback for tasks that bypassed the HTTP reservation path.
		_ = s.billing.Charge(task.WorkspaceID, task.TotalTokens)
	}

	status := http.StatusOK
	if task.Status == "failed" {
		status = http.StatusInternalServerError
	}
	_ = s.audit.Append(models.AuditRecord{
		WorkspaceID:      task.WorkspaceID,
		Model:            task.Model,
		Provider:         "agent",
		Status:           status,
		CompletionTokens: task.TotalTokens,
		TotalTokens:      task.TotalTokens,
		LatencyMS:        time.Since(task.CreatedAt).Milliseconds(),
		Error:            task.Error,
		Timestamp:        time.Now().UTC(),
	})
}
