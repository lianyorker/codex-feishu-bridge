package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lianyorker/codex-feishu-bridge/internal/codex"
	"github.com/lianyorker/codex-feishu-bridge/internal/domain"
)

const (
	maxUserInputQuestions         = 3
	minUserInputOptions           = 2
	maxUserInputOptions           = 3
	maxUserInputRouteLength       = 256
	maxUserInputQuestionIDLength  = 128
	maxUserInputHeaderLength      = 80
	maxUserInputQuestionLength    = 1000
	maxUserInputOptionLabelLength = 80
	maxUserInputDescriptionLength = 400
	resolvedRequestRetention      = 5 * time.Minute
)

type userInputOption struct {
	label       string
	description string
}

type userInputQuestion struct {
	id       string
	header   string
	question string
	options  []userInputOption
}

type userInputRuntime struct {
	id              string
	taskID          string
	chatID          string
	cardMessageID   string
	requesterOpenID string
	requestID       string
	questions       []userInputQuestion
	current         int
	answers         map[string]codex.UserInputAnswer
	expiresAt       time.Time
	request         *codex.ServerRequest
	timer           *time.Timer
	responding      bool
}

type userInputParams struct {
	ThreadID         string                     `json:"threadId"`
	TurnID           string                     `json:"turnId"`
	ItemID           string                     `json:"itemId"`
	Questions        []userInputQuestionPayload `json:"questions"`
	AutoResolutionMS *uint64                    `json:"autoResolutionMs"`
}

type userInputQuestionPayload struct {
	ID       string                   `json:"id"`
	Header   string                   `json:"header"`
	Question string                   `json:"question"`
	IsOther  *bool                    `json:"isOther"`
	IsSecret *bool                    `json:"isSecret"`
	Options  []userInputOptionPayload `json:"options"`
}

type userInputOptionPayload struct {
	Label       string `json:"label"`
	Description string `json:"description"`
}

func decodeUserInputParams(raw json.RawMessage) (userInputParams, []userInputQuestion, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var params userInputParams
	if err := decoder.Decode(&params); err != nil {
		return userInputParams{}, nil, fmt.Errorf("decode user input request: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		if err == nil {
			err = errors.New("unexpected trailing JSON value")
		}
		return userInputParams{}, nil, fmt.Errorf("decode user input request: %w", err)
	}
	var err error
	if params.ThreadID, err = normalizedUserInputText(params.ThreadID, maxUserInputRouteLength); err != nil {
		return userInputParams{}, nil, fmt.Errorf("invalid threadId: %w", err)
	}
	if params.TurnID, err = normalizedUserInputText(params.TurnID, maxUserInputRouteLength); err != nil {
		return userInputParams{}, nil, fmt.Errorf("invalid turnId: %w", err)
	}
	if params.ItemID, err = normalizedUserInputText(params.ItemID, maxUserInputRouteLength); err != nil {
		return userInputParams{}, nil, fmt.Errorf("invalid itemId: %w", err)
	}
	if len(params.Questions) < 1 || len(params.Questions) > maxUserInputQuestions {
		return userInputParams{}, nil, fmt.Errorf("questions count must be between 1 and %d", maxUserInputQuestions)
	}

	questions := make([]userInputQuestion, 0, len(params.Questions))
	questionIDs := make(map[string]struct{}, len(params.Questions))
	for index, question := range params.Questions {
		id, err := normalizedUserInputText(question.ID, maxUserInputQuestionIDLength)
		if err != nil {
			return userInputParams{}, nil, fmt.Errorf("question %d id: %w", index+1, err)
		}
		if _, exists := questionIDs[id]; exists {
			return userInputParams{}, nil, fmt.Errorf("question %d repeats id %q", index+1, id)
		}
		questionIDs[id] = struct{}{}
		header, err := normalizedUserInputText(question.Header, maxUserInputHeaderLength)
		if err != nil {
			return userInputParams{}, nil, fmt.Errorf("question %d header: %w", index+1, err)
		}
		text, err := normalizedUserInputText(question.Question, maxUserInputQuestionLength)
		if err != nil {
			return userInputParams{}, nil, fmt.Errorf("question %d text: %w", index+1, err)
		}
		// Codex 0.144.6 sets isOther=true for every question. Feishu currently
		// presents only the explicit options, so the freeform hint is ignored.
		if question.IsSecret != nil && *question.IsSecret {
			return userInputParams{}, nil, fmt.Errorf("question %d secret answers are not supported", index+1)
		}
		if len(question.Options) < minUserInputOptions || len(question.Options) > maxUserInputOptions {
			return userInputParams{}, nil, fmt.Errorf("question %d options count must be between %d and %d", index+1, minUserInputOptions, maxUserInputOptions)
		}
		options := make([]userInputOption, 0, len(question.Options))
		optionLabels := make(map[string]struct{}, len(question.Options))
		for optionIndex, option := range question.Options {
			label, err := normalizedUserInputText(option.Label, maxUserInputOptionLabelLength)
			if err != nil {
				return userInputParams{}, nil, fmt.Errorf("question %d option %d label: %w", index+1, optionIndex+1, err)
			}
			if _, exists := optionLabels[label]; exists {
				return userInputParams{}, nil, fmt.Errorf("question %d repeats option label %q", index+1, label)
			}
			optionLabels[label] = struct{}{}
			description, err := normalizedUserInputText(option.Description, maxUserInputDescriptionLength)
			if err != nil {
				return userInputParams{}, nil, fmt.Errorf("question %d option %d description: %w", index+1, optionIndex+1, err)
			}
			options = append(options, userInputOption{label: label, description: description})
		}
		questions = append(questions, userInputQuestion{id: id, header: header, question: text, options: options})
	}
	return params, questions, nil
}

