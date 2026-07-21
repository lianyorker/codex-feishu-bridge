package ipc

import (
	"context"
	"io/fs"
	"net"
)

type ListenConfig struct {
	Endpoint           string
	SecurityDescriptor string
	SocketMode         fs.FileMode
}

func Listen(config ListenConfig) (net.Listener, error) {
	return listen(config)
}

func Dial(ctx context.Context, endpoint string) (net.Conn, error) {
	return dial(ctx, endpoint)
}
