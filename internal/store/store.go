package store

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lianyorker/codex-feishu-bridge/internal/domain"
)

const (
	stateVersion                = 6
	threadOwnershipStateVersion = 5
	userScopedStateVersion      = 4
	sharedSessionStateVersion   = 3
	legacyStateVersion          = 2
	stateFileName               = "state.json"
	lockFileName                = "state.lock"
	DefaultMaxEventIDs          = 4096
	DefaultMaxTasks             = 1000
)

var (
	ErrCorrupt        = errors.New("store data is corrupt")
	ErrStoreClosed    = errors.New("store is closed")
	ErrStoreLocked    = errors.New("store is already open by another process")
	ErrSessionBusy    = errors.New("chat session already has an active task")
	ErrSessionChanged = errors.New("chat session changed before task claim")
	ErrThreadBusy     = errors.New("codex thread already has an active task")
	ErrTaskExists     = errors.New("task already exists")
	ErrTaskNotFound   = errors.New("task not found")
	ErrEventNotFound  = errors.New("event not found")
)

type EventState string

const (
	EventProcessing EventState = "processing"
	EventCompleted  EventState = "completed"
)

type Options struct {
	MaxEventIDs int
	MaxTasks    int
}

type Store struct {
	mu          sync.RWMutex
	path        string
	maxEventIDs int
	maxTasks    int
	state       diskState
	events      map[string]EventState
	processLock processLock
	closed      bool
}

type diskState struct {
	Version  int                       `json:"version"`
	Sessions map[string]domain.Session `json:"sessions"`
	Tasks    map[string]domain.Task    `json:"tasks"`
	Events   []eventRecord             `json:"events"`
}

type diskStateV1 struct {
	Version  int                       `json:"version"`
	Sessions map[string]domain.Session `json:"sessions"`
	Tasks    map[string]domain.Task    `json:"tasks"`
	EventIDs []string                  `json:"event_ids"`
}

type diskStateV4 struct {
	Version  int                    `json:"version"`
	Sessions map[string]sessionV4   `json:"sessions"`
	Tasks    map[string]domain.Task `json:"tasks"`
	Events   []eventRecord          `json:"events"`
}

type sessionV4 struct {
	ChatID          string    `json:"chat_id"`
	RequesterOpenID string    `json:"requester_open_id"`
	Workspace       string    `json:"workspace"`
	ThreadID        string    `json:"thread_id,omitempty"`
	ThreadManaged   bool      `json:"thread_managed,omitempty"`
	ThreadReleased  bool      `json:"thread_released,omitempty"`
	ActiveTaskID    string    `json:"active_task_id,omitempty"`
	WatchEnabled    bool      `json:"watch_enabled,omitempty"`
	UpdatedAt       time.Time `json:"updated_at"`
}

type eventRecord struct {
	ID    string     `json:"id"`
	State EventState `json:"state"`
}

type processLock interface {
	Close() error
}

func Open(dataDir string, options Options) (*Store, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, errors.New("store data directory is required")
	}

	dataDir, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, fmt.Errorf("resolve store data directory: %w", err)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("create store data directory: %w", err)
	}
	hardenPermissions(dataDir, 0o700)
	lock, err := acquireProcessLock(filepath.Join(dataDir, lockFileName))
	if err != nil {
		return nil, err
	}
	opened := false
	defer func() {
		if !opened {
			_ = lock.Close()
		}
	}()

	maxEventIDs := options.MaxEventIDs
	if maxEventIDs <= 0 {
		maxEventIDs = DefaultMaxEventIDs
	}
	maxTasks := options.MaxTasks
	if maxTasks <= 0 {
		maxTasks = DefaultMaxTasks
	}

	path := filepath.Join(dataDir, stateFileName)
	state, migrated, err := readState(path, maxEventIDs)
	if err != nil {
		return nil, err
	}
	tasksTrimmed := trimTasks(&state, maxTasks)
	if migrated || tasksTrimmed {
		if err := writeState(path, state); err != nil {
			return nil, fmt.Errorf("persist store migration: %w", err)
		}
	}

	result := &Store{
		path:        path,
		maxEventIDs: maxEventIDs,
		maxTasks:    maxTasks,
		state:       state,
		events:      eventStateMap(state.Events),
		processLock: lock,
	}
	opened = true
	return result, nil
}

func (s *Store) Path() string {
	return s.path
}

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	if s.processLock == nil {
		return nil
	}
	err := s.processLock.Close()
	s.processLock = nil
	return err
}

func (s *Store) GetSession(chatID, requesterOpenID string) (domain.Session, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	session, ok := s.state.Sessions[sessionKey(chatID, requesterOpenID)]
	return cloneSession(session), ok
}

func (s *Store) ListSessions() []domain.Session {
	s.mu.RLock()
	defer s.mu.RUnlock()

	result := make([]domain.Session, 0, len(s.state.Sessions))
	for _, session := range s.state.Sessions {
		result = append(result, cloneSession(session))
	}
	return result
}

func (s *Store) SaveSession(session domain.Session) error {
	key := sessionKey(session.ChatID, session.RequesterOpenID)
	if err := validateSession(key, session); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureOpenLocked(); err != nil {
		return err
	}

	next := cloneState(s.state)
	next.Sessions[key] = cloneSession(session)
	return s.commitLocked(next)
}

