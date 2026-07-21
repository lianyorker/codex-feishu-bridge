package bridge

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lianyorker/codex-feishu-bridge/internal/codex"
	"github.com/lianyorker/codex-feishu-bridge/internal/domain"
)

func TestServiceCompletesBoundUserInputQuestionsInOrder(t *testing.T) {
	fixture := newEdgeFixture(t, time.Minute)
	task := fixture.startTask(t, "user-input-flow")
	probe := newApprovalProbe(t, "input-request", codex.MethodRequestUserInput, validUserInputParams(task))
	fixture.client.events <- probe.event

	first := waitForUserInput(t, fixture.messenger, task.ID)
	if first.QuestionID != "scope" || first.QuestionNumber != 1 || first.QuestionCount != 2 {
		t.Fatalf("first user input prompt = %+v", first)
	}
	if len(first.Options) != 2 {
		t.Fatalf("first user input options = %+v; isOther must not add a card option", first.Options)
	}
	invalid := []CardAction{
		{EventID: "choice-wrong-chat", ChatID: "other-chat", MessageID: task.CardMessageID, OperatorOpenID: task.RequesterOpenID, TaskID: task.ID, ApprovalID: first.ID, QuestionID: first.QuestionID, OptionIndex: "0", Action: "choose"},
		{EventID: "choice-wrong-card", ChatID: task.ChatID, MessageID: "other-card", OperatorOpenID: task.RequesterOpenID, TaskID: task.ID, ApprovalID: first.ID, QuestionID: first.QuestionID, OptionIndex: "0", Action: "choose"},
		{EventID: "choice-wrong-question", ChatID: task.ChatID, MessageID: task.CardMessageID, OperatorOpenID: task.RequesterOpenID, TaskID: task.ID, ApprovalID: first.ID, QuestionID: "other-question", OptionIndex: "0", Action: "choose"},
		{EventID: "choice-forged-index", ChatID: task.ChatID, MessageID: task.CardMessageID, OperatorOpenID: task.RequesterOpenID, TaskID: task.ID, ApprovalID: first.ID, QuestionID: first.QuestionID, OptionIndex: "01", Action: "choose"},
	}
	for _, action := range invalid {
		result, err := fixture.service.HandleCardAction(fixture.ctx, action)
		if err != nil || result.Message != "选择已失效" {
			t.Fatalf("invalid choice %s = (%+v, %v)", action.EventID, result, err)
		}
	}
	assertNoProbeResponse(t, probe)

	result, err := fixture.service.HandleCardAction(fixture.ctx, CardAction{
		EventID: "choice-scope", ChatID: task.ChatID, MessageID: task.CardMessageID,
		OperatorOpenID: task.RequesterOpenID, TaskID: task.ID, ApprovalID: first.ID,
		QuestionID: first.QuestionID, OptionIndex: "1", Action: "choose",
	})
	if err != nil || result.Message != "已选择，请继续" {
		t.Fatalf("first choice = (%+v, %v)", result, err)
	}
	second := waitForUserInputQuestion(t, fixture.messenger, task.ID, "confirm")
	if second.ID != first.ID || second.QuestionNumber != 2 {
		t.Fatalf("second user input prompt = %+v", second)
	}
	assertNoProbeResponse(t, probe)

	stale, err := fixture.service.HandleCardAction(fixture.ctx, CardAction{
		EventID: "choice-stale-question", ChatID: task.ChatID, MessageID: task.CardMessageID,
		OperatorOpenID: task.RequesterOpenID, TaskID: task.ID, ApprovalID: first.ID,
		QuestionID: first.QuestionID, OptionIndex: "0", Action: "choose",
	})
	if err != nil || stale.Message != "选择已失效" {
		t.Fatalf("stale choice = (%+v, %v)", stale, err)
	}

	result, err = fixture.service.HandleCardAction(fixture.ctx, CardAction{
		EventID: "choice-confirm", ChatID: task.ChatID, MessageID: task.CardMessageID,
		OperatorOpenID: task.RequesterOpenID, TaskID: task.ID, ApprovalID: second.ID,
		QuestionID: second.QuestionID, OptionIndex: "0", Action: "choose",
	})
	if err != nil || result.Message != "已提交选择" {
		t.Fatalf("final choice = (%+v, %v)", result, err)
	}
	answers := probeUserInputAnswers(t, probe)
	assertSingleAnswer(t, answers, "scope", "整个模块")
	assertSingleAnswer(t, answers, "confirm", "是")
	waitFor(t, func() bool {
		current, ok := fixture.state.GetTask(task.ID)
		return ok && current.Status == domain.TaskRunning && fixture.service.userInputCount() == 0 && fixture.messenger.lastUpdate().UserInput == nil
	})

	old, err := fixture.service.HandleCardAction(fixture.ctx, CardAction{
		EventID: "choice-after-completion", ChatID: task.ChatID, MessageID: task.CardMessageID,
		OperatorOpenID: task.RequesterOpenID, TaskID: task.ID, ApprovalID: second.ID,
		QuestionID: second.QuestionID, OptionIndex: "0", Action: "choose",
	})
	if err != nil || old.Message != "选择已失效" {
		t.Fatalf("completed choice = (%+v, %v)", old, err)
	}
	fixture.completeTask(t, domain.TaskCompleted)
}

