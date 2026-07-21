package ipc

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
)

var (
	ErrClosed     = errors.New("IPC peer is closed")
	ErrNotStarted = errors.New("IPC peer is not started")
)

type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *RPCError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("IPC error %d: %s", e.Code, e.Message)
}

type Request struct {
	ID             string
	Method         string
	IdempotencyKey string
	Params         json.RawMessage
}

type Handler func(context.Context, Request) (any, error)

type envelope struct {
	Kind           string          `json:"kind"`
	ID             string          `json:"id"`
	Method         string          `json:"method,omitempty"`
	IdempotencyKey string          `json:"idempotencyKey,omitempty"`
	Params         json.RawMessage `json:"params,omitempty"`
	Result         json.RawMessage `json:"result,omitempty"`
	Error          *RPCError       `json:"error,omitempty"`
}

type response struct {
	result json.RawMessage
	err    error
}

type Peer struct {
	conn net.Conn

	prefix string
	nextID atomic.Uint64

	writeMu sync.Mutex

	mu       sync.Mutex
	handlers map[string]Handler
	pending  map[string]chan response
	started  bool
	ctx      context.Context
	cancel   context.CancelFunc
	err      error

	handlerSlots chan struct{}
	done         chan struct{}
	closeOnce    sync.Once
}

func NewPeer(conn net.Conn, maxConcurrentHandlers int) (*Peer, error) {
	if conn == nil {
		return nil, errors.New("IPC connection is required")
	}
	if maxConcurrentHandlers <= 0 {
		maxConcurrentHandlers = 32
	}
	random := make([]byte, 12)
	if _, err := rand.Read(random); err != nil {
		return nil, fmt.Errorf("generate IPC request prefix: %w", err)
	}
	return &Peer{
		conn:         conn,
		prefix:       hex.EncodeToString(random),
		handlers:     make(map[string]Handler),
		pending:      make(map[string]chan response),
		handlerSlots: make(chan struct{}, maxConcurrentHandlers),
		done:         make(chan struct{}),
	}, nil
}

func (p *Peer) Handle(method string, handler Handler) error {
	method = strings.TrimSpace(method)
	if method == "" || handler == nil {
		return errors.New("IPC method and handler are required")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.started {
		return errors.New("IPC handlers must be registered before Start")
	}
	if _, exists := p.handlers[method]; exists {
		return fmt.Errorf("IPC handler %q is already registered", method)
	}
	p.handlers[method] = handler
	return nil
}

func (p *Peer) Start(ctx context.Context) error {
	if ctx == nil {
		return errors.New("IPC context is required")
	}
	p.mu.Lock()
	if p.started {
		p.mu.Unlock()
		return errors.New("IPC peer is already started")
	}
	p.ctx, p.cancel = context.WithCancel(ctx)
	p.started = true
	p.mu.Unlock()
	go p.readLoop()
	return nil
}

func (p *Peer) Call(ctx context.Context, method, idempotencyKey string, params, result any) error {
	message, responseCh, err := p.prepareRequest("request", method, idempotencyKey, params)
	if err != nil {
		return err
	}
	if err := p.write(message); err != nil {
		p.removePending(message.ID, responseCh)
		return err
	}
	select {
	case reply := <-responseCh:
		if reply.err != nil {
			return reply.err
		}
		if result == nil || len(reply.result) == 0 || string(reply.result) == "null" {
			return nil
		}
		if err := json.Unmarshal(reply.result, result); err != nil {
			return fmt.Errorf("decode IPC %s response: %w", method, err)
		}
		return nil
	case <-ctx.Done():
		p.removePending(message.ID, responseCh)
		return ctx.Err()
	case <-p.done:
		p.removePending(message.ID, responseCh)
		return p.closedError()
	}
}

func (p *Peer) Notify(ctx context.Context, method, idempotencyKey string, params any) error {
	message, _, err := p.prepareRequest("notification", method, idempotencyKey, params)
	if err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
		return p.write(message)
	}
}

