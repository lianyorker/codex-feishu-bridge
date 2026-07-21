package codex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultEventBuffer                 = 256
	defaultMaxMessageSize              = 16 << 20
	defaultStderrLimit                 = 64 << 10
	forcedShutdownWait                 = 2 * time.Second
	defaultModeRequestUserInputFeature = "default_mode_request_user_input"
)

// Transport is the process-independent stream used by Client. Implementations
// must frame app-server messages as one JSON object per line.
type Transport interface {
	io.Reader
	io.Writer
	io.Closer
	Wait() error
	Kill() error
}

type stderrTransport interface {
	StderrReader() io.Reader
}

type Options struct {
	Command         string
	Args            []string
	Dir             string
	Env             []string
	RemoveEnv       []string
	Logger          *slog.Logger
	Initialize      InitializeParams
	EventBuffer     int
	MaxMessageSize  int
	StderrLimit     int
	SensitiveValues []string
	// OnEvent is an alternative to consuming Events(). When set, events are
	// delivered synchronously to the callback and are not queued on Events().
	OnEvent func(Event)
}

type rpcResponse struct {
	result json.RawMessage
	err    *RPCError
}

type Client struct {
	transport Transport
	logger    *slog.Logger
	onEvent   func(Event)

	events chan Event
	done   chan struct{}

	nextID  atomic.Int64
	writeMu sync.Mutex

	pendingMu sync.Mutex
	pending   map[string]chan rpcResponse

	initMu      sync.Mutex
	initialized bool

	closeOnce sync.Once
	doneOnce  sync.Once
	waitMu    sync.Mutex
	waitErr   error

	maxMessageSize  int
	stderr          *boundedBuffer
	sensitiveValues []string
}

// NewClient starts protocol readers on an injected transport. Call Initialize
// before using thread or turn methods.
func NewClient(transport Transport, options Options) *Client {
	options = withDefaults(options)
	c := &Client{
		transport:       transport,
		logger:          options.Logger,
		onEvent:         options.OnEvent,
		events:          make(chan Event, options.EventBuffer),
		done:            make(chan struct{}),
		pending:         make(map[string]chan rpcResponse),
		maxMessageSize:  options.MaxMessageSize,
		stderr:          newBoundedBuffer(options.StderrLimit),
		sensitiveValues: append([]string(nil), options.SensitiveValues...),
	}
	go c.readLoop()
	if source, ok := transport.(stderrTransport); ok && source.StderrReader() != nil {
		go c.readStderr(source.StderrReader())
	}
	go c.waitLoop()
	return c
}