func TestServiceUserInputRequiresOriginalGroupTaskRequester(t *testing.T) {
	fixture := newGroupEdgeFixture(t, time.Minute)
	if err := fixture.service.HandleMessage(fixture.ctx, Message{
		EventID: "group-choice-task", MessageID: "group-choice-message", ChatID: "group-chat-1",
		SenderOpenID: "ou_allowed", ChatType: "group", Text: "choose", Mentioned: true,
	}); err != nil {
		t.Fatal(err)
	}
	var task domain.Task
	waitFor(t, func() bool {
		tasks := fixture.state.ListTasks()
		if len(tasks) != 1 || tasks[0].Status != domain.TaskRunning || tasks[0].TurnID == "" {
			return false
		}
		task = tasks[0]
		return true
	})
	params := validUserInputParams(task)
	params["questions"] = []map[string]any{userInputQuestionMap("confirm", "确认", "是否继续", "是", "继续", "否", "停止")}
	probe := newApprovalProbe(t, "group-input-request", codex.MethodRequestUserInput, params)
	fixture.client.events <- probe.event
	prompt := waitForUserInput(t, fixture.messenger, task.ID)

	result, err := fixture.service.HandleCardAction(fixture.ctx, CardAction{
		EventID: "group-choice-other-user", ChatID: task.ChatID, MessageID: task.CardMessageID,
		OperatorOpenID: "ou_other", TaskID: task.ID, ApprovalID: prompt.ID,
		QuestionID: prompt.QuestionID, OptionIndex: "0", Action: "choose",
	})
	if err != nil || result.Message != "只有任务发起人可以选择" {
		t.Fatalf("other user choice = (%+v, %v)", result, err)
	}
	assertNoProbeResponse(t, probe)

	result, err = fixture.service.HandleCardAction(fixture.ctx, CardAction{
		EventID: "group-choice-requester", ChatID: task.ChatID, MessageID: task.CardMessageID,
		OperatorOpenID: task.RequesterOpenID, TaskID: task.ID, ApprovalID: prompt.ID,
		QuestionID: prompt.QuestionID, OptionIndex: "0", Action: "choose",
	})
	if err != nil || result.Message != "已提交选择" {
		t.Fatalf("requester choice = (%+v, %v)", result, err)
	}
	assertSingleAnswer(t, probeUserInputAnswers(t, probe), "confirm", "是")
	fixture.completeTask(t, domain.TaskCompleted)
}

func TestServiceInvalidAndMismatchedUserInputFailsClosed(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(map[string]any)
	}{
		{name: "secret", mutate: func(params map[string]any) { params["questions"].([]map[string]any)[0]["isSecret"] = true }},
		{name: "route mismatch", mutate: func(params map[string]any) { params["turnId"] = "different-turn" }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newEdgeFixture(t, time.Minute)
			task := fixture.startTask(t, "invalid-user-input-"+strings.ReplaceAll(test.name, " ", "-"))
			params := validUserInputParams(task)
			test.mutate(params)
			probe := newApprovalProbe(t, "invalid-input-request", codex.MethodRequestUserInput, params)
			fixture.client.events <- probe.event
			if answers := probeUserInputAnswers(t, probe); len(answers) != 0 {
				t.Fatalf("invalid request answers = %+v", answers)
			}
			if fixture.service.userInputCount() != 0 || fixture.messenger.lastUpdate().UserInput != nil {
				t.Fatal("invalid request created a selectable card")
			}
			fixture.completeTask(t, domain.TaskCompleted)
		})
	}
}