func normalizedUserInputText(value string, maxRunes int) (string, error) {
	if !utf8.ValidString(value) {
		return "", errors.New("text is not valid UTF-8")
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return "", errors.New("text is empty")
	}
	if utf8.RuneCountInString(value) > maxRunes {
		return "", fmt.Errorf("text exceeds %d characters", maxRunes)
	}
	return value, nil
}

func (s *Service) handleUserInputRequest(runtime *taskRuntime, request *codex.ServerRequest) {
	if runtime == nil {
		s.respondEmptyUserInput(request, "request has no active task")
		return
	}
	params, questions, err := decodeUserInputParams(request.Params)
	if err != nil {
		s.respondEmptyUserInput(request, err.Error())
		return
	}
	runtime.mu.Lock()
	runtimeThreadID, runtimeTurnID := runtime.threadID, runtime.turnID
	runtime.mu.Unlock()
	if params.ThreadID != runtimeThreadID || params.TurnID != runtimeTurnID {
		s.respondEmptyUserInput(request, "request route does not match the active task")
		return
	}
	task, ok := s.store.GetTask(runtime.taskID)
	if !ok || isTerminal(task.Status) || task.CardMessageID == "" {
		s.respondEmptyUserInput(request, "request task is no longer active")
		return
	}
	interactionID, err := s.newID("input")
	if err != nil {
		s.respondEmptyUserInput(request, "cannot allocate input request identity")
		return
	}
	timeout := s.userInputTimeout(params.AutoResolutionMS)
	entry := &userInputRuntime{
		id:              interactionID,
		taskID:          task.ID,
		chatID:          task.ChatID,
		cardMessageID:   task.CardMessageID,
		requesterOpenID: task.RequesterOpenID,
		requestID:       serverRequestKey(request.ID, request.Params),
		questions:       questions,
		answers:         make(map[string]codex.UserInputAnswer, len(questions)),
		expiresAt:       s.now().Add(timeout),
		request:         request,
	}
	if entry.requestID == "" {
		s.respondEmptyUserInput(request, "request has an invalid JSON-RPC id")
		return
	}
	s.mu.Lock()
	runtime.mu.Lock()
	canceled := runtime.userCanceled
	runtime.mu.Unlock()
	resolved := s.serverRequestWasResolvedLocked(request)
	if resolved || canceled || s.stopping || s.taskHasPendingInteractionLocked(task.ID) {
		s.mu.Unlock()
		if resolved {
			return
		}
		reason := "task already has a pending interaction"
		if canceled || s.stopping {
			reason = "task is stopping"
		}
		s.respondEmptyUserInput(request, reason)
		return
	}
	s.userInputs[interactionID] = entry
	entry.timer = time.AfterFunc(timeout, func() { s.expireUserInput(interactionID) })
	prompt := entry.promptLocked()
	s.mu.Unlock()

	now := s.now()
	if err := s.store.UpdateTask(task.ID, func(current *domain.Task) error {
		if isTerminal(current.Status) {
			return errors.New("task finished before user input could be displayed")
		}
		current.Status = domain.TaskWaitingApproval
		current.UpdatedAt = now
		return nil
	}); err != nil {
		s.failUserInputDisplay(entry, runtime, task, fmt.Errorf("persist user input state: %w", err))
		return
	}
	task.Status = domain.TaskWaitingApproval
	task.UpdatedAt = now
	s.mu.Lock()
	active := s.userInputs[entry.id] == entry
	s.mu.Unlock()
	if !active {
		s.setTaskRunning(task.ID)
		return
	}
	if err := s.updateRuntimeUserInputCardResult(runtime, task, prompt); err != nil {
		s.failUserInputDisplay(entry, runtime, task, fmt.Errorf("update user input card: %w", err))
		return
	}
	s.refreshTaskListingForTask(task.ID, "")
	s.mu.Lock()
	active = s.userInputs[entry.id] == entry
	s.mu.Unlock()
	if !active {
		s.setTaskRunning(task.ID)
	}
}