func withDefaults(options Options) Options {
	if options.Command == "" {
		options.Command = "codex.cmd"
	}
	if len(options.Args) == 0 {
		options.Args = []string{"app-server", "--stdio"}
	}
	options.Args = enableDefaultModeRequestUserInput(options.Args)
	if options.Logger == nil {
		options.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if options.EventBuffer <= 0 {
		options.EventBuffer = defaultEventBuffer
	}
	if options.MaxMessageSize <= 0 {
		options.MaxMessageSize = defaultMaxMessageSize
	}
	if options.StderrLimit <= 0 {
		options.StderrLimit = defaultStderrLimit
	}
	if options.Initialize.ClientInfo.Name == "" {
		options.Initialize.ClientInfo.Name = "codex_feishu_bridge"
	}
	if options.Initialize.ClientInfo.Title == "" {
		options.Initialize.ClientInfo.Title = "Codex Feishu Bridge"
	}
	if options.Initialize.ClientInfo.Version == "" {
		options.Initialize.ClientInfo.Version = "dev"
	}
	return options
}

func enableDefaultModeRequestUserInput(args []string) []string {
	result := append([]string(nil), args...)
	if len(result) == 0 || result[0] != "app-server" {
		return result
	}
	for index, arg := range result {
		if arg == "--enable="+defaultModeRequestUserInputFeature ||
			(arg == "--enable" && index+1 < len(result) && result[index+1] == defaultModeRequestUserInputFeature) {
			return result
		}
	}
	return append(result, "--enable", defaultModeRequestUserInputFeature)
}

func (c *Client) Events() <-chan Event { return c.events }

func (c *Client) Done() <-chan struct{} { return c.done }

// Stderr returns a bounded and redacted tail of app-server stderr.
func (c *Client) Stderr() string { return c.stderr.String() }

func (c *Client) Initialize(ctx context.Context, params InitializeParams) (InitializeResult, error) {
	c.initMu.Lock()
	defer c.initMu.Unlock()

	if c.initialized {
		return InitializeResult{}, nil
	}
	if params.ClientInfo.Name == "" {
		params.ClientInfo.Name = "codex_feishu_bridge"
	}
	if params.ClientInfo.Title == "" {
		params.ClientInfo.Title = "Codex Feishu Bridge"
	}
	if params.ClientInfo.Version == "" {
		params.ClientInfo.Version = "dev"
	}
	var result InitializeResult
	if err := c.Call(ctx, "initialize", params, &result); err != nil {
		return InitializeResult{}, err
	}
	if err := c.Notify(ctx, "initialized", struct{}{}); err != nil {
		return InitializeResult{}, err
	}
	c.initialized = true
	return result, nil
}

// Call sends a JSON-RPC request and pairs its response by id. It is safe for
// concurrent use.
func (c *Client) Call(ctx context.Context, method string, params any, result any) error {
	if strings.TrimSpace(method) == "" {
		return fmt.Errorf("codex app-server method is required")
	}
	if err := c.checkOpen(); err != nil {
		return err
	}
	id := c.nextID.Add(1)
	key := fmt.Sprintf("%d", id)
	responseCh := make(chan rpcResponse, 1)
	c.pendingMu.Lock()
	c.pending[key] = responseCh
	c.pendingMu.Unlock()

	message := map[string]any{"id": id, "method": method}
	if params == nil {
		message["params"] = struct{}{}
	} else {
		message["params"] = params
	}
	if err := c.writeMessage(ctx, message); err != nil {
		c.removePending(key, responseCh)
		return err
	}

	select {
	case response := <-responseCh:
		if response.err != nil {
			return response.err
		}
		if result == nil || len(response.result) == 0 || bytes.Equal(response.result, []byte("null")) {
			return nil
		}
		if err := json.Unmarshal(response.result, result); err != nil {
			return fmt.Errorf("decode %s response: %w", method, err)
		}
		return nil
	case <-ctx.Done():
		c.removePending(key, responseCh)
		return ctx.Err()
	case <-c.done:
		c.removePending(key, responseCh)
		return c.closedError()
	}
}

func (c *Client) Notify(ctx context.Context, method string, params any) error {
	if strings.TrimSpace(method) == "" {
		return fmt.Errorf("codex app-server method is required")
	}
	message := map[string]any{"method": method}
	if params == nil {
		message["params"] = struct{}{}
	} else {
		message["params"] = params
	}
	return c.writeMessage(ctx, message)
}

func (c *Client) ThreadStart(ctx context.Context, params ThreadStartParams) (Thread, error) {
	return c.threadCall(ctx, "thread/start", params)
}

func (c *Client) StartThread(ctx context.Context, params ThreadStartParams) (Thread, error) {
	return c.ThreadStart(ctx, params)
}

func (c *Client) ThreadResume(ctx context.Context, params ThreadResumeParams) (Thread, error) {
	if strings.TrimSpace(params.ThreadID) == "" {
		return Thread{}, fmt.Errorf("thread id is required")
	}
	return c.threadCall(ctx, "thread/resume", params)
}

func (c *Client) ThreadFork(ctx context.Context, params ThreadForkParams) (Thread, error) {
	if strings.TrimSpace(params.ThreadID) == "" {
		return Thread{}, fmt.Errorf("thread id is required")
	}
	return c.threadCall(ctx, "thread/fork", params)
}

func (c *Client) ThreadList(ctx context.Context, params ThreadListParams) (ThreadListResult, error) {
	if params.Limit < 0 {
		return ThreadListResult{}, fmt.Errorf("thread list limit cannot be negative")
	}
	var result ThreadListResult
	if err := c.Call(ctx, "thread/list", params, &result); err != nil {
		return ThreadListResult{}, err
	}
	for index := range result.Data {
		if strings.TrimSpace(result.Data[index].ID) == "" {
			return ThreadListResult{}, fmt.Errorf("thread/list response included a thread without an id")
		}
	}
	return result, nil
}

func (c *Client) ThreadRead(ctx context.Context, params ThreadReadParams) (Thread, error) {
	if strings.TrimSpace(params.ThreadID) == "" {
		return Thread{}, fmt.Errorf("thread id is required")
	}
	return c.threadCall(ctx, "thread/read", params)
}

func (c *Client) ThreadUnsubscribe(ctx context.Context, params ThreadUnsubscribeParams) (ThreadUnsubscribeResult, error) {
	if strings.TrimSpace(params.ThreadID) == "" {
		return ThreadUnsubscribeResult{}, fmt.Errorf("thread id is required")
	}
	var result ThreadUnsubscribeResult
	if err := c.Call(ctx, "thread/unsubscribe", params, &result); err != nil {
		return ThreadUnsubscribeResult{}, err
	}
	switch result.Status {
	case "unsubscribed", "notSubscribed", "notLoaded":
		return result, nil
	default:
		return ThreadUnsubscribeResult{}, fmt.Errorf("thread/unsubscribe returned unknown status %q", result.Status)
	}
}

func (c *Client) ResumeThread(ctx context.Context, threadID string) (Thread, error) {
	return c.ThreadResume(ctx, ThreadResumeParams{ThreadID: threadID})
}

func (c *Client) threadCall(ctx context.Context, method string, params any) (Thread, error) {
	var result json.RawMessage
	if err := c.Call(ctx, method, params, &result); err != nil {
		return Thread{}, err
	}
	var envelope struct {
		Thread Thread `json:"thread"`
	}
	if err := json.Unmarshal(result, &envelope); err != nil {
		return Thread{}, fmt.Errorf("decode %s thread: %w", method, err)
	}
	if envelope.Thread.ID == "" {
		return Thread{}, fmt.Errorf("%s response did not include thread.id", method)
	}
	envelope.Thread.Raw = cloneRaw(result)
	return envelope.Thread, nil
}

func (c *Client) TurnStart(ctx context.Context, params TurnStartParams) (Turn, error) {
	if strings.TrimSpace(params.ThreadID) == "" {
		return Turn{}, fmt.Errorf("thread id is required")
	}
	if len(params.Input) == 0 {
		return Turn{}, fmt.Errorf("turn input is required")
	}
	var result json.RawMessage
	if err := c.Call(ctx, "turn/start", params, &result); err != nil {
		return Turn{}, err
	}
	var envelope struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	if err := json.Unmarshal(result, &envelope); err != nil {
		return Turn{}, fmt.Errorf("decode turn/start response: %w", err)
	}
	if envelope.Turn.ID == "" {
		return Turn{}, fmt.Errorf("turn/start response did not include turn.id")
	}
	return Turn{ID: envelope.Turn.ID, Raw: cloneRaw(result)}, nil
}

func (c *Client) StartTurn(ctx context.Context, threadID, prompt string) (Turn, error) {
	return c.TurnStart(ctx, TurnStartParams{ThreadID: threadID, Input: []Input{TextInput(prompt)}})
}

func (c *Client) TurnInterrupt(ctx context.Context, params TurnInterruptParams) error {
	if strings.TrimSpace(params.ThreadID) == "" || strings.TrimSpace(params.TurnID) == "" {
		return fmt.Errorf("thread id and turn id are required")
	}
	return c.Call(ctx, "turn/interrupt", params, nil)
}

func (c *Client) InterruptTurn(ctx context.Context, threadID, turnID string) error {
	return c.TurnInterrupt(ctx, TurnInterruptParams{ThreadID: threadID, TurnID: turnID})
}

func (c *Client) Close(ctx context.Context) error {
	c.closeOnce.Do(func() {
		if err := c.transport.Close(); err != nil {
			c.logger.Debug("close codex app-server stdin", "error", sanitize(err.Error(), c.sensitiveValues))
		}
	})
	select {
	case <-c.done:
		return c.processError()
	case <-ctx.Done():
		ctxErr := ctx.Err()
		killErr := c.transport.Kill()
		timer := time.NewTimer(forcedShutdownWait)
		defer timer.Stop()
		select {
		case <-c.done:
		case <-timer.C:
		}
		if killErr != nil {
			return errors.Join(ctxErr, fmt.Errorf("terminate codex app-server: %w", killErr))
		}
		return ctxErr
	}
}

func (c *Client) readLoop() {
	scanner := bufio.NewScanner(c.transport)
	scanner.Buffer(make([]byte, 64<<10), c.maxMessageSize)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		if err := c.handleMessage(line); err != nil {
			c.logger.Warn("invalid codex app-server message", "error", sanitize(err.Error(), c.sensitiveValues))
		}
	}
	err := scanner.Err()
	if err == nil {
		err = io.EOF
	}
	c.failPending(fmt.Errorf("read codex app-server output: %w", err))
}