func TestServiceUserInputDoesNotRegisterAfterCancellationStarts(t *testing.T) {
	fixture := newEdgeFixture(t, time.Minute)
	task := fixture.startTask(t, "user-input-after-cancel")
	fixture.service.mu.Lock()
	runtime := fixture.service.runtimes[task.ID]
	runtime.mu.Lock()
	runtime.userCanceled = true
	runtime.mu.Unlock()
	fixture.service.mu.Unlock()

	probe := newApprovalProbe(t, "input-after-cancel-request", codex.MethodRequestUserInput, oneQuestionUserInputParams(task))
	fixture.client.events <- probe.event
	if answers := probeUserInputAnswers(t, probe); len(answers) != 0 {
		t.Fatalf("post-cancel answers = %+v", answers)
	}
	if fixture.service.userInputCount() != 0 || fixture.messenger.lastUpdate().UserInput != nil {
		t.Fatal("user input registered after cancellation started")
	}
	fixture.completeTask(t, domain.TaskCompleted)
}

func TestDecodeUserInputParamsRejectsUnsafeShapes(t *testing.T) {
	valid := validUserInputParams(domain.Task{ThreadID: "thread-1", TurnID: "turn-1"})
	if _, questions, err := decodeUserInputParams(rawJSON(t, valid)); err != nil || len(questions) != 2 {
		t.Fatalf("Codex 0.144.6 isOther shape rejected: questions=%d error=%v", len(questions), err)
	}
	omittedIsOther := validUserInputParams(domain.Task{ThreadID: "thread-1", TurnID: "turn-1"})
	for _, question := range omittedIsOther["questions"].([]map[string]any) {
		delete(question, "isOther")
	}
	if _, questions, err := decodeUserInputParams(rawJSON(t, omittedIsOther)); err != nil || len(questions) != 2 {
		t.Fatalf("omitted isOther compatibility shape rejected: questions=%d error=%v", len(questions), err)
	}

	tests := []struct {
		name   string
		params map[string]any
	}{
		{name: "no questions", params: map[string]any{"threadId": "thread", "turnId": "turn", "itemId": "item", "questions": []any{}}},
		{name: "too many questions", params: userInputParamsWithQuestions(4)},
		{name: "duplicate question id", params: userInputParamsWithDuplicateQuestionIDs()},
		{name: "null options", params: userInputParamsWithOptionValue(nil)},
		{name: "one option", params: userInputParamsWithOptions(1)},
		{name: "too many options", params: userInputParamsWithOptions(4)},
		{name: "empty id", params: userInputParamsWithQuestionField("id", " ")},
		{name: "empty header", params: userInputParamsWithQuestionField("header", "")},
		{name: "empty question", params: userInputParamsWithQuestionField("question", "")},
		{name: "long question", params: userInputParamsWithQuestionField("question", strings.Repeat("x", maxUserInputQuestionLength+1))},
		{name: "empty label", params: userInputParamsWithOptionField("label", "")},
		{name: "long description", params: userInputParamsWithOptionField("description", strings.Repeat("x", maxUserInputDescriptionLength+1))},
		{name: "duplicate labels", params: userInputParamsWithDuplicateLabels()},
		{name: "unknown freeform field", params: userInputParamsWithQuestionField("freeform", true)},
		{name: "missing route", params: userInputParamsWithRoute("threadId", "")},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, _, err := decodeUserInputParams(rawJSON(t, test.params)); err == nil {
				t.Fatalf("unsafe user input shape was accepted: %#v", test.params)
			}
		})
	}
}