func (s *Service) chooseUserInput(ctx context.Context, action CardAction) (ActionResult, error) {
	task, ok := s.store.GetTask(action.TaskID)
	if !ok || isTerminal(task.Status) || task.ChatID != action.ChatID || task.CardMessageID == "" || task.CardMessageID != action.MessageID {
		return warningAction("选择已失效"), nil
	}

	s.mu.Lock()
	entry := s.userInputs[action.ApprovalID]
	if entry == nil || entry.taskID != task.ID || entry.chatID != action.ChatID || entry.cardMessageID != action.MessageID {
		s.mu.Unlock()
		return warningAction("选择已失效"), nil
	}
	if entry.requesterOpenID != action.OperatorOpenID {
		s.mu.Unlock()
		return failedAction("只有任务发起人可以选择"), nil
	}
	if !s.now().Before(entry.expiresAt) {
		s.mu.Unlock()
		s.expireUserInput(entry.id)
		return warningAction("选择已超时"), nil
	}
	if entry.responding {
		s.mu.Unlock()
		return informationalAction("选择正在处理"), nil
	}
	if entry.current < 0 || entry.current >= len(entry.questions) {
		s.mu.Unlock()
		return warningAction("选择已失效"), nil
	}
	question := entry.questions[entry.current]
	optionIndex, err := strconv.Atoi(action.OptionIndex)
	if err != nil || strconv.Itoa(optionIndex) != action.OptionIndex || action.QuestionID != question.id || optionIndex < 0 || optionIndex >= len(question.options) {
		s.mu.Unlock()
		return warningAction("选择已失效"), nil
	}
	entry.responding = true
	entry.answers[question.id] = codex.UserInputAnswer{Answers: []string{question.options[optionIndex].label}}
	if entry.current+1 < len(entry.questions) {
		entry.current++
		prompt := entry.promptLocked()
		s.mu.Unlock()
		if err := s.updateRuntimeUserInputCardResult(s.runtimeForTask(task.ID), task, prompt); err != nil {
			s.mu.Lock()
			if s.userInputs[entry.id] == entry {
				entry.current--
				delete(entry.answers, question.id)
				entry.responding = false
			}
			s.mu.Unlock()
			return ActionResult{}, fmt.Errorf("show next user input question: %w", err)
		}
		s.mu.Lock()
		active := s.userInputs[entry.id] == entry
		if active {
			entry.responding = false
		}
		s.mu.Unlock()
		if !active {
			s.setTaskRunning(task.ID)
			return warningAction("选择已失效"), nil
		}
		return successfulAction("已选择，请继续"), nil
	}

	entry.timer.Stop()
	answers := cloneUserInputAnswers(entry.answers)
	s.mu.Unlock()
	if err := entry.request.RespondUserInput(ctx, answers); err != nil {
		s.mu.Lock()
		if s.userInputs[entry.id] == entry {
			delete(entry.answers, question.id)
			entry.responding = false
			entry.timer.Reset(remainingUserInputTimeout(s.now(), entry.expiresAt))
		}
		s.mu.Unlock()
		return ActionResult{}, fmt.Errorf("respond to codex user input: %w", err)
	}
	s.mu.Lock()
	if s.userInputs[entry.id] == entry {
		delete(s.userInputs, entry.id)
	}
	s.mu.Unlock()
	s.setTaskRunning(task.ID)
	return successfulAction("已提交选择"), nil
}