func (c *Client) handleMessage(line []byte) error {
	var envelope struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
		Result json.RawMessage `json:"result"`
		Error  *RPCError       `json:"error"`
	}
	if err := json.Unmarshal(line, &envelope); err != nil {
		return err
	}
	if len(envelope.ID) > 0 && string(envelope.ID) != "null" && envelope.Method == "" {
		key := string(bytes.TrimSpace(envelope.ID))
		c.pendingMu.Lock()
		responseCh := c.pending[key]
		delete(c.pending, key)
		c.pendingMu.Unlock()
		if responseCh != nil {
			responseCh <- rpcResponse{result: cloneRaw(envelope.Result), err: envelope.Error}
		}
		return nil
	}
	if envelope.Method == "" {
		return fmt.Errorf("message has neither response id nor method")
	}
	params := cloneRaw(envelope.Params)
	if len(envelope.ID) > 0 && string(envelope.ID) != "null" {
		request := &ServerRequest{
			client: c,
			ID:     cloneRaw(envelope.ID),
			Method: envelope.Method,
			Params: params,
		}
		c.emit(Event{Kind: EventServerRequest, Method: envelope.Method, Params: params, Request: request}, true)
		return nil
	}
	c.emit(Event{Kind: EventNotification, Method: envelope.Method, Params: params}, false)
	return nil
}