func TestServiceUserInputTimeoutAndCancelInvalidateButtons(t *testing.T) {
	t.Run("timeout", func(t *testing.T) {
		fixture := newEdgeFixture(t, 100*time.Millisecond)
		task := fixture.startTask(t, "user-input-timeout")
		probe := newApprovalProbe(t, "timeout-input-request", codex.MethodRequestUserInput, oneQuestionUserInputParams(task))
		fixture.client.events <- probe.event
		prompt := waitForUserInput(t, fixture.messenger, task.ID)
		if answers := probeUserInputAnswers(t, probe); len(answers) != 0 {
			t.Fatalf("timeout answers = %+v", answers)
		}
		waitFor(t, func() bool {
			return fixture.service.userInputCount() == 0 && fixture.messenger.lastUpdate().UserInput == nil
		})
		result, err := fixture.service.HandleCardAction(fixture.ctx, choiceAction("choice-after-timeout", task, prompt, "0"))
		if err != nil || result.Message != "选择已失效" {
			t.Fatalf("choice after timeout = (%+v, %v)", result, err)
		}
		fixture.completeTask(t, domain.TaskCompleted)
	})

	t.Run("cancel", func(t *testing.T) {
		fixture := newEdgeFixture(t, time.Minute)
		task := fixture.startTask(t, "user-input-cancel")
		probe := newApprovalProbe(t, "cancel-input-request", codex.MethodRequestUserInput, oneQuestionUserInputParams(task))
		fixture.client.events <- probe.event
		prompt := waitForUserInput(t, fixture.messenger, task.ID)
		result, err := fixture.service.HandleCardAction(fixture.ctx, CardAction{
			EventID: "cancel-from-input-card", ChatID: task.ChatID, MessageID: task.CardMessageID,
			OperatorOpenID: task.RequesterOpenID, TaskID: task.ID, Action: "cancel",
		})
		if err != nil || result.Message != "已请求取消任务" {
			t.Fatalf("cancel user input task = (%+v, %v)", result, err)
		}
		if answers := probeUserInputAnswers(t, probe); len(answers) != 0 {
			t.Fatalf("cancel answers = %+v", answers)
		}
		result, err = fixture.service.HandleCardAction(fixture.ctx, choiceAction("choice-after-cancel", task, prompt, "0"))
		if err != nil || result.Message != "选择已失效" {
			t.Fatalf("choice after cancel = (%+v, %v)", result, err)
		}
		fixture.completeTask(t, domain.TaskCanceled)
	})
}

func TestServiceCancelInvalidatesPendingApprovalButton(t *testing.T) {
	fixture := newEdgeFixture(t, time.Minute)
	task := fixture.startTask(t, "approval-cancel-invalidates")
	probe := fixture.sendSafeFileApproval(t, task, "approval-cancel-request")
	approval := waitForApproval(t, fixture.messenger, task.ID)

	if err := fixture.service.HandleMessage(fixture.ctx, Message{
		EventID: "cancel-pending-approval", MessageID: "cancel-pending-approval-message",
		ChatID: task.ChatID, SenderOpenID: task.RequesterOpenID, ChatType: "p2p", Text: "/cancel",
	}); err != nil {
		t.Fatal(err)
	}
	if decision := probe.decision(t); decision != "cancel" {
		t.Fatalf("canceled approval decision = %q", decision)
	}
	result, err := fixture.service.HandleCardAction(fixture.ctx, CardAction{
		EventID: "approval-after-task-cancel", ChatID: task.ChatID, MessageID: task.CardMessageID,
		OperatorOpenID: task.RequesterOpenID, TaskID: task.ID, ApprovalID: approval.ID, Action: "approve",
	})
	if err != nil || result.Message != "审批已失效" {
		t.Fatalf("approval after cancel = (%+v, %v)", result, err)
	}
	fixture.completeTask(t, domain.TaskCanceled)
}