func (s *Service) expireUserInput(interactionID string) {
	s.mu.Lock()
	entry := s.userInputs[interactionID]
	if entry == nil {
		s.mu.Unlock()
		return
	}
	if entry.responding {
		entry.timer.Reset(time.Second)
		s.mu.Unlock()
		return
	}
	entry.responding = true
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	err := entry.request.RespondUserInput(ctx, nil)
	cancel()
	s.mu.Lock()
	if s.userInputs[interactionID] == entry {
		delete(s.userInputs, interactionID)
	}
	s.mu.Unlock()
	if err != nil && !errors.Is(err, codex.ErrAlreadyResponded) {
		s.reportFatal(fmt.Errorf("expire codex user input for task %s: %w", entry.taskID, err))
		return
	}
	s.setTaskRunning(entry.taskID)
}

func (s *Service) respondEmptyUserInput(request *codex.ServerRequest, reason string) {
	s.logger.Warn("decline unsupported codex user input", "reason", s.redact(limitText(reason)))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	err := request.RespondUserInput(ctx, nil)
	cancel()
	if err != nil && !errors.Is(err, codex.ErrAlreadyResponded) {
		s.reportFatal(fmt.Errorf("respond empty codex user input: %w", err))
	}
}

func (s *Service) respondNoPermissions(request *codex.ServerRequest) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	err := request.RespondNoPermissions(ctx)
	cancel()
	if err != nil && !errors.Is(err, codex.ErrAlreadyResponded) {
		s.reportFatal(fmt.Errorf("deny codex permissions request: %w", err))
	}
}

func (s *Service) failUserInputDisplay(entry *userInputRuntime, runtime *taskRuntime, task domain.Task, cause error) {
	entry.timer.Stop()
	s.mu.Lock()
	active := s.userInputs[entry.id] == entry
	if active {
		delete(s.userInputs, entry.id)
	}
	resolved := s.serverRequestWasResolvedLocked(entry.request)
	s.mu.Unlock()
	s.logger.Error("show codex user input", "task_id", task.ID, "error", s.safeError(cause))
	if active && !resolved {
		s.respondEmptyUserInput(entry.request, cause.Error())
	}
	s.setTaskRunning(task.ID)
}

func (s *Service) updateRuntimeUserInputCardResult(runtime *taskRuntime, task domain.Task, prompt *domain.UserInputPrompt) error {
	if runtime != nil {
		runtime.cardMu.Lock()
		defer runtime.cardMu.Unlock()
	}
	current, ok := s.store.GetTask(task.ID)
	if !ok || isTerminal(current.Status) || current.Status != domain.TaskWaitingApproval {
		return errors.New("task is no longer waiting for user input")
	}
	if prompt == nil {
		return errors.New("user input prompt is missing")
	}
	s.mu.Lock()
	entry := s.userInputs[prompt.ID]
	active := entry != nil && entry.taskID == task.ID
	s.mu.Unlock()
	if !active {
		return errors.New("user input is no longer active")
	}
	if current.CardMessageID == "" {
		return nil
	}
	startedAt := s.now()
	if err := s.messenger.UpdateTaskCard(context.Background(), current.CardMessageID, domain.TaskView{Task: current, UserInput: prompt}); err != nil {
		return err
	}
	s.logger.Info("task card updated", "task_id", task.ID, "duration_ms", durationMilliseconds(s.now().Sub(startedAt)))
	return nil
}