func (p *Peer) prepareRequest(kind, method, idempotencyKey string, params any) (envelope, chan response, error) {
	method = strings.TrimSpace(method)
	idempotencyKey = strings.TrimSpace(idempotencyKey)
	if method == "" || idempotencyKey == "" {
		return envelope{}, nil, errors.New("IPC method and idempotency key are required")
	}
	p.mu.Lock()
	if !p.started {
		p.mu.Unlock()
		return envelope{}, nil, ErrNotStarted
	}
	p.mu.Unlock()
	raw, err := marshalRaw(params)
	if err != nil {
		return envelope{}, nil, err
	}
	message := envelope{
		Kind:           kind,
		ID:             fmt.Sprintf("%s-%d", p.prefix, p.nextID.Add(1)),
		Method:         method,
		IdempotencyKey: idempotencyKey,
		Params:         raw,
	}
	if kind == "notification" {
		return message, nil, nil
	}
	responseCh := make(chan response, 1)
	p.mu.Lock()
	p.pending[message.ID] = responseCh
	p.mu.Unlock()
	return message, responseCh, nil
}

func (p *Peer) readLoop() {
	for {
		payload, err := readFrame(p.conn)
		if err != nil {
			p.finish(err)
			return
		}
		var message envelope
		if err := json.Unmarshal(payload, &message); err != nil {
			p.finish(fmt.Errorf("decode IPC envelope: %w", err))
			return
		}
		switch message.Kind {
		case "response":
			p.handleResponse(message)
		case "request", "notification":
			go p.dispatch(message)
		default:
			p.finish(fmt.Errorf("unsupported IPC envelope kind %q", message.Kind))
			return
		}
	}
}

func (p *Peer) dispatch(message envelope) {
	select {
	case p.handlerSlots <- struct{}{}:
		defer func() { <-p.handlerSlots }()
	case <-p.done:
		return
	}
	p.mu.Lock()
	handler := p.handlers[message.Method]
	ctx := p.ctx
	p.mu.Unlock()
	if handler == nil {
		if message.Kind == "request" {
			_ = p.write(envelope{Kind: "response", ID: message.ID, Error: &RPCError{Code: -32601, Message: "IPC method is not supported"}})
		}
		return
	}
	result, err := handler(ctx, Request{
		ID:             message.ID,
		Method:         message.Method,
		IdempotencyKey: message.IdempotencyKey,
		Params:         message.Params,
	})
	if message.Kind == "notification" {
		return
	}
	reply := envelope{Kind: "response", ID: message.ID}
	if err != nil {
		reply.Error = &RPCError{Code: -32000, Message: limitError(err.Error())}
	} else {
		reply.Result, err = marshalRaw(result)
		if err != nil {
			reply.Error = &RPCError{Code: -32603, Message: "encode IPC response"}
		}
	}
	_ = p.write(reply)
}

func (p *Peer) handleResponse(message envelope) {
	p.mu.Lock()
	responseCh := p.pending[message.ID]
	delete(p.pending, message.ID)
	p.mu.Unlock()
	if responseCh == nil {
		return
	}
	if message.Error != nil {
		responseCh <- response{err: message.Error}
		return
	}
	responseCh <- response{result: append(json.RawMessage(nil), message.Result...)}
}

func (p *Peer) write(message envelope) error {
	select {
	case <-p.done:
		return p.closedError()
	default:
	}
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	if err := writeFrame(p.conn, message); err != nil {
		p.finish(err)
		return err
	}
	return nil
}

func (p *Peer) Done() <-chan struct{} { return p.done }

func (p *Peer) Err() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.err
}

func (p *Peer) Close() error {
	p.finish(ErrClosed)
	return nil
}

func (p *Peer) finish(err error) {
	p.closeOnce.Do(func() {
		_ = p.conn.Close()
		p.mu.Lock()
		p.err = err
		if p.cancel != nil {
			p.cancel()
		}
		pending := p.pending
		p.pending = make(map[string]chan response)
		p.mu.Unlock()
		for _, responseCh := range pending {
			responseCh <- response{err: ErrClosed}
		}
		close(p.done)
	})
}

func (p *Peer) removePending(id string, expected chan response) {
	p.mu.Lock()
	if p.pending[id] == expected {
		delete(p.pending, id)
	}
	p.mu.Unlock()
}

func (p *Peer) closedError() error {
	if err := p.Err(); err != nil && !errors.Is(err, ErrClosed) {
		return fmt.Errorf("%w: %v", ErrClosed, err)
	}
	return ErrClosed
}

func marshalRaw(value any) (json.RawMessage, error) {
	if value == nil {
		return json.RawMessage(`{}`), nil
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode IPC value: %w", err)
	}
	return data, nil
}

func limitError(value string) string {
	value = strings.TrimSpace(value)
	if len(value) > 1024 {
		return value[:1024]
	}
	return value
}