func (c *Client) writeMessage(ctx context.Context, message any) error {
	if err := c.checkOpen(); err != nil {
		return err
	}
	data, err := json.Marshal(message)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-c.done:
		return c.closedError()
	default:
	}
	for len(data) > 0 {
		n, writeErr := c.transport.Write(data)
		if writeErr != nil {
			return fmt.Errorf("write codex app-server message: %w", writeErr)
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}

func (c *Client) waitLoop() {
	err := c.transport.Wait()
	c.waitMu.Lock()
	c.waitErr = err
	c.waitMu.Unlock()
	c.doneOnce.Do(func() { close(c.done) })
	c.failPending(c.closedError())
	// Signal lifecycle completion before applying event-channel backpressure.
	// This keeps Close/Done responsive even when the consumer is behind, while
	// still guaranteeing that the process-exit event is not dropped.
	c.emit(Event{Kind: EventProcessExit, Err: err}, true)
}

func (c *Client) emit(event Event, required bool) {
	if c.onEvent != nil {
		func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					c.logger.Error("codex app-server event callback panicked", "panic", recovered)
				}
			}()
			c.onEvent(event)
		}()
		return
	}
	if required || event.Kind == EventProcessExit || isCriticalNotification(event.Method) {
		c.events <- event
		return
	}
	select {
	case c.events <- event:
	default:
		c.logger.Debug("dropping codex app-server event", "kind", event.Kind, "method", event.Method)
	}
}

func isCriticalNotification(method string) bool {
	switch method {
	case "item/completed", "item/fileChange/patchUpdated", "turn/completed", "thread/closed", MethodServerRequestResolved, "error":
		return true
	default:
		return false
	}
}

func (c *Client) removePending(key string, expected chan rpcResponse) {
	c.pendingMu.Lock()
	if c.pending[key] == expected {
		delete(c.pending, key)
	}
	c.pendingMu.Unlock()
}

func (c *Client) failPending(err error) {
	c.pendingMu.Lock()
	pending := c.pending
	c.pending = make(map[string]chan rpcResponse)
	c.pendingMu.Unlock()
	for _, responseCh := range pending {
		responseCh <- rpcResponse{err: &RPCError{Code: -1, Message: err.Error()}}
	}
}

func (c *Client) checkOpen() error {
	select {
	case <-c.done:
		return c.closedError()
	default:
		return nil
	}
}

func (c *Client) closedError() error {
	if err := c.processError(); err != nil {
		return fmt.Errorf("%w: %v", ErrClosed, err)
	}
	return ErrClosed
}

func (c *Client) processError() error {
	c.waitMu.Lock()
	defer c.waitMu.Unlock()
	return c.waitErr
}

func cloneRaw(value json.RawMessage) json.RawMessage {
	return append(json.RawMessage(nil), value...)
}

// ServerRequest is a request initiated by app-server. Exactly one response may
// be sent.
type ServerRequest struct {
	client *Client
	ID     json.RawMessage
	Method string
	Params json.RawMessage

	mu        sync.Mutex
	responded bool
}

