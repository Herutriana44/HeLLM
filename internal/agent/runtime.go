// Package agent implements the agentic runtime: an asynchronous ReAct loop
// (reason -> act -> observe) with tool execution, cancellation and progress
// events for SSE clients.
package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Herutriana44/HeLLM/internal/mcp"
	"github.com/Herutriana44/HeLLM/internal/models"
)

// Chatter is the minimal LLM access the runtime needs. The gateway service
// implements it with local-first routing.
type Chatter interface {
	Complete(ctx context.Context, req models.LLMRequest) (*models.LLMResponse, error)
}

// ToolProvider supplies the tool catalog and executes calls.
type ToolProvider interface {
	List(workspaceID string) []mcp.Tool
	Call(ctx context.Context, workspaceID, tool string, args map[string]any) (any, error)
}

// Config controls the loop.
type Config struct {
	MaxIterations    int
	MaxTokensPerStep int
	TimeoutSeconds   int
	DefaultModel     string
	SystemPrompt     string
}

// Hooks let the gateway settle billing and audit when a task finishes.
type Hooks struct {
	OnFinish func(task *Task)
}

// TaskRequest is the PRD /agent/run payload.
type TaskRequest struct {
	Goal        string     `json:"goal"`
	WorkspaceID string     `json:"workspace_id"`
	Tools       []string   `json:"tools,omitempty"`
	Config      StepConfig `json:"config,omitempty"`
	// ID is set internally so the gateway can reserve quota before starting.
	ID string `json:"-"`
}

// StepConfig overrides loop defaults per task.
type StepConfig struct {
	MaxIterations    int    `json:"max_iterations,omitempty"`
	MaxTokensPerStep int    `json:"max_tokens_per_step,omitempty"`
	TimeoutSeconds   int    `json:"timeout_seconds,omitempty"`
	Model            string `json:"model,omitempty"`
}

// Step is one tool execution within a task.
type Step struct {
	Index       int            `json:"index"`
	Action      string         `json:"action,omitempty"`
	Args        map[string]any `json:"args,omitempty"`
	Observation string         `json:"observation,omitempty"`
	Tokens      int            `json:"tokens_used,omitempty"`
	Error       string         `json:"error,omitempty"`
}

