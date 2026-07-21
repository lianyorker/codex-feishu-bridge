package runtimeenv

import (
	"errors"
	"os"
	"strings"
)

const IPCSecretName = "CFB_IPC_SECRET"

type GatewayEnvironment struct {
	AppID     string
	AppSecret string
	IPCSecret []byte
}

func WorkerIPCSecret() ([]byte, error) {
	for _, entry := range os.Environ() {
		name, _, ok := strings.Cut(entry, "=")
		if ok && strings.HasPrefix(strings.ToUpper(name), "FEISHU_") {
			return nil, errors.New("worker environment must not contain FEISHU_* variables")
		}
	}
	return ipcSecret()
}

func Gateway() (GatewayEnvironment, error) {
	for _, name := range []string{"CODEX_HOME", "OPENAI_API_KEY", "CODEX_ACCESS_TOKEN", "ANTHROPIC_API_KEY"} {
		if _, present := os.LookupEnv(name); present {
			return GatewayEnvironment{}, errors.New("gateway environment must not contain " + name)
		}
	}
	appID := strings.TrimSpace(os.Getenv("FEISHU_APP_ID"))
	if appID == "" {
		return GatewayEnvironment{}, errors.New("FEISHU_APP_ID is required")
	}
	appSecret := strings.TrimSpace(os.Getenv("FEISHU_APP_SECRET"))
	if appSecret == "" {
		return GatewayEnvironment{}, errors.New("FEISHU_APP_SECRET is required")
	}
	secret, err := ipcSecret()
	if err != nil {
		return GatewayEnvironment{}, err
	}
	return GatewayEnvironment{AppID: appID, AppSecret: appSecret, IPCSecret: secret}, nil
}

func ipcSecret() ([]byte, error) {
	secret := []byte(strings.TrimSpace(os.Getenv(IPCSecretName)))
	if len(secret) < 32 {
		return nil, errors.New(IPCSecretName + " must contain at least 32 bytes")
	}
	return secret, nil
}
