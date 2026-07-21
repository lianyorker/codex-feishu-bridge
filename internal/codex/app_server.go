package codex

// AppServerArgs does not override provider, authentication, or user config.
func AppServerArgs() []string {
	return []string{
		"app-server",
		"--stdio",
	}
}