// Task is the mutable agentic task state.
type Task struct {
	ID             string    `json:"task_id"`
	WorkspaceID    string    `json:"workspace_id"`
	Goal           string    `json:"goal"`
	Model          string    `json:"model"`
	Status         string    `json:"status"`
	Steps          []Step    `json:"steps"`
	Result         string    `json:"result,omitempty"`
	TotalTokens    int       `json:"total_tokens"`
	TotalSteps     int       `json:"total_steps"`
	Error          string    `json:"error,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	RequestedTools []string  `json:"requested_tools,omitempty"`

	cancel context.CancelFunc
	events []Event
	subs   map[chan Event]struct{}
}

// Event is emitted over SSE for a running task.
type Event struct {
	Type        string    `json:"type"`
	TaskID      string    `json:"task_id"`
	Step        *Step     `json:"step,omitempty"`
	Result      string    `json:"result,omitempty"`
	TotalSteps  int       `json:"total_steps,omitempty"`
	TotalTokens int       `json:"total_tokens,omitempty"`
	Error       string    `json:"error,omitempty"`
	Timestamp   time.Time `json:"timestamp"`
}

// Runtime manages tasks.
type Runtime struct {
	chatter Chatter
	tools   ToolProvider
	cfg     Config
	hooks   Hooks
	log     *slog.Logger

	mu    sync.Mutex
	tasks map[string]*Task
}

// NewRuntime builds the agent runtime.
func NewRuntime(chatter Chatter, tools ToolProvider, cfg Config, hooks Hooks, log *slog.Logger) *Runtime {
	if cfg.MaxIterations <= 0 {
		cfg.MaxIterations = 10
	}
	if cfg.MaxTokensPerStep <= 0 {
		cfg.MaxTokensPerStep = 2000
	}
	if cfg.TimeoutSeconds <= 0 {
		cfg.TimeoutSeconds = 300
	}
	if cfg.DefaultModel == "" {
		cfg.DefaultModel = "fast"
	}
	if log == nil {
		log = slog.Default()
	}
	return &Runtime{chatter: chatter, tools: tools, cfg: cfg, hooks: hooks, log: log, tasks: map[string]*Task{}}
}

func randomID() string {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("task_%d", time.Now().UnixNano())
	}
	return "task_" + hex.EncodeToString(buf)
}

// NewTaskID generates a task id so quota can be reserved before submission.
func NewTaskID() string { return randomID() }

const defaultPrompt = `You are an autonomous agent. Solve the user's goal step by step.
Use the available tools when you need external information or side effects.
Always call at most one tool per reasoning step. When the goal is fully
achieved, reply with the final answer and no tool calls.`

// Submit registers and starts a task.
func (r *Runtime) Submit(req TaskRequest) (*Task, error) {
	if strings.TrimSpace(req.Goal) == "" {
		return nil, errors.New("goal is required")
	}
	if req.WorkspaceID == "" {
		return nil, errors.New("workspace_id is required")
	}
	model := req.Config.Model
	if model == "" {
		model = r.cfg.DefaultModel
	}
	timeout := req.Config.TimeoutSeconds
	if timeout <= 0 {
		timeout = r.cfg.TimeoutSeconds
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeout)*time.Second)
	now := time.Now().UTC()
	id := req.ID
	if id == "" {
		id = randomID()
	}
	task := &Task{
		ID:             id,
		WorkspaceID:    req.WorkspaceID,
		Goal:           req.Goal,
		Model:          model,
		Status:         "queued",
		CreatedAt:      now,
		UpdatedAt:      now,
		RequestedTools: req.Tools,
		cancel:         cancel,
		subs:           map[chan Event]struct{}{},
	}
	r.mu.Lock()
	r.tasks[task.ID] = task
	r.mu.Unlock()

	go r.run(ctx, task, req)
	return r.snapshot(task), nil
}

// Get returns a task snapshot.
func (r *Runtime) Get(id string) (*Task, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	t, ok := r.tasks[id]
	if !ok {
		return nil, false
	}
	return snapshotLocked(t), true
}

// Cancel stops a running task.
func (r *Runtime) Cancel(id string) error {
	r.mu.Lock()
	t, ok := r.tasks[id]
	if !ok {
		r.mu.Unlock()
		return errors.New("task not found")
	}
	cancel := t.cancel
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

// Subscribe replays and follows task events. The returned channel is closed
// when the task ends or the caller unsubscribes.
func (r *Runtime) Subscribe(id string) (<-chan Event, func(), error) {
	r.mu.Lock()
	t, ok := r.tasks[id]
	if !ok {
		r.mu.Unlock()
		return nil, nil, errors.New("task not found")
	}
	ch := make(chan Event, 256)
	for _, ev := range t.events {
		select {
		case ch <- ev:
		default:
		}
	}
	finished := t.Status == "completed" || t.Status == "failed" || t.Status == "cancelled"
	if !finished {
		t.subs[ch] = struct{}{}
	}
	r.mu.Unlock()
	if finished {
		close(ch)
	}
	unsubscribe := func() {
		r.mu.Lock()
		if t.subs != nil {
			if _, ok := t.subs[ch]; ok {
				delete(t.subs, ch)
				close(ch)
			}
		}
		r.mu.Unlock()
	}
	return ch, unsubscribe, nil
}

func (r *Runtime) snapshot(t *Task) *Task {
	r.mu.Lock()
	defer r.mu.Unlock()
	return snapshotLocked(t)
}

func snapshotLocked(t *Task) *Task {
	cp := &Task{
		ID: t.ID, WorkspaceID: t.WorkspaceID, Goal: t.Goal, Model: t.Model,
		Status: t.Status, Result: t.Result, TotalTokens: t.TotalTokens,
		TotalSteps: t.TotalSteps, Error: t.Error, CreatedAt: t.CreatedAt,
		UpdatedAt: t.UpdatedAt, RequestedTools: t.RequestedTools,
		Steps: append([]Step(nil), t.Steps...),
	}
	return cp
}

func (r *Runtime) emit(task *Task, ev Event) {
	ev.TaskID = task.ID
	ev.Timestamp = time.Now().UTC()
	r.mu.Lock()
	task.events = append(task.events, ev)
	for ch := range task.subs {
		select {
		case ch <- ev:
		default: // slow consumer: drop event rather than block the agent
		}
	}
	r.mu.Unlock()
}

func (r *Runtime) setStatus(task *Task, status, result, errMsg string) {
	r.mu.Lock()
	task.Status = status
	task.UpdatedAt = time.Now().UTC()
	if result != "" {
		task.Result = result
	}
	if errMsg != "" {
		task.Error = errMsg
	}
	task.TotalSteps = len(task.Steps)
	totalTokens := task.TotalTokens
	r.mu.Unlock()

	ev := Event{Type: "task_complete", Result: result, TotalSteps: len(task.Steps), TotalTokens: totalTokens}
	switch status {
	case "failed":
		ev.Type = "task_error"
		ev.Error = errMsg
	case "cancelled":
		ev.Type = "task_error"
		ev.Error = "task cancelled"
	}
	r.emit(task, ev)

	r.mu.Lock()
	subs := task.subs
	task.subs = nil
	snapshot := snapshotLocked(task)
	r.mu.Unlock()
	for ch := range subs {
		close(ch)
	}
	if r.hooks.OnFinish != nil {
		r.hooks.OnFinish(snapshot)
	}
}

func (r *Runtime) run(ctx context.Context, task *Task, req TaskRequest) {
	r.mu.Lock()
	task.Status = "running"
	task.UpdatedAt = time.Now().UTC()
	r.mu.Unlock()
	r.emit(task, Event{Type: "task_start"})

	defer task.cancel()
	model := task.Model
	maxIter := req.Config.MaxIterations
	if maxIter <= 0 {
		maxIter = r.cfg.MaxIterations
	}
	maxStepTokens := req.Config.MaxTokensPerStep
	if maxStepTokens <= 0 {
		maxStepTokens = r.cfg.MaxTokensPerStep
	}
	systemPrompt := r.cfg.SystemPrompt
	if systemPrompt == "" {
		systemPrompt = defaultPrompt
	}

	catalog := r.filterTools(task.WorkspaceID, req.Tools)
	modelTools := make([]models.Tool, 0, len(catalog))
	for _, t := range catalog {
		modelTools = append(modelTools, models.Tool{
			Type: "function",
			Function: models.ToolFunction{
				Name:        t.Name,
				Description: t.Description,
				Parameters:  t.InputSchema,
			},
		})
	}

	messages := []models.Message{
		{Role: "system", Content: systemPrompt},
		{Role: "user", Content: task.Goal},
	}

	for iter := 0; iter < maxIter; iter++ {
		if err := ctx.Err(); err != nil {
			r.finishCancelled(task, err)
			return
		}
		llmReq := models.LLMRequest{
			Model:     model,
			Messages:  messages,
			Tools:     modelTools,
			MaxTokens: maxStepTokens,
			Options:   models.Options{MaxTokens: maxStepTokens, EnableTools: true},
		}
		resp, err := r.chatter.Complete(ctx, llmReq)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				r.finishCancelled(task, err)
				return
			}
			r.setStatus(task, "failed", "", err.Error())
			return
		}
		tokens := resp.Usage.TotalTokens
		r.mu.Lock()
		task.TotalTokens += tokens
		task.UpdatedAt = time.Now().UTC()
		r.mu.Unlock()

		if len(resp.Choices) == 0 {
			r.setStatus(task, "failed", "", "provider returned no choices")
			return
		}
		msg := resp.Choices[0].Message
		if len(msg.ToolCalls) == 0 {
			result := strings.TrimSpace(msg.Content)
			if result == "" {
				result = "Task completed without a textual answer."
			}
			r.setStatus(task, "completed", result, "")
			return
		}
		messages = append(messages, models.Message{Role: "assistant", Content: msg.Content, ToolCalls: msg.ToolCalls})

		perStepTokens := tokens
		if len(msg.ToolCalls) > 1 {
			perStepTokens = tokens / len(msg.ToolCalls)
		}
		for _, tc := range msg.ToolCalls {
			if err := ctx.Err(); err != nil {
				r.finishCancelled(task, err)
				return
			}
			args := map[string]any{}
			if strings.TrimSpace(tc.Function.Arguments) != "" {
				if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err != nil {
					args = map[string]any{"raw_arguments": tc.Function.Arguments}
				}
			}
			step := Step{Action: tc.Function.Name, Args: args, Tokens: perStepTokens}
			r.mu.Lock()
			step.Index = len(task.Steps) + 1
			task.UpdatedAt = time.Now().UTC()
			r.mu.Unlock()
			ev := Event{Type: "step_start", Step: &step}
			r.emit(task, ev)

			observation, callErr := r.tools.Call(ctx, task.WorkspaceID, tc.Function.Name, args)
			obsText := formatObservation(observation)
			if callErr != nil {
				step.Error = callErr.Error()
				obsText = "ERROR: " + callErr.Error()
			}
			step.Observation = truncate(obsText, 4000)
			r.mu.Lock()
			task.Steps = append(task.Steps, step)
			task.TotalSteps = len(task.Steps)
			task.UpdatedAt = time.Now().UTC()
			r.mu.Unlock()
			r.emit(task, Event{Type: "step_result", Step: &step})

			messages = append(messages, models.Message{
				Role:       "tool",
				ToolCallID: tc.ID,
				Name:       tc.Function.Name,
				Content:    obsText,
			})
		}
	}
	r.setStatus(task, "failed", "", fmt.Sprintf("max iterations (%d) reached without a final answer", maxIter))
}

func (r *Runtime) finishCancelled(task *Task, err error) {
	if errors.Is(err, context.DeadlineExceeded) {
		r.setStatus(task, "failed", "", "task timed out")
		return
	}
	r.setStatus(task, "cancelled", "", "task cancelled")
}

func (r *Runtime) filterTools(workspaceID string, requested []string) []mcp.Tool {
	all := r.tools.List(workspaceID)
	if len(requested) == 0 {
		return all
	}
	out := make([]mcp.Tool, 0, len(requested))
	for _, want := range requested {
		for _, t := range all {
			if t.Name == want || strings.HasSuffix(t.Name, "."+want) || strings.HasSuffix(want, "."+t.Name) {
				out = append(out, t)
				break
			}
		}
	}
	return out
}

func formatObservation(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(raw)
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}
