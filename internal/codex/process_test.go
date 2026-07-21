package codex

import (
	"reflect"
	"testing"
)

func TestProcessEnvironmentRemovesSecretAndKeepsAdditions(t *testing.T) {
	base := []string{
		"KEEP=value",
		"FEISHU_APP_SECRET=secret",
		"CODEX_HOME=host-codex-home",
		"OPENAI_API_KEY=user-managed-key",
	}
	additions := []string{"EXTRA=value", "CODEX_HOME=isolated-codex-home"}
	got := processEnvironment(base, additions, []string{"FEISHU_APP_SECRET"})
	want := []string{
		"KEEP=value",
		"OPENAI_API_KEY=user-managed-key",
		"EXTRA=value",
		"CODEX_HOME=isolated-codex-home",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("processEnvironment() = %v, want %v", got, want)
	}
}