func (s *Service) runtimeForTask(taskID string) *taskRuntime {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runtimes[taskID]
}

func (s *Service) currentUserInputPrompt(taskID string) *domain.UserInputPrompt {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, entry := range s.userInputs {
		if entry.taskID == taskID {
			return entry.promptLocked()
		}
	}
	return nil
}

func (s *Service) taskHasPendingInteraction(taskID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.taskHasPendingInteractionLocked(taskID)
}

func (s *Service) taskHasPendingInteractionLocked(taskID string) bool {
	for _, approval := range s.approvals {
		if approval.approval.TaskID == taskID {
			return true
		}
	}
	for _, input := range s.userInputs {
		if input.taskID == taskID {
			return true
		}
	}
	return false
}

func (s *Service) userInputTimeout(autoResolutionMS *uint64) time.Duration {
	timeout := s.cfg.ApprovalTimeout
	if autoResolutionMS == nil || *autoResolutionMS == 0 || *autoResolutionMS > uint64((1<<63-1)/int64(time.Millisecond)) {
		return timeout
	}
	candidate := time.Duration(*autoResolutionMS) * time.Millisecond
	if candidate < timeout {
		return candidate
	}
	return timeout
}

func remainingUserInputTimeout(now, expiresAt time.Time) time.Duration {
	remaining := expiresAt.Sub(now)
	if remaining < time.Second {
		return time.Second
	}
	return remaining
}

func (entry *userInputRuntime) promptLocked() *domain.UserInputPrompt {
	question := entry.questions[entry.current]
	options := make([]domain.UserInputOption, 0, len(question.options))
	for _, option := range question.options {
		options = append(options, domain.UserInputOption{Label: option.label, Description: option.description})
	}
	return &domain.UserInputPrompt{
		ID:              entry.id,
		TaskID:          entry.taskID,
		RequesterOpenID: entry.requesterOpenID,
		QuestionID:      question.id,
		Header:          question.header,
		Question:        question.question,
		QuestionNumber:  entry.current + 1,
		QuestionCount:   len(entry.questions),
		Options:         options,
		ExpiresAt:       entry.expiresAt,
	}
}

func cloneUserInputAnswers(source map[string]codex.UserInputAnswer) map[string]codex.UserInputAnswer {
	result := make(map[string]codex.UserInputAnswer, len(source))
	for id, answer := range source {
		result[id] = codex.UserInputAnswer{Answers: append([]string(nil), answer.Answers...)}
	}
	return result
}

func requestIDKey(raw json.RawMessage) string {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var id any
	if err := decoder.Decode(&id); err != nil {
		return ""
	}
	switch id.(type) {
	case string, json.Number:
	default:
		return ""
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		return ""
	}
	return compact.String()
}

func serverRequestKey(rawID, rawParams json.RawMessage) string {
	requestID := requestIDKey(rawID)
	if requestID == "" {
		return ""
	}
	var route struct {
		ThreadID       string `json:"threadId"`
		ConversationID string `json:"conversationId"`
	}
	if json.Unmarshal(rawParams, &route) != nil {
		return requestID
	}
	threadID := strings.TrimSpace(route.ThreadID)
	if threadID == "" {
		threadID = strings.TrimSpace(route.ConversationID)
	}
	if threadID == "" {
		return requestID
	}
	return threadID + "\x00" + requestID
}

func (s *Service) handleServerRequestResolved(raw json.RawMessage) {
	var params struct {
		RequestID json.RawMessage `json:"requestId"`
	}
	if json.Unmarshal(raw, &params) != nil {
		return
	}
	requestKey := serverRequestKey(params.RequestID, raw)
	if requestKey == "" {
		return
	}
	taskIDs := make(map[string]struct{})
	matched := false
	s.mu.Lock()
	s.rememberResolvedRequestLocked(requestKey)
	for id, entry := range s.userInputs {
		if entry.requestID == requestKey {
			matched = true
			entry.timer.Stop()
			delete(s.userInputs, id)
			taskIDs[entry.taskID] = struct{}{}
		}
	}
	for id, entry := range s.approvals {
		if serverRequestKey(entry.request.ID, entry.request.Params) == requestKey {
			matched = true
			entry.timer.Stop()
			delete(s.approvals, id)
			taskIDs[entry.approval.TaskID] = struct{}{}
		}
	}
	if matched {
		delete(s.resolvedRequests, requestKey)
	}
	s.mu.Unlock()
	for taskID := range taskIDs {
		s.setTaskRunning(taskID)
	}
}

