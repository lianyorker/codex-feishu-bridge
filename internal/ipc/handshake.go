package ipc

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"
)

type Role string

const (
	RoleGateway Role = "gateway"
	RoleWorker  Role = "worker"
)

const handshakeTimeout = 10 * time.Second

type handshakeFrame struct {
	Type        string `json:"type"`
	Role        Role   `json:"role"`
	ClientNonce string `json:"clientNonce"`
	ServerNonce string `json:"serverNonce,omitempty"`
	MAC         string `json:"mac"`
}

func AuthenticateClient(ctx context.Context, conn net.Conn, secret []byte, localRole, remoteRole Role) error {
	if err := validateHandshakeInputs(conn, secret, localRole, remoteRole); err != nil {
		return err
	}
	if err := setHandshakeDeadline(ctx, conn); err != nil {
		return err
	}
	defer conn.SetDeadline(time.Time{})

	clientNonce, err := newNonce()
	if err != nil {
		return err
	}
	hello := handshakeFrame{
		Type:        "client-hello",
		Role:        localRole,
		ClientNonce: clientNonce,
		MAC:         handshakeMAC(secret, "client-hello", localRole, remoteRole, clientNonce, ""),
	}
	if err := writeFrame(conn, hello); err != nil {
		return fmt.Errorf("send IPC client hello: %w", err)
	}
	serverHello, err := readHandshakeFrame(conn)
	if err != nil {
		return fmt.Errorf("read IPC server hello: %w", err)
	}
	if serverHello.Type != "server-hello" || serverHello.Role != remoteRole || serverHello.ClientNonce != clientNonce || serverHello.ServerNonce == "" {
		return errors.New("invalid IPC server hello")
	}
	wantMAC := handshakeMAC(secret, "server-hello", remoteRole, localRole, clientNonce, serverHello.ServerNonce)
	if !validMAC(serverHello.MAC, wantMAC) {
		return errors.New("IPC server authentication failed")
	}
	finish := handshakeFrame{
		Type:        "client-finish",
		Role:        localRole,
		ClientNonce: clientNonce,
		ServerNonce: serverHello.ServerNonce,
		MAC:         handshakeMAC(secret, "client-finish", localRole, remoteRole, clientNonce, serverHello.ServerNonce),
	}
	if err := writeFrame(conn, finish); err != nil {
		return fmt.Errorf("send IPC client finish: %w", err)
	}
	serverFinish, err := readHandshakeFrame(conn)
	if err != nil {
		return fmt.Errorf("read IPC server finish: %w", err)
	}
	if serverFinish.Type != "server-finish" || serverFinish.Role != remoteRole || serverFinish.ClientNonce != clientNonce || serverFinish.ServerNonce != serverHello.ServerNonce {
		return errors.New("invalid IPC server finish")
	}
	wantMAC = handshakeMAC(secret, "server-finish", remoteRole, localRole, clientNonce, serverHello.ServerNonce)
	if !validMAC(serverFinish.MAC, wantMAC) {
		return errors.New("IPC server finish authentication failed")
	}
	return nil
}

