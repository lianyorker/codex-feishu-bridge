package bridge

import (
	"path/filepath"
	"strings"
)

const dangerousCommandBlocked = "dangerous command is blocked by Bridge policy"

func dangerousCommandReason(command string) string {
	tokens := commandTokens(command)
	for index, token := range tokens {
		name := commandName(token)
		switch name {
		case "sudo", "doas", "pkexec", "su", "runas":
			return dangerousCommandBlocked
		case "shutdown", "reboot", "poweroff", "halt", "init", "systemctl", "mkfs", "fdisk", "sfdisk", "parted", "diskpart", "format", "bcdedit":
			return dangerousCommandBlocked
		case "kill", "pkill", "killall", "taskkill", "stop-process", "stop-computer", "restart-computer":
			return dangerousCommandBlocked
		case "clear-disk", "initialize-disk", "format-volume", "remove-partition", "takeown":
			return dangerousCommandBlocked
		case "rm":
			if hasFlag(tokens[index+1:], "recursive", 'r') {
				return dangerousCommandBlocked
			}
		case "rmdir", "rd":
			if hasFlag(tokens[index+1:], "recursive", 'r') || hasWindowsFlag(tokens[index+1:], "s") {
				return dangerousCommandBlocked
			}
		case "del", "erase":
			if hasWindowsFlag(tokens[index+1:], "s") {
				return dangerousCommandBlocked
			}
		case "remove-item":
			if hasFlag(tokens[index+1:], "recurse", 'r') {
				return dangerousCommandBlocked
			}
		case "find":
			if containsToken(tokens[index+1:], "-delete") {
				return dangerousCommandBlocked
			}
		case "git":
			if dangerousGitCommand(tokens[index+1:]) {
				return dangerousCommandBlocked
			}
		case "reg", "sc":
			if containsToken(tokens[index+1:], "delete") {
				return dangerousCommandBlocked
			}
		case "diskutil":
			for _, operation := range []string{"erasedisk", "erasevolume", "partitiondisk", "deletevolume"} {
				if containsToken(tokens[index+1:], operation) {
					return dangerousCommandBlocked
				}
			}
		}
	}
	return ""
}

func commandTokens(command string) []string {
	fields := strings.FieldsFunc(command, func(value rune) bool {
		switch value {
		case ' ', '\t', '\r', '\n', ';', '&', '|', '(', ')':
			return true
		default:
			return false
		}
	})
	result := make([]string, 0, len(fields))
	for _, field := range fields {
		field = strings.Trim(strings.ToLower(field), "\"'`")
		if field != "" {
			result = append(result, field)
		}
	}
	return result
}

func commandName(token string) string {
	name := strings.ToLower(filepath.Base(token))
	for _, suffix := range []string{".exe", ".cmd", ".bat", ".ps1"} {
		name = strings.TrimSuffix(name, suffix)
	}
	return name
}

func hasFlag(tokens []string, long string, short rune) bool {
	for _, token := range tokens {
		if token == "--"+long || token == "-"+long {
			return true
		}
		if strings.HasPrefix(token, "-") && !strings.HasPrefix(token, "--") && strings.ContainsRune(token[1:], short) {
			return true
		}
	}
	return false
}

func hasWindowsFlag(tokens []string, flag string) bool {
	for _, token := range tokens {
		if strings.EqualFold(token, "/"+flag) {
			return true
		}
	}
	return false
}

func containsToken(tokens []string, value string) bool {
	for _, token := range tokens {
		if strings.EqualFold(token, value) {
			return true
		}
	}
	return false
}

func dangerousGitCommand(tokens []string) bool {
	if len(tokens) == 0 {
		return false
	}
	switch tokens[0] {
	case "reset":
		return containsToken(tokens[1:], "--hard")
	case "clean":
		return hasFlag(tokens[1:], "force", 'f')
	case "restore":
		return true
	case "checkout":
		return containsToken(tokens[1:], "--") && containsToken(tokens[1:], ".")
	case "push":
		return hasFlag(tokens[1:], "force", 'f') || containsToken(tokens[1:], "--force-with-lease")
	case "branch":
		return containsToken(tokens[1:], "-d")
	default:
		return false
	}
}