func (s *Service) serverRequestWasResolved(request *codex.ServerRequest) bool {
	if request == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.serverRequestWasResolvedLocked(request)
}

func (s *Service) serverRequestWasResolvedLocked(request *codex.ServerRequest) bool {
	if request == nil {
		return false
	}
	requestKey := serverRequestKey(request.ID, request.Params)
	if requestKey == "" {
		return false
	}
	s.pruneResolvedRequestsLocked()
	_, ok := s.resolvedRequests[requestKey]
	if ok {
		delete(s.resolvedRequests, requestKey)
	}
	return ok
}

func (s *Service) rememberResolvedRequestLocked(requestID string) {
	if requestID == "" {
		return
	}
	if s.resolvedRequests == nil {
		s.resolvedRequests = make(map[string]time.Time)
	}
	s.pruneResolvedRequestsLocked()
	s.resolvedRequests[requestID] = s.currentTime()
}

func (s *Service) pruneResolvedRequestsLocked() {
	if len(s.resolvedRequests) == 0 {
		return
	}
	cutoff := s.currentTime().Add(-resolvedRequestRetention)
	for requestID, resolvedAt := range s.resolvedRequests {
		if resolvedAt.Before(cutoff) {
			delete(s.resolvedRequests, requestID)
		}
	}
}

func (s *Service) currentTime() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *Service) cancelTaskUserInputs(taskID string, resumeTask bool) {
	pending := make([]*userInputRuntime, 0)
	s.mu.Lock()
	for id, entry := range s.userInputs {
		if entry.taskID != taskID {
			continue
		}
		entry.timer.Stop()
		delete(s.userInputs, id)
		entry.responding = true
		pending = append(pending, entry)
	}
	s.mu.Unlock()
	for _, entry := range pending {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := entry.request.RespondUserInput(ctx, nil)
		cancel()
		if err != nil && !errors.Is(err, codex.ErrAlreadyResponded) {
			s.reportFatal(fmt.Errorf("cancel codex user input for task %s: %w", taskID, err))
		}
	}
	if resumeTask && len(pending) > 0 {
		s.setTaskRunning(taskID)
	}
}

func (s *Service) cancelTaskInteractions(taskID string) {
	pendingInputs := make([]*userInputRuntime, 0)
	pendingApprovals := make([]*approvalRuntime, 0)
	removed := false
	s.mu.Lock()
	for id, entry := range s.userInputs {
		if entry.taskID != taskID {
			continue
		}
		removed = true
		entry.timer.Stop()
		delete(s.userInputs, id)
		entry.responding = true
		pendingInputs = append(pendingInputs, entry)
	}
	for id, entry := range s.approvals {
		if entry.approval.TaskID != taskID {
			continue
		}
		removed = true
		entry.timer.Stop()
		delete(s.approvals, id)
		entry.responding = true
		pendingApprovals = append(pendingApprovals, entry)
	}
	s.mu.Unlock()
	for _, entry := range pendingInputs {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := entry.request.RespondUserInput(ctx, nil)
		cancel()
		if err != nil && !errors.Is(err, codex.ErrAlreadyResponded) {
			s.reportFatal(fmt.Errorf("cancel codex user input for task %s: %w", taskID, err))
		}
	}
	for _, entry := range pendingApprovals {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := entry.request.RespondApproval(ctx, codex.DecisionCancel)
		cancel()
		if err != nil && !errors.Is(err, codex.ErrAlreadyResponded) {
			s.reportFatal(fmt.Errorf("cancel codex approval for task %s: %w", taskID, err))
		}
	}
	if removed {
		s.setTaskRunning(taskID)
	}
}