func (s *Store) UpdateSession(chatID, requesterOpenID string, update func(*domain.Session) error) error {
	if strings.TrimSpace(chatID) == "" {
		return errors.New("chat ID is required")
	}
	if strings.TrimSpace(requesterOpenID) == "" {
		return errors.New("requester open ID is required")
	}
	if update == nil {
		return errors.New("session update function is required")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureOpenLocked(); err != nil {
		return err
	}

	next := cloneState(s.state)
	key := sessionKey(chatID, requesterOpenID)
	session, ok := next.Sessions[key]
	if !ok {
		session.ChatID = chatID
		session.RequesterOpenID = requesterOpenID
	}
	if err := update(&session); err != nil {
		return err
	}
	if err := validateSession(key, session); err != nil {
		return err
	}
	next.Sessions[key] = cloneSession(session)
	return s.commitLocked(next)
}

// SelectSessionThread atomically moves a user's session cursor and points
// ActiveTaskID at the active task on the selected thread, if one exists.
// Active tasks on other threads remain detached from the cursor and continue
// to be tracked by the task ledger.
func (s *Store) SelectSessionThread(
	chatID, requesterOpenID, workspace, threadID string,
	control domain.ThreadControlState,
	updatedAt time.Time,
) (domain.Session, error) {
	if strings.TrimSpace(chatID) == "" {
		return domain.Session{}, errors.New("chat ID is required")
	}
	if strings.TrimSpace(requesterOpenID) == "" {
		return domain.Session{}, errors.New("requester open ID is required")
	}
	if strings.TrimSpace(workspace) == "" {
		return domain.Session{}, errors.New("workspace is required")
	}
	if err := validateOptionalThreadControl(threadID, control); err != nil {
		return domain.Session{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureOpenLocked(); err != nil {
		return domain.Session{}, err
	}

	next := cloneState(s.state)
	key := sessionKey(chatID, requesterOpenID)
	session, exists := next.Sessions[key]
	if !exists {
		session.ChatID = chatID
		session.RequesterOpenID = requesterOpenID
	}
	activeTaskID, err := selectedThreadActiveTask(next.Tasks, chatID, requesterOpenID, workspace, threadID)
	if err != nil {
		return domain.Session{}, err
	}
	session.Workspace = workspace
	session.ThreadID = threadID
	session.ActiveTaskID = activeTaskID
	session.WatchEnabled = false
	if control != "" {
		setSessionThreadControl(&session, threadID, control)
	}
	session.UpdatedAt = updatedAt
	if err := validateSession(key, session); err != nil {
		return domain.Session{}, err
	}
	next.Sessions[key] = cloneSession(session)
	if err := s.commitLocked(next); err != nil {
		return domain.Session{}, err
	}
	return cloneSession(session), nil
}

// ClaimTask atomically verifies that the expected chat session is still idle,
// persists task, and marks the task active for that session.
func (s *Store) ClaimTask(task domain.Task, sessionExpectedIdle domain.Session) error {
	if err := validateTask(task.ID, task); err != nil {
		return err
	}
	key := sessionKey(sessionExpectedIdle.ChatID, sessionExpectedIdle.RequesterOpenID)
	if err := validateSession(key, sessionExpectedIdle); err != nil {
		return err
	}
	if sessionExpectedIdle.ActiveTaskID != "" {
		return fmt.Errorf("%w: chat %q has task %q", ErrSessionBusy, sessionExpectedIdle.ChatID, sessionExpectedIdle.ActiveTaskID)
	}
	if task.Status != domain.TaskQueued {
		return fmt.Errorf("claimed task %q must have status %q", task.ID, domain.TaskQueued)
	}
	if task.ChatID != sessionExpectedIdle.ChatID {
		return fmt.Errorf("task chat ID %q does not match session chat ID %q", task.ChatID, sessionExpectedIdle.ChatID)
	}
	if task.RequesterOpenID != sessionExpectedIdle.RequesterOpenID {
		return fmt.Errorf("task requester open ID %q does not match session requester open ID %q", task.RequesterOpenID, sessionExpectedIdle.RequesterOpenID)
	}
	if task.Workspace != sessionExpectedIdle.Workspace || task.ThreadID != sessionExpectedIdle.ThreadID {
		return fmt.Errorf("task %q does not match the expected workspace and thread", task.ID)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureOpenLocked(); err != nil {
		return err
	}
	if _, exists := s.state.Tasks[task.ID]; exists {
		return fmt.Errorf("%w: %s", ErrTaskExists, task.ID)
	}

	current, exists := s.state.Sessions[key]
	if !exists {
		current = sessionExpectedIdle
	}
	if current.ActiveTaskID != "" {
		return fmt.Errorf("%w: chat %q has task %q", ErrSessionBusy, task.ChatID, current.ActiveTaskID)
	}
	if current.Workspace != sessionExpectedIdle.Workspace || current.ThreadID != sessionExpectedIdle.ThreadID {
		return fmt.Errorf("%w: chat %q", ErrSessionChanged, task.ChatID)
	}
	if strings.TrimSpace(task.ThreadID) != "" {
		if conflict := activeTaskOnThread(s.state.Tasks, task.ThreadID, task.ID); conflict != "" {
			return fmt.Errorf("%w: thread %q has task %q", ErrThreadBusy, task.ThreadID, conflict)
		}
	}

	current.ActiveTaskID = task.ID
	if !task.UpdatedAt.IsZero() {
		current.UpdatedAt = task.UpdatedAt
	}
	next := cloneState(s.state)
	next.Tasks[task.ID] = task
	next.Sessions[key] = cloneSession(current)
	return s.commitLocked(next)
}

// BindTaskThread atomically reserves threadID for taskID and advances the
// session cursor only when that task is still selected. If the user selected
// the new thread after ThreadStart exposed it but before this bind, the task is
// attached to that already-selected cursor. The optional control is persisted
// even for a background task.
func (s *Store) BindTaskThread(
	taskID, threadID string,
	control domain.ThreadControlState,
	updatedAt time.Time,
) (domain.Task, domain.Session, error) {
	if strings.TrimSpace(taskID) == "" {
		return domain.Task{}, domain.Session{}, errors.New("task ID is required")
	}
	if strings.TrimSpace(threadID) == "" {
		return domain.Task{}, domain.Session{}, errors.New("thread ID is required")
	}
	if err := validateOptionalThreadControl(threadID, control); err != nil {
		return domain.Task{}, domain.Session{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureOpenLocked(); err != nil {
		return domain.Task{}, domain.Session{}, err
	}

	next := cloneState(s.state)
	task, ok := next.Tasks[taskID]
	if !ok {
		return domain.Task{}, domain.Session{}, fmt.Errorf("%w: %s", ErrTaskNotFound, taskID)
	}
	if isTerminalTaskStatus(task.Status) {
		return domain.Task{}, domain.Session{}, fmt.Errorf("task %q is already terminal", taskID)
	}
	previousThreadID := task.ThreadID
	if strings.TrimSpace(previousThreadID) != "" && previousThreadID != threadID {
		return domain.Task{}, domain.Session{}, fmt.Errorf("task %q is already bound to thread %q", taskID, previousThreadID)
	}
	if conflict := activeTaskOnThread(next.Tasks, threadID, taskID); conflict != "" {
		return domain.Task{}, domain.Session{}, fmt.Errorf("%w: thread %q has task %q", ErrThreadBusy, threadID, conflict)
	}

	key := sessionKey(task.ChatID, task.RequesterOpenID)
	session, exists := next.Sessions[key]
	if !exists {
		return domain.Task{}, domain.Session{}, fmt.Errorf("%w: task %q session is missing", ErrSessionChanged, taskID)
	}
	task.ThreadID = threadID
	if !updatedAt.IsZero() {
		task.UpdatedAt = updatedAt
	}
	next.Tasks[taskID] = task

	sessionChanged := false
	if control != "" {
		setSessionThreadControl(&session, threadID, control)
		sessionChanged = true
	}
	if session.ActiveTaskID == taskID && session.Workspace == task.Workspace && session.ThreadID == previousThreadID {
		session.ThreadID = threadID
		sessionChanged = true
	} else if session.ActiveTaskID == "" && session.Workspace == task.Workspace && session.ThreadID == threadID {
		session.ActiveTaskID = taskID
		sessionChanged = true
	}
	if sessionChanged && !updatedAt.IsZero() {
		session.UpdatedAt = updatedAt
	}
	if err := validateTask(taskID, task); err != nil {
		return domain.Task{}, domain.Session{}, err
	}
	if err := validateSession(key, session); err != nil {
		return domain.Task{}, domain.Session{}, err
	}
	next.Sessions[key] = cloneSession(session)
	if err := s.commitLocked(next); err != nil {
		return domain.Task{}, domain.Session{}, err
	}
	return task, cloneSession(session), nil
}

func (s *Store) GetTask(taskID string) (domain.Task, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	task, ok := s.state.Tasks[taskID]
	return task, ok
}

func (s *Store) ListTasks() []domain.Task {
	s.mu.RLock()
	defer s.mu.RUnlock()

	result := make([]domain.Task, 0, len(s.state.Tasks))
	for _, task := range s.state.Tasks {
		result = append(result, task)
	}
	return result
}

func (s *Store) SaveTask(task domain.Task) error {
	if err := validateTask(task.ID, task); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureOpenLocked(); err != nil {
		return err
	}

	next := cloneState(s.state)
	next.Tasks[task.ID] = task
	return s.commitLocked(next)
}

func (s *Store) UpdateTask(taskID string, update func(*domain.Task) error) error {
	if strings.TrimSpace(taskID) == "" {
		return errors.New("task ID is required")
	}
	if update == nil {
		return errors.New("task update function is required")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureOpenLocked(); err != nil {
		return err
	}

	next := cloneState(s.state)
	task, ok := next.Tasks[taskID]
	if !ok {
		task.ID = taskID
	}
	if err := update(&task); err != nil {
		return err
	}
	if err := validateTask(taskID, task); err != nil {
		return err
	}
	next.Tasks[taskID] = task
	return s.commitLocked(next)
}

// FinalizeTask atomically applies a terminal task update and clears the chat's
// active task when it still points at taskID.
func (s *Store) FinalizeTask(taskID, chatID string, update func(*domain.Task) error) error {
	if strings.TrimSpace(taskID) == "" {
		return errors.New("task ID is required")
	}
	if strings.TrimSpace(chatID) == "" {
		return errors.New("chat ID is required")
	}
	if update == nil {
		return errors.New("task finalize function is required")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureOpenLocked(); err != nil {
		return err
	}

	next := cloneState(s.state)
	task, ok := next.Tasks[taskID]
	if !ok {
		return fmt.Errorf("%w: %s", ErrTaskNotFound, taskID)
	}
	if task.ChatID != chatID {
		return fmt.Errorf("task %q belongs to chat %q, not %q", taskID, task.ChatID, chatID)
	}
	if err := update(&task); err != nil {
		return err
	}
	if err := validateTask(taskID, task); err != nil {
		return err
	}
	if !isTerminalTaskStatus(task.Status) {
		return fmt.Errorf("finalized task %q must have a terminal status", taskID)
	}
	next.Tasks[taskID] = task
	key := sessionKey(task.ChatID, task.RequesterOpenID)
	if session, exists := next.Sessions[key]; exists && session.ActiveTaskID == taskID {
		session.ActiveTaskID = ""
		if !task.UpdatedAt.IsZero() {
			session.UpdatedAt = task.UpdatedAt
		}
		next.Sessions[key] = session
	}
	return s.commitLocked(next)
}

// BeginEvent records a new event as processing. The bool is true only for the
// caller that created the ledger entry; false callers must not process it.
func (s *Store) BeginEvent(eventID string) (EventState, bool, error) {
	eventID = strings.TrimSpace(eventID)
	if eventID == "" {
		return "", false, errors.New("event ID is required")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureOpenLocked(); err != nil {
		return "", false, err
	}

	if state, ok := s.events[eventID]; ok {
		return state, false, nil
	}

	next := cloneState(s.state)
	next.Events = append(next.Events, eventRecord{ID: eventID, State: EventProcessing})
	if err := s.commitLocked(next); err != nil {
		return "", false, err
	}
	return EventProcessing, true, nil
}

func (s *Store) CompleteEvent(eventID string) error {
	eventID = strings.TrimSpace(eventID)
	if eventID == "" {
		return errors.New("event ID is required")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureOpenLocked(); err != nil {
		return err
	}
	state, ok := s.events[eventID]
	if !ok {
		return fmt.Errorf("%w: %s", ErrEventNotFound, eventID)
	}
	if state == EventCompleted {
		return nil
	}

	next := cloneState(s.state)
	for index := range next.Events {
		if next.Events[index].ID == eventID {
			next.Events[index].State = EventCompleted
			break
		}
	}
	return s.commitLocked(next)
}

// AbortEvent removes a processing entry so a delivery can be retried. A
// completed entry is intentionally left intact.
func (s *Store) AbortEvent(eventID string) error {
	eventID = strings.TrimSpace(eventID)
	if eventID == "" {
		return errors.New("event ID is required")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureOpenLocked(); err != nil {
		return err
	}
	state, ok := s.events[eventID]
	if !ok || state == EventCompleted {
		return nil
	}

	next := cloneState(s.state)
	for index := range next.Events {
		if next.Events[index].ID == eventID {
			next.Events = append(next.Events[:index], next.Events[index+1:]...)
			break
		}
	}
	return s.commitLocked(next)
}

func (s *Store) GetEventState(eventID string) (EventState, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	state, ok := s.events[strings.TrimSpace(eventID)]
	return state, ok
}

// CheckAndRecordEvent is retained for callers using the v1 API. New code
// should use BeginEvent followed by CompleteEvent or AbortEvent.
func (s *Store) CheckAndRecordEvent(eventID string) (bool, error) {
	eventID = strings.TrimSpace(eventID)
	if eventID == "" {
		return false, errors.New("event ID is required")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureOpenLocked(); err != nil {
		return false, err
	}
	if _, ok := s.events[eventID]; ok {
		return true, nil
	}
	next := cloneState(s.state)
	next.Events = append(next.Events, eventRecord{ID: eventID, State: EventCompleted})
	if err := s.commitLocked(next); err != nil {
		return false, err
	}
	return false, nil
}

func (s *Store) HasEvent(eventID string) bool {
	_, ok := s.GetEventState(eventID)
	return ok
}

func (s *Store) commitLocked(next diskState) error {
	if err := s.ensureOpenLocked(); err != nil {
		return err
	}
	next.Events = trimEvents(next.Events, s.maxEventIDs)
	trimTasks(&next, s.maxTasks)
	if err := writeState(s.path, next); err != nil {
		return err
	}
	s.state = next
	s.events = eventStateMap(next.Events)
	return nil
}

func readState(path string, maxEventIDs int) (diskState, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return newDiskState(), false, nil
	}
	if err != nil {
		return diskState{}, false, fmt.Errorf("read store state: %w", err)
	}

	var header struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(data, &header); err != nil {
		return diskState{}, false, corrupt(path, err)
	}

	var state diskState
	migrated := false
	switch header.Version {
	case 1:
		var legacy diskStateV1
		if err := decodeJSONStrict(data, &legacy); err != nil {
			return diskState{}, false, corrupt(path, err)
		}
		if err := validateDiskStateV1(legacy); err != nil {
			return diskState{}, false, corrupt(path, err)
		}
		state = diskState{
			Version:  stateVersion,
			Sessions: make(map[string]domain.Session),
			Tasks:    legacy.Tasks,
			Events:   make([]eventRecord, 0, len(legacy.EventIDs)),
		}
		for _, eventID := range legacy.EventIDs {
			state.Events = append(state.Events, eventRecord{ID: eventID, State: EventCompleted})
		}
		clearTaskThreads(&state)
		migrated = true
	case legacyStateVersion:
		if err := decodeJSONStrict(data, &state); err != nil {
			return diskState{}, false, corrupt(path, err)
		}
		// v2 could serialize an empty event ledger as null while cloning state.
		if state.Events == nil {
			state.Events = make([]eventRecord, 0)
		}
		if err := validateLegacyDiskStateVersion(state, legacyStateVersion); err != nil {
			return diskState{}, false, corrupt(path, err)
		}
		state.Version = stateVersion
		state.Sessions = make(map[string]domain.Session)
		clearTaskThreads(&state)
		migrated = true
	case sharedSessionStateVersion:
		if err := decodeJSONStrict(data, &state); err != nil {
			return diskState{}, false, corrupt(path, err)
		}
		if err := validateLegacyDiskStateVersion(state, sharedSessionStateVersion); err != nil {
			return diskState{}, false, corrupt(path, err)
		}
		state.Version = stateVersion
		migrateSharedSessions(&state)
		migrated = true
	case userScopedStateVersion:
		var legacy diskStateV4
		if err := decodeJSONStrict(data, &legacy); err != nil {
			return diskState{}, false, corrupt(path, err)
		}
		if err := validateDiskStateV4(legacy); err != nil {
			return diskState{}, false, corrupt(path, err)
		}
		state = migrateDiskStateV4(legacy)
		migrated = true
	case threadOwnershipStateVersion:
		if err := decodeJSONStrict(data, &state); err != nil {
			return diskState{}, false, corrupt(path, err)
		}
		if err := validateDiskStateVersion(state, threadOwnershipStateVersion); err != nil {
			return diskState{}, false, corrupt(path, err)
		}
		state.Version = stateVersion
		migrated = true
	case stateVersion:
		if err := decodeJSONStrict(data, &state); err != nil {
			return diskState{}, false, corrupt(path, err)
		}
		if err := validateDiskState(state); err != nil {
			return diskState{}, false, corrupt(path, err)
		}
	default:
		return diskState{}, false, corrupt(path, fmt.Errorf("unsupported state version %d", header.Version))
	}
	if migrated {
		if err := validateDiskState(state); err != nil {
			return diskState{}, false, corrupt(path, err)
		}
	}

	recoveredEvents := discardProcessingEvents(state.Events)
	if len(recoveredEvents) != len(state.Events) {
		migrated = true
	}
	state.Events = recoveredEvents
	trimmedEvents := trimEvents(state.Events, maxEventIDs)
	if len(trimmedEvents) != len(state.Events) {
		migrated = true
	}
	state.Events = trimmedEvents
	hardenPermissions(path, 0o600)
	return state, migrated, nil
}

func decodeJSONStrict(data []byte, target any) error {
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return errors.New("multiple JSON values")
		}
		return err
	}
	return nil
}

func writeState(path string, state diskState) (err error) {
	dir := filepath.Dir(path)
	file, err := os.CreateTemp(dir, ".state-*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary store state: %w", err)
	}
	tempPath := file.Name()
	defer func() {
		_ = file.Close()
		_ = os.Remove(tempPath)
	}()

	hardenPermissions(tempPath, 0o600)
	encoder := json.NewEncoder(file)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(state); err != nil {
		return fmt.Errorf("encode store state: %w", err)
	}
	if err := file.Sync(); err != nil {
		return fmt.Errorf("sync temporary store state: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close temporary store state: %w", err)
	}
	if err := replaceStateFile(tempPath, path); err != nil {
		return fmt.Errorf("replace store state: %w", err)
	}
	hardenPermissions(path, 0o600)
	syncDirectory(dir)
	return nil
}

func newDiskState() diskState {
	return diskState{
		Version:  stateVersion,
		Sessions: make(map[string]domain.Session),
		Tasks:    make(map[string]domain.Task),
		Events:   make([]eventRecord, 0),
	}
}

func cloneState(state diskState) diskState {
	next := diskState{
		Version:  state.Version,
		Sessions: make(map[string]domain.Session, len(state.Sessions)),
		Tasks:    make(map[string]domain.Task, len(state.Tasks)),
		Events:   append(make([]eventRecord, 0, len(state.Events)), state.Events...),
	}
	for key, session := range state.Sessions {
		next.Sessions[key] = cloneSession(session)
	}
	for key, task := range state.Tasks {
		next.Tasks[key] = task
	}
	return next
}

func cloneSession(session domain.Session) domain.Session {
	next := session
	if session.ThreadControls != nil {
		next.ThreadControls = make(map[string]domain.ThreadControlState, len(session.ThreadControls))
		for threadID, state := range session.ThreadControls {
			next.ThreadControls[threadID] = state
		}
	}
	return next
}

func validateDiskState(state diskState) error {
	return validateDiskStateVersion(state, stateVersion)
}

func validateDiskStateVersion(state diskState, version int) error {
	if state.Version != version {
		return fmt.Errorf("unsupported state version %d", state.Version)
	}
	if state.Sessions == nil {
		return errors.New("sessions must be an object")
	}
	if state.Tasks == nil {
		return errors.New("tasks must be an object")
	}
	if state.Events == nil {
		return errors.New("events must be an array")
	}
	for key, session := range state.Sessions {
		if err := validateSession(key, session); err != nil {
			return err
		}
	}
	for taskID, task := range state.Tasks {
		if err := validateTask(taskID, task); err != nil {
			return err
		}
	}
	return validateEventRecords(state.Events)
}

func validateDiskStateV4(state diskStateV4) error {
	if state.Version != userScopedStateVersion {
		return fmt.Errorf("unsupported state version %d", state.Version)
	}
	if state.Sessions == nil {
		return errors.New("sessions must be an object")
	}
	if state.Tasks == nil {
		return errors.New("tasks must be an object")
	}
	if state.Events == nil {
		return errors.New("events must be an array")
	}
	for key, session := range state.Sessions {
		if (session.ThreadManaged || session.ThreadReleased) && strings.TrimSpace(session.ThreadID) == "" {
			return fmt.Errorf("session %q controlled thread ID is required", key)
		}
		if err := validateSession(key, migrateSessionV4(session)); err != nil {
			return err
		}
	}
	for taskID, task := range state.Tasks {
		if err := validateTask(taskID, task); err != nil {
			return err
		}
	}
	return validateEventRecords(state.Events)
}

func validateLegacyDiskStateVersion(state diskState, version int) error {
	if state.Version != version {
		return fmt.Errorf("unsupported state version %d", state.Version)
	}
	if state.Sessions == nil {
		return errors.New("sessions must be an object")
	}
	if state.Tasks == nil {
		return errors.New("tasks must be an object")
	}
	if state.Events == nil {
		return errors.New("events must be an array")
	}
	for chatID, session := range state.Sessions {
		if err := validateLegacySession(chatID, session); err != nil {
			return err
		}
	}
	for taskID, task := range state.Tasks {
		if err := validateTask(taskID, task); err != nil {
			return err
		}
	}
	return validateEventRecords(state.Events)
}

func migrateDiskStateV4(legacy diskStateV4) diskState {
	state := diskState{
		Version:  stateVersion,
		Sessions: make(map[string]domain.Session, len(legacy.Sessions)),
		Tasks:    legacy.Tasks,
		Events:   legacy.Events,
	}
	for key, session := range legacy.Sessions {
		state.Sessions[key] = migrateSessionV4(session)
	}
	return state
}

func migrateSessionV4(legacy sessionV4) domain.Session {
	session := domain.Session{
		ChatID:          legacy.ChatID,
		RequesterOpenID: legacy.RequesterOpenID,
		Workspace:       legacy.Workspace,
		ThreadID:        legacy.ThreadID,
		ActiveTaskID:    legacy.ActiveTaskID,
		WatchEnabled:    legacy.WatchEnabled,
		UpdatedAt:       legacy.UpdatedAt,
	}
	switch {
	case legacy.ThreadReleased:
		session.ThreadControls = map[string]domain.ThreadControlState{
			legacy.ThreadID: domain.ThreadControlReleased,
		}
	case legacy.ThreadManaged:
		session.ThreadControls = map[string]domain.ThreadControlState{
			legacy.ThreadID: domain.ThreadControlManaged,
		}
	}
	return session
}

func migrateSharedSessions(state *diskState) {
	legacySessions := state.Sessions
	sessions := make(map[string]domain.Session)
	latest := make(map[string]domain.Task)
	threadOwners := make(map[string]string)
	ambiguousThreads := make(map[string]struct{})
	for _, task := range state.Tasks {
		if strings.TrimSpace(task.ChatID) == "" || strings.TrimSpace(task.RequesterOpenID) == "" ||
			strings.TrimSpace(task.Workspace) == "" || strings.TrimSpace(task.ThreadID) == "" {
			continue
		}
		owner := sessionKey(task.ChatID, task.RequesterOpenID) + "\x00" + task.Workspace
		if current, exists := threadOwners[task.ThreadID]; exists && current != owner {
			ambiguousThreads[task.ThreadID] = struct{}{}
			continue
		}
		threadOwners[task.ThreadID] = owner
	}
	for taskID, task := range state.Tasks {
		if _, ambiguous := ambiguousThreads[task.ThreadID]; !ambiguous {
			continue
		}
		task.ThreadID = ""
		task.TurnID = ""
		state.Tasks[taskID] = task
	}
	for _, task := range state.Tasks {
		if strings.TrimSpace(task.ChatID) == "" || strings.TrimSpace(task.RequesterOpenID) == "" ||
			strings.TrimSpace(task.Workspace) == "" || strings.TrimSpace(task.ThreadID) == "" {
			continue
		}
		if _, ambiguous := ambiguousThreads[task.ThreadID]; ambiguous {
			continue
		}
		key := sessionKey(task.ChatID, task.RequesterOpenID)
		current, exists := latest[key]
		if !exists || taskNewer(task, current) {
			latest[key] = task
		}
	}
	for key, task := range latest {
		sessions[key] = sessionFromTask(task)
	}
	for _, legacy := range legacySessions {
		if strings.TrimSpace(legacy.ActiveTaskID) == "" {
			continue
		}
		task, ok := state.Tasks[legacy.ActiveTaskID]
		if !ok || task.ChatID != legacy.ChatID || strings.TrimSpace(task.RequesterOpenID) == "" || strings.TrimSpace(task.Workspace) == "" {
			continue
		}
		session := sessionFromTask(task)
		if _, ambiguous := ambiguousThreads[task.ThreadID]; ambiguous {
			session.ThreadID = ""
		}
		session.ActiveTaskID = task.ID
		sessions[sessionKey(task.ChatID, task.RequesterOpenID)] = session
	}
	state.Sessions = sessions
}

func sessionFromTask(task domain.Task) domain.Session {
	updatedAt := task.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = task.CreatedAt
	}
	return domain.Session{
		ChatID:          task.ChatID,
		RequesterOpenID: task.RequesterOpenID,
		Workspace:       task.Workspace,
		ThreadID:        task.ThreadID,
		UpdatedAt:       updatedAt,
	}
}

func clearTaskThreads(state *diskState) {
	for taskID, task := range state.Tasks {
		task.ThreadID = ""
		task.TurnID = ""
		state.Tasks[taskID] = task
	}
}

func taskNewer(left, right domain.Task) bool {
	if !left.UpdatedAt.Equal(right.UpdatedAt) {
		return left.UpdatedAt.After(right.UpdatedAt)
	}
	if !left.CreatedAt.Equal(right.CreatedAt) {
		return left.CreatedAt.After(right.CreatedAt)
	}
	return left.ID > right.ID
}

func validateDiskStateV1(state diskStateV1) error {
	if state.Version != 1 {
		return fmt.Errorf("unsupported legacy state version %d", state.Version)
	}
	if state.Sessions == nil {
		return errors.New("sessions must be an object")
	}
	if state.Tasks == nil {
		return errors.New("tasks must be an object")
	}
	if state.EventIDs == nil {
		return errors.New("event_ids must be an array")
	}
	for chatID, session := range state.Sessions {
		if err := validateLegacySession(chatID, session); err != nil {
			return err
		}
	}
	for taskID, task := range state.Tasks {
		if err := validateTask(taskID, task); err != nil {
			return err
		}
	}
	seen := make(map[string]struct{}, len(state.EventIDs))
	for _, eventID := range state.EventIDs {
		if strings.TrimSpace(eventID) == "" {
			return errors.New("event_ids contains an empty ID")
		}
		if _, ok := seen[eventID]; ok {
			return fmt.Errorf("event_ids contains duplicate ID %q", eventID)
		}
		seen[eventID] = struct{}{}
	}
	return nil
}

func validateEventRecords(events []eventRecord) error {
	seen := make(map[string]struct{}, len(events))
	for _, event := range events {
		if strings.TrimSpace(event.ID) == "" {
			return errors.New("events contains an empty ID")
		}
		if event.State != EventProcessing && event.State != EventCompleted {
			return fmt.Errorf("event %q has invalid state %q", event.ID, event.State)
		}
		if _, ok := seen[event.ID]; ok {
			return fmt.Errorf("events contains duplicate ID %q", event.ID)
		}
		seen[event.ID] = struct{}{}
	}
	return nil
}

func validateOptionalThreadControl(threadID string, control domain.ThreadControlState) error {
	if control == "" {
		return nil
	}
	if strings.TrimSpace(threadID) == "" {
		return errors.New("controlled thread ID is required")
	}
	switch control {
	case domain.ThreadControlManaged, domain.ThreadControlReleased:
		return nil
	default:
		return fmt.Errorf("invalid thread control state %q", control)
	}
}

func setSessionThreadControl(session *domain.Session, threadID string, control domain.ThreadControlState) {
	if session.ThreadControls == nil {
		session.ThreadControls = make(map[string]domain.ThreadControlState)
	}
	session.ThreadControls[threadID] = control
}

func activeTaskOnThread(tasks map[string]domain.Task, threadID, exceptTaskID string) string {
	if strings.TrimSpace(threadID) == "" {
		return ""
	}
	for taskID, task := range tasks {
		if taskID != exceptTaskID && task.ThreadID == threadID && !isTerminalTaskStatus(task.Status) {
			return taskID
		}
	}
	return ""
}

func selectedThreadActiveTask(
	tasks map[string]domain.Task,
	chatID, requesterOpenID, workspace, threadID string,
) (string, error) {
	// An empty thread is a fresh logical selection. Other tasks may also be
	// waiting for ThreadStart, but they belong to earlier selections.
	if strings.TrimSpace(threadID) == "" {
		return "", nil
	}
	activeTaskID := ""
	for taskID, task := range tasks {
		if task.ThreadID != threadID || isTerminalTaskStatus(task.Status) {
			continue
		}
		if task.ChatID != chatID || task.RequesterOpenID != requesterOpenID || task.Workspace != workspace {
			return "", fmt.Errorf("%w: thread %q has task %q outside the selected session", ErrThreadBusy, threadID, taskID)
		}
		if activeTaskID != "" {
			return "", fmt.Errorf("%w: thread %q has multiple active tasks", ErrThreadBusy, threadID)
		}
		activeTaskID = taskID
	}
	return activeTaskID, nil
}

func validateSession(key string, session domain.Session) error {
	if strings.TrimSpace(key) == "" {
		return errors.New("session key is required")
	}
	if strings.TrimSpace(session.ChatID) == "" {
		return fmt.Errorf("session %q chat ID is required", key)
	}
	if strings.TrimSpace(session.RequesterOpenID) == "" {
		return fmt.Errorf("session %q requester open ID is required", key)
	}
	if expected := sessionKey(session.ChatID, session.RequesterOpenID); key != expected {
		return fmt.Errorf("session key %q does not match chat and requester", key)
	}
	if strings.TrimSpace(session.Workspace) == "" {
		return fmt.Errorf("session %q workspace is required", key)
	}
	if !validPermissionMode(session.PermissionMode, true) {
		return fmt.Errorf("session %q has invalid permission mode %q", key, session.PermissionMode)
	}
	if (session.PermissionsCardID == "") != (session.PermissionsCardMessageID == "") {
		return fmt.Errorf("session %q permissions card binding is incomplete", key)
	}
	if session.PermissionsFullAccessAllowed && session.PermissionsCardID == "" {
		return fmt.Errorf("session %q full access card authorization has no card binding", key)
	}
	for threadID, state := range session.ThreadControls {
		if strings.TrimSpace(threadID) == "" {
			return fmt.Errorf("session %q thread controls contains an empty thread ID", key)
		}
		switch state {
		case domain.ThreadControlManaged, domain.ThreadControlReleased:
		default:
			return fmt.Errorf("session %q thread %q has invalid control state %q", key, threadID, state)
		}
	}
	return nil
}

func validateLegacySession(chatID string, session domain.Session) error {
	if strings.TrimSpace(chatID) == "" {
		return errors.New("session chat ID is required")
	}
	if session.ChatID != chatID {
		return fmt.Errorf("session key %q does not match chat ID %q", chatID, session.ChatID)
	}
	if strings.TrimSpace(session.Workspace) == "" {
		return fmt.Errorf("session %q workspace is required", chatID)
	}
	return nil
}

func sessionKey(chatID, requesterOpenID string) string {
	sum := sha256.Sum256([]byte(chatID + "\x00" + requesterOpenID))
	return fmt.Sprintf("session_%x", sum)
}

func validateTask(key string, task domain.Task) error {
	if strings.TrimSpace(key) == "" {
		return errors.New("task ID is required")
	}
	if task.ID != key {
		return fmt.Errorf("task key %q does not match task ID %q", key, task.ID)
	}
	if strings.TrimSpace(task.ChatID) == "" {
		return fmt.Errorf("task %q chat ID is required", key)
	}
	if !validTaskStatus(task.Status) {
		return fmt.Errorf("task %q has invalid status %q", key, task.Status)
	}
	if !validPermissionMode(task.PermissionMode, true) {
		return fmt.Errorf("task %q has invalid permission mode %q", key, task.PermissionMode)
	}
	permissionFields := 0
	for _, value := range []string{task.Sandbox, task.ApprovalPolicy, task.ApprovalsReviewer} {
		if strings.TrimSpace(value) != "" {
			permissionFields++
		}
	}
	if permissionFields != 0 && permissionFields != 3 {
		return fmt.Errorf("task %q permissions snapshot is incomplete", key)
	}
	if task.PermissionMode != "" && permissionFields == 0 {
		return fmt.Errorf("task %q permission mode has no snapshot", key)
	}
	if permissionFields == 3 {
		if !validSandbox(task.Sandbox) || !validApprovalPolicy(task.ApprovalPolicy) || !validApprovalsReviewer(task.ApprovalsReviewer) {
			return fmt.Errorf("task %q has invalid permissions snapshot", key)
		}
		if task.PermissionMode != "" && !permissionModeMatchesTask(task) {
			return fmt.Errorf("task %q permission mode does not match its snapshot", key)
		}
	}
	return nil
}

func validPermissionMode(mode domain.PermissionMode, allowEmpty bool) bool {
	if mode == "" {
		return allowEmpty
	}
	switch mode {
	case domain.PermissionManual, domain.PermissionAutoReview, domain.PermissionUnattended, domain.PermissionFullAccess:
		return true
	default:
		return false
	}
}

func validSandbox(value string) bool {
	return value == "read-only" || value == "workspace-write" || value == "danger-full-access"
}

func validApprovalPolicy(value string) bool {
	return value == "untrusted" || value == "on-request" || value == "never"
}

func validApprovalsReviewer(value string) bool {
	return value == "user" || value == "auto_review"
}

func permissionModeMatchesTask(task domain.Task) bool {
	switch task.PermissionMode {
	case domain.PermissionManual:
		return task.Sandbox == "workspace-write" && task.ApprovalPolicy == "on-request" && task.ApprovalsReviewer == "user"
	case domain.PermissionAutoReview:
		return task.Sandbox == "workspace-write" && task.ApprovalPolicy == "on-request" && task.ApprovalsReviewer == "auto_review"
	case domain.PermissionUnattended:
		return task.Sandbox == "workspace-write" && task.ApprovalPolicy == "never" && task.ApprovalsReviewer == "user"
	case domain.PermissionFullAccess:
		return task.Sandbox == "danger-full-access" && task.ApprovalPolicy == "never" && task.ApprovalsReviewer == "user"
	default:
		return false
	}
}

func validTaskStatus(status domain.TaskStatus) bool {
	switch status {
	case domain.TaskQueued,
		domain.TaskRunning,
		domain.TaskWaitingApproval,
		domain.TaskCompleted,
		domain.TaskFailed,
		domain.TaskCanceled,
		domain.TaskInterrupted:
		return true
	default:
		return false
	}
}

func isTerminalTaskStatus(status domain.TaskStatus) bool {
	switch status {
	case domain.TaskCompleted, domain.TaskFailed, domain.TaskCanceled, domain.TaskInterrupted:
		return true
	default:
		return false
	}
}

func eventStateMap(events []eventRecord) map[string]EventState {
	result := make(map[string]EventState, len(events))
	for _, event := range events {
		result[event.ID] = event.State
	}
	return result
}

func trimEvents(events []eventRecord, max int) []eventRecord {
	if max <= 0 || len(events) <= max {
		return events
	}
	toRemove := len(events) - max
	result := make([]eventRecord, 0, len(events)-toRemove)
	for _, event := range events {
		if toRemove > 0 && event.State == EventCompleted {
			toRemove--
			continue
		}
		result = append(result, event)
	}
	return result
}

func discardProcessingEvents(events []eventRecord) []eventRecord {
	result := make([]eventRecord, 0, len(events))
	for _, event := range events {
		if event.State != EventProcessing {
			result = append(result, event)
		}
	}
	return result
}

func trimTasks(state *diskState, max int) bool {
	if max <= 0 || len(state.Tasks) <= max {
		return false
	}
	active := make(map[string]struct{}, len(state.Sessions))
	for _, session := range state.Sessions {
		if session.ActiveTaskID != "" {
			active[session.ActiveTaskID] = struct{}{}
		}
	}
	candidates := make([]domain.Task, 0, len(state.Tasks))
	for _, task := range state.Tasks {
		if _, isActive := active[task.ID]; !isActive && isTerminalTaskStatus(task.Status) {
			candidates = append(candidates, task)
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		left, right := candidates[i], candidates[j]
		if !left.UpdatedAt.Equal(right.UpdatedAt) {
			return left.UpdatedAt.Before(right.UpdatedAt)
		}
		if !left.CreatedAt.Equal(right.CreatedAt) {
			return left.CreatedAt.Before(right.CreatedAt)
		}
		return left.ID < right.ID
	})

	toRemove := len(state.Tasks) - max
	if toRemove > len(candidates) {
		toRemove = len(candidates)
	}
	for index := 0; index < toRemove; index++ {
		delete(state.Tasks, candidates[index].ID)
	}
	return toRemove > 0
}

func (s *Store) ensureOpenLocked() error {
	if s.closed {
		return ErrStoreClosed
	}
	return nil
}

func corrupt(path string, err error) error {
	return fmt.Errorf("%w: %s: %v", ErrCorrupt, path, err)
}

func hardenPermissions(path string, mode os.FileMode) {
	_ = os.Chmod(path, mode)
}

func syncDirectory(path string) {
	dir, err := os.Open(path)
	if err != nil {
		return
	}
	defer dir.Close()
	_ = dir.Sync()
}
