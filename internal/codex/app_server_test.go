package codex

import (
	"reflect"
	"testing"
)

func TestAppServerArgsDoNotOverrideUserConfiguration(t *testing.T) {
	args := AppServerArgs()
	want := []string{"app-server", "--stdio"}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("AppServerArgs() = %#v, want %#v", args, want)
	}
	if second := AppServerArgs(); !reflect.DeepEqual(args, second) {
		t.Fatalf("AppServerArgs() is not stable: %#v != %#v", args, second)
	}
}
