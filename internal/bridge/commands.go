package bridge

import "strings"

type CommandKind string

const (
	CommandPrompt      CommandKind = "prompt"
	CommandHelp        CommandKind = "help"
	CommandNew         CommandKind = "new"
	CommandProject     CommandKind = "project"
	CommandProjects    CommandKind = "projects"
	CommandTasks       CommandKind = "tasks"
	CommandTask        CommandKind = "task"
	CommandStatus      CommandKind = "status"
	CommandCancel      CommandKind = "cancel"
	CommandResume      CommandKind = "resume"
	CommandSessions    CommandKind = "sessions"
	CommandSession     CommandKind = "session"
	CommandFork        CommandKind = "fork"
	CommandRelease     CommandKind = "release"
	CommandWatch       CommandKind = "watch"
	CommandPermissions CommandKind = "permissions"
)

type Command struct {
	Kind CommandKind
	Arg  string
}

func ParseCommand(text string) Command {
	text = strings.TrimSpace(text)
	if text == "" {
		return Command{Kind: CommandHelp}
	}
	if !strings.HasPrefix(text, "/") {
		return Command{Kind: CommandPrompt, Arg: text}
	}

	parts := strings.Fields(text)
	name := strings.ToLower(strings.TrimPrefix(parts[0], "/"))
	arg := ""
	if len(parts) > 1 {
		arg = strings.TrimSpace(strings.Join(parts[1:], " "))
	}
	switch name {
	case "help":
		return Command{Kind: CommandHelp}
	case "new":
		return Command{Kind: CommandNew}
	case "project":
		return Command{Kind: CommandProject, Arg: arg}
	case "projects":
		return Command{Kind: CommandProjects}
	case "tasks":
		return Command{Kind: CommandTasks, Arg: arg}
	case "task":
		return Command{Kind: CommandTask, Arg: arg}
	case "status":
		return Command{Kind: CommandStatus, Arg: arg}
	case "cancel", "stop":
		return Command{Kind: CommandCancel, Arg: arg}
	case "resume":
		return Command{Kind: CommandResume, Arg: arg}
	case "sessions", "threads":
		return Command{Kind: CommandSessions, Arg: arg}
	case "session", "use":
		return Command{Kind: CommandSession, Arg: arg}
	case "fork":
		return Command{Kind: CommandFork, Arg: arg}
	case "release":
		return Command{Kind: CommandRelease}
	case "watch":
		return Command{Kind: CommandWatch, Arg: arg}
	case "permissions", "permission":
		return Command{Kind: CommandPermissions, Arg: arg}
	default:
		return Command{Kind: CommandHelp}
	}
}