func AuthenticateServer(ctx context.Context, conn net.Conn, secret []byte, localRole, remoteRole Role) error {
	if err := validateHandshakeInputs(conn, secret, localRole, remoteRole); err != nil {
		return err
	}
	if err := setHandshakeDeadline(ctx, conn); err != nil {
		return err
	}
	defer conn.SetDeadline(time.Time{})

	hello, err := readHandshakeFrame(conn)
	if err != nil {
		return fmt.Errorf("read IPC client hello: %w", err)
	}
	if hello.Type != "client-hello" || hello.Role != remoteRole || hello.ClientNonce == "" || hello.ServerNonce != "" {
		return errors.New("invalid IPC client hello")
	}
	wantMAC := handshakeMAC(secret, "client-hello", remoteRole, localRole, hello.ClientNonce, "")
	if !validMAC(hello.MAC, wantMAC) {
		return errors.New("IPC client authentication failed")
	}
	serverNonce, err := newNonce()
	if err != nil {
		return err
	}
	serverHello := handshakeFrame{
		Type:        "server-hello",
		Role:        localRole,
		ClientNonce: hello.ClientNonce,
		ServerNonce: serverNonce,
		MAC:         handshakeMAC(secret, "server-hello", localRole, remoteRole, hello.ClientNonce, serverNonce),
	}
	if err := writeFrame(conn, serverHello); err != nil {
		return fmt.Errorf("send IPC server hello: %w", err)
	}
	finish, err := readHandshakeFrame(conn)
	if err != nil {
		return fmt.Errorf("read IPC client finish: %w", err)
	}
	if finish.Type != "client-finish" || finish.Role != remoteRole || finish.ClientNonce != hello.ClientNonce || finish.ServerNonce != serverNonce {
		return errors.New("invalid IPC client finish")
	}
	wantMAC = handshakeMAC(secret, "client-finish", remoteRole, localRole, hello.ClientNonce, serverNonce)
	if !validMAC(finish.MAC, wantMAC) {
		return errors.New("IPC client finish authentication failed")
	}
	serverFinish := handshakeFrame{
		Type:        "server-finish",
		Role:        localRole,
		ClientNonce: hello.ClientNonce,
		ServerNonce: serverNonce,
		MAC:         handshakeMAC(secret, "server-finish", localRole, remoteRole, hello.ClientNonce, serverNonce),
	}
	if err := writeFrame(conn, serverFinish); err != nil {
		return fmt.Errorf("send IPC server finish: %w", err)
	}
	return nil
}

func validateHandshakeInputs(conn net.Conn, secret []byte, localRole, remoteRole Role) error {
	if conn == nil {
		return errors.New("IPC connection is required")
	}
	if len(secret) < 32 {
		return errors.New("IPC secret must contain at least 32 bytes")
	}
	if localRole == "" || remoteRole == "" || localRole == remoteRole {
		return errors.New("distinct IPC roles are required")
	}
	return nil
}

func setHandshakeDeadline(ctx context.Context, conn net.Conn) error {
	deadline := time.Now().Add(handshakeTimeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	if err := conn.SetDeadline(deadline); err != nil {
		return fmt.Errorf("set IPC handshake deadline: %w", err)
	}
	return nil
}

func readHandshakeFrame(conn net.Conn) (handshakeFrame, error) {
	payload, err := readFrame(conn)
	if err != nil {
		return handshakeFrame{}, err
	}
	var frame handshakeFrame
	decoder := json.NewDecoder(strings.NewReader(string(payload)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&frame); err != nil {
		return handshakeFrame{}, err
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return handshakeFrame{}, errors.New("IPC handshake frame contains trailing JSON")
		}
		return handshakeFrame{}, fmt.Errorf("decode trailing IPC handshake data: %w", err)
	}
	return frame, nil
}

func newNonce() (string, error) {
	value := make([]byte, 32)
	if _, err := rand.Read(value); err != nil {
		return "", fmt.Errorf("generate IPC nonce: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(value), nil
}

func handshakeMAC(secret []byte, phase string, sender, receiver Role, clientNonce, serverNonce string) string {
	mac := hmac.New(sha256.New, secret)
	for _, value := range []string{"codex-feishu-bridge-ipc-v1", phase, string(sender), string(receiver), clientNonce, serverNonce} {
		mac.Write([]byte{0})
		mac.Write([]byte(value))
	}
	return hex.EncodeToString(mac.Sum(nil))
}

func validMAC(got, want string) bool {
	gotBytes, err := hex.DecodeString(got)
	if err != nil {
		return false
	}
	wantBytes, err := hex.DecodeString(want)
	return err == nil && hmac.Equal(gotBytes, wantBytes)
}
