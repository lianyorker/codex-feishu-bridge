package runtimeenv

import (
	"os"
	"strings"
	"testing"
)

func TestWorkerRejectsAnyFeishuEnvironment(t *testing.T) {
	t.Setenv(IPCSecretName, strings.Repeat("s", 32))
	t.Setenv("FEISHU_APP_SECRET", "")
	if _, err := WorkerIPCSecret(); err == nil || !strings.Contains(err.Error(), "FEISHU_*") {
		t.Fatalf("WorkerIPCSecret() error = %v", err)
	}
}

func TestWorkerLoadsOnlyIPCSecret(t *testing.T) {
	unsetEnv(t, "FEISHU_APP_ID")
	unsetEnv(t, "FEISHU_APP_SECRET")
	t.Setenv(IPCSecretName, strings.Repeat("s", 32))
	secret, err := WorkerIPCSecret()
	if err != nil || len(secret) != 32 {
		t.Fatalf("WorkerIPCSecret() = %d bytes, %v", len(secret), err)
	}
}

func TestGatewayRequiresFeishuAndRejectsCodexEnvironment(t *testing.T) {
	t.Setenv("FEISHU_APP_ID", "cli_test")
	t.Setenv("FEISHU_APP_SECRET", "secret")
	t.Setenv(IPCSecretName, strings.Repeat("s", 32))
	t.Setenv("CODEX_HOME", "C:/forbidden")
	if _, err := Gateway(); err == nil || !strings.Contains(err.Error(), "CODEX_HOME") {
		t.Fatalf("Gateway() error = %v", err)
	}
}

func TestGatewayLoadsSeparatedCredentials(t *testing.T) {
	for _, name := range []string{"CODEX_HOME", "OPENAI_API_KEY", "CODEX_ACCESS_TOKEN", "ANTHROPIC_API_KEY"} {
		unsetEnv(t, name)
	}
	t.Setenv("FEISHU_APP_ID", "cli_test")
	t.Setenv("FEISHU_APP_SECRET", "secret")
	t.Setenv(IPCSecretName, strings.Repeat("s", 32))
	environment, err := Gateway()
	if err != nil {
		t.Fatal(err)
	}
	if environment.AppID != "cli_test" || environment.AppSecret != "secret" || len(environment.IPCSecret) != 32 {
		t.Fatalf("Gateway() = %+v", environment)
	}
}

func unsetEnv(t *testing.T, name string) {
	t.Helper()
	value, present := os.LookupEnv(name)
	if err := os.Unsetenv(name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if present {
			_ = os.Setenv(name, value)
		} else {
			_ = os.Unsetenv(name)
		}
	})
}
