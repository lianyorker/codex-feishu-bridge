package bridge

import "testing"

func TestParseCommand(t *testing.T) {
	tests := []struct {
		input string
		kind  CommandKind
		arg   string
	}{
		{"fix the tests", CommandPrompt, "fix the tests"},
		{" /project auto-toolkit ", CommandProject, "auto-toolkit"},
		{"/stop", CommandCancel, ""},
		{"/cancel task_1234567890", CommandCancel, "task_1234567890"},
		{"/new ignored", CommandNew, ""},
		{"/tasks all 2", CommandTasks, "all 2"},
		{"/task 2", CommandTask, "2"},
		{"/status task_1234567890", CommandStatus, "task_1234567890"},
		{"/resume", CommandResume, ""},
		{"/resume 1", CommandResume, "1"},
		{"/sessions", CommandSessions, ""},
		{"/threads 2", CommandSessions, "2"},
		{"/session 2", CommandSession, "2"},
		{"/use 019f-thread", CommandSession, "019f-thread"},
		{"/fork 1", CommandFork, "1"},
		{"/release ignored", CommandRelease, ""},
		{"/watch on", CommandWatch, "on"},
		{"/permissions full-access", CommandPermissions, "full-access"},
		{"/permission", CommandPermissions, ""},
		{"/unknown", CommandHelp, ""},
		{"", CommandHelp, ""},
	}
	for _, test := range tests {
		got := ParseCommand(test.input)
		if got.Kind != test.kind || got.Arg != test.arg {
			t.Errorf("ParseCommand(%q) = %+v, want kind=%q arg=%q", test.input, got, test.kind, test.arg)
		}
	}
}