func (r *ServerRequest) Respond(ctx context.Context, result any) error {
	return r.respond(ctx, map[string]any{"id": r.ID, "result": result})
}

func (r *ServerRequest) RespondError(ctx context.Context, rpcErr RPCError) error {
	return r.respond(ctx, map[string]any{"id": r.ID, "error": rpcErr})
}

// RespondApproval sends the response shape required by codex-cli 0.144.4.
// Current v2 requests receive {"decision":"accept|decline|..."}; deprecated
// request methods are translated to their older decision enum.
func (r *ServerRequest) RespondApproval(ctx context.Context, decision ApprovalDecision) error {
	if r == nil {
		return ErrClosed
	}
	effective, err := r.effectiveApprovalDecision(decision)
	if err != nil {
		if decision == DecisionAcceptForSession {
			return err
		}
		return r.RespondError(ctx, RPCError{
			Code:    -32602,
			Message: "approval request does not offer a safe one-shot decision",
		})
	}
	value, err := approvalResponseDecision(r.Method, effective)
	if err != nil {
		return err
	}
	return r.Respond(ctx, map[string]any{"decision": value})
}

func (r *ServerRequest) RespondUserInput(ctx context.Context, answers map[string]UserInputAnswer) error {
	if r == nil {
		return ErrClosed
	}
	if r.Method != MethodRequestUserInput {
		return fmt.Errorf("method %q is not a user input request", r.Method)
	}
	if answers == nil {
		answers = make(map[string]UserInputAnswer)
	}
	return r.Respond(ctx, UserInputResponse{Answers: answers})
}

func (r *ServerRequest) RespondNoPermissions(ctx context.Context) error {
	if r == nil {
		return ErrClosed
	}
	if r.Method != MethodPermissionsApproval {
		return fmt.Errorf("method %q is not a permissions approval request", r.Method)
	}
	return r.Respond(ctx, PermissionsApprovalResponse{
		Permissions: make(map[string]any),
		Scope:       "turn",
	})
}

func (r *ServerRequest) respond(ctx context.Context, message any) error {
	if r == nil || r.client == nil {
		return ErrClosed
	}
	r.mu.Lock()
	if r.responded {
		r.mu.Unlock()
		return ErrAlreadyResponded
	}
	r.responded = true
	r.mu.Unlock()
	if err := r.client.writeMessage(ctx, message); err != nil {
		r.mu.Lock()
		r.responded = false
		r.mu.Unlock()
		return err
	}
	return nil
}

func (c *Client) readStderr(reader io.Reader) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 16<<10), 1<<20)
	for scanner.Scan() {
		line := sanitize(scanner.Text(), c.sensitiveValues)
		c.stderr.WriteString(line + "\n")
		c.logger.Debug("codex app-server stderr", "line", truncate(line, 2048))
	}
	if err := scanner.Err(); err != nil {
		line := sanitize(err.Error(), c.sensitiveValues)
		c.stderr.WriteString("stderr read error: " + line + "\n")
	}
}

var secretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)bearer\s+[a-z0-9._~+/-]{12,}`),
	regexp.MustCompile(`sk-[a-zA-Z0-9_-]{12,}`),
	regexp.MustCompile(`(?i)(api[_-]?key|token|secret)(\s*[=:]\s*)[^\s,;]+`),
}

func sanitize(value string, sensitiveValues []string) string {
	for _, sensitive := range sensitiveValues {
		if sensitive = strings.TrimSpace(sensitive); sensitive != "" {
			value = strings.ReplaceAll(value, sensitive, "[redacted]")
		}
	}
	for _, pattern := range secretPatterns {
		value = pattern.ReplaceAllStringFunc(value, func(match string) string {
			if index := strings.IndexAny(match, "=:"); index >= 0 {
				return match[:index+1] + "[redacted]"
			}
			return "[redacted]"
		})
	}
	return value
}

func truncate(value string, max int) string {
	if len(value) <= max {
		return value
	}
	return value[:max] + "[truncated]"
}

type boundedBuffer struct {
	mu   sync.Mutex
	max  int
	data []byte
}

func newBoundedBuffer(max int) *boundedBuffer { return &boundedBuffer{max: max} }

func (b *boundedBuffer) WriteString(value string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.data = append(b.data, value...)
	if len(b.data) > b.max {
		b.data = append([]byte(nil), b.data[len(b.data)-b.max:]...)
	}
}

func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(append([]byte(nil), b.data...))
}