func TestServiceDeclinesApprovalThatCannotBeDisplayedVerbatim(t *testing.T) {
	tests := []struct {
		name    string
		command string
	}{
		{name: "too long", command: strings.Repeat("x", domain.MaxApprovalDetailRunes+1)},
		{name: "requires redaction", command: "echo token=super-secret-value"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newEdgeFixture(t, time.Minute)
			task := fixture.startTask(t, "hidden-approval-"+strings.ReplaceAll(test.name, " ", "-"))
			probe := newApprovalProbe(t, "hidden-approval-request-"+test.name, codex.MethodCommandApproval, map[string]any{
				"threadId": task.ThreadID,
				"turnId":   task.TurnID,
				"itemId":   "command-item",
				"command":  test.command,
				"cwd":      fixture.workspace,
			})
			fixture.client.events <- probe.event
			if decision := probe.decision(t); decision != "decline" {
				t.Fatalf("approval decision = %q, want decline", decision)
			}
			if got := fixture.service.approvalCount(); got != 0 {
				t.Fatalf("approval count = %d, want 0", got)
			}
			if view := fixture.messenger.lastUpdate(); view.Approval != nil {
				t.Fatalf("unsafe approval was displayed: %+v", view.Approval)
			}
			fixture.completeTask(t, domain.TaskCompleted)
		})
	}
}

func TestServiceServerRequestResolvedClearsUserInputWithoutResponse(t *testing.T) {
	fixture := newEdgeFixture(t, time.Minute)
	task := fixture.startTask(t, "user-input-resolved")
	probe := newApprovalProbe(t, "resolved-input-request", codex.MethodRequestUserInput, oneQuestionUserInputParams(task))
	fixture.client.events <- probe.event
	prompt := waitForUserInput(t, fixture.messenger, task.ID)
	fixture.client.events <- codex.Event{Kind: codex.EventNotification, Method: codex.MethodServerRequestResolved, Params: rawJSON(t, map[string]any{
		"threadId": task.ThreadID, "requestId": "resolved-input-request",
	})}
	waitFor(t, func() bool {
		return fixture.service.userInputCount() == 0 && fixture.messenger.lastUpdate().UserInput == nil
	})
	assertNoProbeResponse(t, probe)
	result, err := fixture.service.HandleCardAction(fixture.ctx, choiceAction("choice-after-resolved", task, prompt, "0"))
	if err != nil || result.Message != "选择已失效" {
		t.Fatalf("choice after server resolution = (%+v, %v)", result, err)
	}
	fixture.completeTask(t, domain.TaskCompleted)
}

func TestServiceExpiredUserInputCannotReappearAfterBlockedCardUpdate(t *testing.T) {
	fixture := newEdgeFixture(t, time.Minute)
	task := fixture.startTask(t, "user-input-blocked-card")
	blocked := &blockingUserInputMessenger{
		fakeMessenger: fixture.messenger,
		started:       make(chan domain.UserInputPrompt, 1),
		release:       make(chan struct{}),
	}
	fixture.service.messenger = blocked
	params := oneQuestionUserInputParams(task)
	probe := newApprovalProbe(t, "blocked-card-input-request", codex.MethodRequestUserInput, params)
	fixture.client.events <- probe.event

	var prompt domain.UserInputPrompt
	select {
	case prompt = <-blocked.started:
	case <-time.After(time.Second):
		t.Fatal("user input card update did not start")
	}
	expiryDone := make(chan struct{})
	go func() {
		fixture.service.expireUserInput(prompt.ID)
		close(expiryDone)
	}()
	if answers := probeUserInputAnswers(t, probe); len(answers) != 0 {
		t.Fatalf("expired blocked-card answers = %+v", answers)
	}
	close(blocked.release)
	select {
	case <-expiryDone:
	case <-time.After(2 * time.Second):
		t.Fatal("user input expiry did not finish after card update was released")
	}
	waitFor(t, func() bool {
		current, ok := fixture.state.GetTask(task.ID)
		return ok && current.Status == domain.TaskRunning && fixture.service.userInputCount() == 0 && fixture.messenger.lastUpdate().UserInput == nil
	})
	result, err := fixture.service.HandleCardAction(fixture.ctx, choiceAction("choice-after-blocked-expiry", task, prompt, "0"))
	if err != nil || result.Message != "选择已失效" {
		t.Fatalf("choice after blocked expiry = (%+v, %v)", result, err)
	}
	fixture.completeTask(t, domain.TaskCompleted)
}

