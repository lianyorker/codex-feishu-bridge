package bridge

import "testing"

func TestDangerousCommandPolicy(t *testing.T) {
	tests := []struct {
		command string
		blocked bool
	}{
		{command: "go test ./..."},
		{command: "git status"},
		{command: "rm generated.txt"},
		{command: "Remove-Item generated.txt"},
		{command: "rm -rf .", blocked: true},
		{command: "find . -delete", blocked: true},
		{command: "powershell -Command Remove-Item . -Recurse -Force", blocked: true},
		{command: "cmd /c rd /s /q .", blocked: true},
		{command: "git reset --hard HEAD", blocked: true},
		{command: "git clean -fdx", blocked: true},
		{command: "git push --force-with-lease", blocked: true},
		{command: "sudo apt-get update", blocked: true},
		{command: "shutdown /s /t 0", blocked: true},
		{command: "diskutil eraseDisk APFS Test disk2", blocked: true},
		{command: "taskkill /f /im codex-feishu-worker.exe", blocked: true},
	}
	for _, test := range tests {
		t.Run(test.command, func(t *testing.T) {
			blocked := dangerousCommandReason(test.command) != ""
			if blocked != test.blocked {
				t.Fatalf("dangerousCommandReason(%q) blocked = %t, want %t", test.command, blocked, test.blocked)
			}
		})
	}
}
