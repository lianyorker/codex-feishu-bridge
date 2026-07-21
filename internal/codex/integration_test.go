package codex

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestRealAppServerInitialize(t *testing.T) {
	if os.Getenv("CODEX_INTEGRATION") != "1" {
		t.Skip("set CODEX_INTEGRATION=1 to run against the installed Codex CLI")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	workspace := t.TempDir()
	codexHome := t.TempDir()
	client, result, err := Start(ctx, Options{
		Command: integrationCodexCommand(),
		Args:    AppServerArgs(),
		// Codex may retain a shared helper with the app-server CWD after exit.
		Dir: os.TempDir(),
		Env: []string{"CODEX_HOME=" + codexHome},
		RemoveEnv: []string{
			"CODEX_HOME",
		},
		Initialize: InitializeParams{
			ClientInfo: ClientInfo{
				Name:    "codex_feishu_bridge_test",
				Title:   "Codex Feishu Bridge Test",
				Version: "test",
			},
			Capabilities: &Capabilities{ExperimentalAPI: true},
		},
	})
	if err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	if result.PlatformOS == "" {
		t.Fatal("initialize response did not include platformOs")
	}
	closed := false
	defer func() {
		if closed {
			return
		}
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer closeCancel()
		_ = client.Close(closeCtx)
	}()
	if !equalTestPath(result.CodexHome, codexHome) {
		t.Fatalf("initialize codexHome = %q, want %q", result.CodexHome, codexHome)
	}
	thread, err := client.ThreadStart(ctx, ThreadStartParams{
		CWD:                   workspace,
		ApprovalPolicy:        "on-request",
		ApprovalsReviewer:     ApprovalsReviewerUser,
		RuntimeWorkspaceRoots: []string{workspace},
		Sandbox:               "workspace-write",
		Ephemeral:             true,
	})
	if err != nil {
		t.Fatalf("ThreadStart() schema contract error = %v; stderr=%s", err, client.Stderr())
	}
	if thread.ID == "" {
		t.Fatal("ThreadStart() returned an empty thread ID")
	}
	unsubscribed, err := client.ThreadUnsubscribe(ctx, ThreadUnsubscribeParams{ThreadID: thread.ID})
	if err != nil || unsubscribed.Status != "unsubscribed" {
		t.Fatalf("ThreadUnsubscribe() = %#v, %v; stderr=%s", unsubscribed, err, client.Stderr())
	}
	closeCtx, closeCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer closeCancel()
	if err := client.Close(closeCtx); err != nil {
		t.Fatalf("Close() error = %v; stderr=%s", err, client.Stderr())
	}
	closed = true
}

func TestInstalledAppServerSchemaContract(t *testing.T) {
	if os.Getenv("CODEX_INTEGRATION") != "1" {
		t.Skip("set CODEX_INTEGRATION=1 to validate the installed Codex CLI schema")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	outputDirectory := t.TempDir()
	command := exec.CommandContext(ctx, integrationCodexCommand(), "app-server", "generate-json-schema", "--experimental", "--out", outputDirectory)
	command.Env = processEnvironment(os.Environ(), []string{"CODEX_HOME=" + t.TempDir()}, []string{"CODEX_HOME"})
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generate Codex app-server schema: %v; output=%s", err, strings.TrimSpace(string(output)))
	}

	for _, file := range []string{"ThreadStartParams.json", "ThreadResumeParams.json", "ThreadForkParams.json", "TurnStartParams.json"} {
		requireSchemaProperties(t, filepath.Join(outputDirectory, "v2", file), "approvalsReviewer", "runtimeWorkspaceRoots")
	}
	requireSchemaDefinitionStringValues(t, filepath.Join(outputDirectory, "v2", "ThreadStartParams.json"),
		"ApprovalsReviewer", "user", "auto_review",
	)
	requireSchemaDefinitionStringValues(t, filepath.Join(outputDirectory, "v2", "ThreadStartParams.json"),
		"AskForApproval", "untrusted", "on-request", "never",
	)
	requireSchemaProperties(t, filepath.Join(outputDirectory, "v2", "ThreadListParams.json"), "cwd", "sourceKinds")
	requireSchemaProperties(t, filepath.Join(outputDirectory, "v2", "ThreadReadParams.json"), "threadId", "includeTurns")
	requireSchemaStringValues(t, filepath.Join(outputDirectory, "v2", "ThreadUnsubscribeResponse.json"),
		"unsubscribed", "notSubscribed", "notLoaded",
	)
	requireSchemaProperties(t, filepath.Join(outputDirectory, "CommandExecutionRequestApprovalParams.json"),
		"availableDecisions",
		"proposedExecpolicyAmendment",
		"proposedNetworkPolicyAmendments",
		"networkApprovalContext",
		"additionalPermissions",
	)
	requireSchemaStringValues(t, filepath.Join(outputDirectory, "ServerRequest.json"), MethodMCPElicitation, MethodDynamicToolCall)
}

func integrationCodexCommand() string {
	if command := strings.TrimSpace(os.Getenv("CODEX_BIN")); command != "" {
		return command
	}
	if runtime.GOOS == "windows" {
		return "codex.cmd"
	}
	return "codex"
}

func requireSchemaProperties(t *testing.T, path string, names ...string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatalf("decode schema %s: %v", path, err)
	}
	for _, name := range names {
		if _, ok := schema.Properties[name]; !ok {
			t.Errorf("schema %s does not define property %q", filepath.Base(path), name)
		}
	}
}

func requireSchemaStringValues(t *testing.T, path string, values ...string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var document any
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatalf("decode schema %s: %v", path, err)
	}
	for _, value := range values {
		if !schemaContainsString(document, value) {
			t.Errorf("schema %s does not contain %q", filepath.Base(path), value)
		}
	}
}

func requireSchemaDefinitionStringValues(t *testing.T, path, definition string, values ...string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Definitions map[string]json.RawMessage `json:"definitions"`
	}
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatalf("decode schema %s: %v", path, err)
	}
	raw, ok := schema.Definitions[definition]
	if !ok {
		t.Fatalf("schema %s does not define %q", filepath.Base(path), definition)
	}
	var document any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatalf("decode definition %q in schema %s: %v", definition, path, err)
	}
	for _, value := range values {
		if !schemaContainsString(document, value) {
			t.Errorf("definition %q in schema %s does not contain %q", definition, filepath.Base(path), value)
		}
	}
}

func schemaContainsString(value any, target string) bool {
	switch value := value.(type) {
	case string:
		return value == target
	case []any:
		for _, item := range value {
			if schemaContainsString(item, target) {
				return true
			}
		}
	case map[string]any:
		for _, item := range value {
			if schemaContainsString(item, target) {
				return true
			}
		}
	}
	return false
}

func equalTestPath(left, right string) bool {
	left, leftErr := filepath.Abs(left)
	right, rightErr := filepath.Abs(right)
	if leftErr != nil || rightErr != nil {
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(filepath.Clean(left), filepath.Clean(right))
	}
	return filepath.Clean(left) == filepath.Clean(right)
}