func TestServicePermissionsRequestGrantsNoAdditionalAccess(t *testing.T) {
	fixture := newEdgeFixture(t, time.Minute)
	probe := newApprovalProbe(t, "permissions-request", codex.MethodPermissionsApproval, map[string]any{
		"threadId": "unknown-thread", "turnId": "unknown-turn", "permissions": map[string]any{"network": true},
	})
	fixture.client.events <- probe.event
	select {
	case response := <-probe.transport.responses:
		var envelope struct {
			Result codex.PermissionsApprovalResponse `json:"result"`
		}
		if err := json.Unmarshal(response, &envelope); err != nil {
			t.Fatal(err)
		}
		if len(envelope.Result.Permissions) != 0 || envelope.Result.Scope != "turn" {
			t.Fatalf("permissions response = %+v", envelope.Result)
		}
	case <-time.After(time.Second):
		t.Fatal("permissions request was not answered")
	}
}

func TestServiceUnsupportedV01444RequestsFailClosed(t *testing.T) {
	for _, method := range []string{codex.MethodMCPElicitation, codex.MethodDynamicToolCall} {
		t.Run(method, func(t *testing.T) {
			fixture := newEdgeFixture(t, time.Minute)
			probe := newApprovalProbe(t, "unsupported-request", method, map[string]any{})
			fixture.client.events <- probe.event
			select {
			case response := <-probe.transport.responses:
				var envelope struct {
					Error *codex.RPCError `json:"error"`
				}
				if err := json.Unmarshal(response, &envelope); err != nil {
					t.Fatal(err)
				}
				if envelope.Error == nil || envelope.Error.Code != -32601 {
					t.Fatalf("unsupported request response = %s", response)
				}
			case <-time.After(time.Second):
				t.Fatal("unsupported request was not answered")
			}
		})
	}
}

func TestUserInputTimeoutHonorsSubsecondAutoResolution(t *testing.T) {
	cfg := testConfig(t)
	cfg.ApprovalTimeout = time.Minute
	service := &Service{cfg: cfg}
	value := uint64(25)
	if got := service.userInputTimeout(&value); got != 25*time.Millisecond {
		t.Fatalf("userInputTimeout(25ms) = %s", got)
	}
}

type blockingUserInputMessenger struct {
	*fakeMessenger
	started chan domain.UserInputPrompt
	release chan struct{}
	once    sync.Once
}

func (m *blockingUserInputMessenger) UpdateTaskCard(ctx context.Context, messageID string, view domain.TaskView) error {
	if view.UserInput != nil {
		m.once.Do(func() { m.started <- *view.UserInput })
		<-m.release
	}
	return m.fakeMessenger.UpdateTaskCard(ctx, messageID, view)
}

func validUserInputParams(task domain.Task) map[string]any {
	return map[string]any{
		"threadId": task.ThreadID,
		"turnId":   task.TurnID,
		"itemId":   "tool-item",
		"questions": []map[string]any{
			userInputQuestionMap("scope", "范围", "选择处理范围", "当前文件", "只修改当前文件", "整个模块", "修改模块内相关文件"),
			userInputQuestionMap("confirm", "确认", "是否执行", "是", "继续执行", "否", "停止执行"),
		},
	}
}

func oneQuestionUserInputParams(task domain.Task) map[string]any {
	params := validUserInputParams(task)
	params["questions"] = params["questions"].([]map[string]any)[:1]
	return params
}

func userInputQuestionMap(id, header, question, firstLabel, firstDescription, secondLabel, secondDescription string) map[string]any {
	return map[string]any{
		"id": id, "header": header, "question": question, "isOther": true,
		"options": []map[string]any{
			{"label": firstLabel, "description": firstDescription},
			{"label": secondLabel, "description": secondDescription},
		},
	}
}

func choiceAction(eventID string, task domain.Task, prompt domain.UserInputPrompt, optionIndex string) CardAction {
	return CardAction{
		EventID: eventID, ChatID: task.ChatID, MessageID: task.CardMessageID,
		OperatorOpenID: task.RequesterOpenID, TaskID: task.ID, ApprovalID: prompt.ID,
		QuestionID: prompt.QuestionID, OptionIndex: optionIndex, Action: "choose",
	}
}

func waitForUserInput(t *testing.T, messenger *fakeMessenger, taskID string) domain.UserInputPrompt {
	t.Helper()
	return waitForUserInputQuestion(t, messenger, taskID, "")
}

func waitForUserInputQuestion(t *testing.T, messenger *fakeMessenger, taskID, questionID string) domain.UserInputPrompt {
	t.Helper()
	var prompt domain.UserInputPrompt
	waitFor(t, func() bool {
		view := messenger.lastUpdate()
		if view.Task.ID != taskID || view.UserInput == nil || (questionID != "" && view.UserInput.QuestionID != questionID) {
			return false
		}
		prompt = *view.UserInput
		return true
	})
	return prompt
}

func probeUserInputAnswers(t *testing.T, probe *approvalProbe) map[string]codex.UserInputAnswer {
	t.Helper()
	select {
	case response := <-probe.transport.responses:
		var envelope struct {
			Result codex.UserInputResponse `json:"result"`
		}
		if err := json.Unmarshal(response, &envelope); err != nil {
			t.Fatalf("decode user input response: %v; response=%s", err, response)
		}
		if envelope.Result.Answers == nil {
			t.Fatalf("user input answers were null: %s", response)
		}
		return envelope.Result.Answers
	case <-time.After(2 * time.Second):
		t.Fatal("user input response was not written")
		return nil
	}
}

func assertNoProbeResponse(t *testing.T, probe *approvalProbe) {
	t.Helper()
	select {
	case response := <-probe.transport.responses:
		t.Fatalf("unexpected user input response: %s", response)
	default:
	}
}

func assertSingleAnswer(t *testing.T, answers map[string]codex.UserInputAnswer, id, want string) {
	t.Helper()
	answer, ok := answers[id]
	if !ok || len(answer.Answers) != 1 || answer.Answers[0] != want {
		t.Fatalf("answer %q = %+v, present=%t; want %q", id, answer, ok, want)
	}
}

func (s *Service) userInputCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.userInputs)
}

func userInputParamsWithQuestions(count int) map[string]any {
	params := userInputBaseParams()
	questions := make([]map[string]any, 0, count)
	for index := 0; index < count; index++ {
		questions = append(questions, userInputQuestionMap(string(rune('a'+index)), "Header", "Question", "A", "First", "B", "Second"))
	}
	params["questions"] = questions
	return params
}

func userInputBaseParams() map[string]any {
	return map[string]any{
		"threadId": "thread", "turnId": "turn", "itemId": "item",
		"questions": []map[string]any{userInputQuestionMap("question", "Header", "Question", "A", "First", "B", "Second")},
	}
}

func userInputParamsWithDuplicateQuestionIDs() map[string]any {
	params := userInputBaseParams()
	question := userInputQuestionMap("question", "Other", "Other question", "A", "First", "B", "Second")
	params["questions"] = append(params["questions"].([]map[string]any), question)
	return params
}

func userInputParamsWithOptionValue(value any) map[string]any {
	params := userInputBaseParams()
	params["questions"].([]map[string]any)[0]["options"] = value
	return params
}

func userInputParamsWithOptions(count int) map[string]any {
	options := make([]map[string]any, 0, count)
	for index := 0; index < count; index++ {
		options = append(options, map[string]any{"label": string(rune('A' + index)), "description": "Description"})
	}
	return userInputParamsWithOptionValue(options)
}

func userInputParamsWithQuestionField(name string, value any) map[string]any {
	params := userInputBaseParams()
	params["questions"].([]map[string]any)[0][name] = value
	return params
}

func userInputParamsWithOptionField(name string, value any) map[string]any {
	params := userInputBaseParams()
	params["questions"].([]map[string]any)[0]["options"].([]map[string]any)[0][name] = value
	return params
}

func userInputParamsWithDuplicateLabels() map[string]any {
	params := userInputBaseParams()
	params["questions"].([]map[string]any)[0]["options"].([]map[string]any)[1]["label"] = "A"
	return params
}

func userInputParamsWithRoute(name, value string) map[string]any {
	params := userInputBaseParams()
	params[name] = value
	return params
}
