package codex

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestServerRequestRespondUserInputUsesOfficialResponseShape(t *testing.T) {
	request, transport, client := receiveServerRequest(t, MethodRequestUserInput)
	defer closeTestClient(t, client, transport)

	responseCh := readClientMessage(t, transport)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := request.RespondUserInput(ctx, map[string]UserInputAnswer{
		"confirm_path": {Answers: []string{"yes"}},
	}); err != nil {
		t.Fatalf("RespondUserInput() error = %v", err)
	}
	response := <-responseCh
	var result UserInputResponse
	if err := json.Unmarshal(response["result"], &result); err != nil {
		t.Fatalf("decode user input result: %v", err)
	}
	answer, ok := result.Answers["confirm_path"]
	if !ok || len(answer.Answers) != 1 || answer.Answers[0] != "yes" {
		t.Fatalf("user input result = %+v", result)
	}
	if string(response["id"]) != `"request-1"` {
		t.Fatalf("response id = %s", response["id"])
	}
}

func TestServerRequestRespondEmptyUserInputUsesObjectNotNull(t *testing.T) {
	request, transport, client := receiveServerRequest(t, MethodRequestUserInput)
	defer closeTestClient(t, client, transport)

	responseCh := readClientMessage(t, transport)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := request.RespondUserInput(ctx, nil); err != nil {
		t.Fatalf("RespondUserInput() error = %v", err)
	}
	response := <-responseCh
	if got := string(response["result"]); got != `{"answers":{}}` {
		t.Fatalf("empty user input result = %s", got)
	}
}

func TestServerRequestRespondNoPermissionsGrantsNothingForTurn(t *testing.T) {
	request, transport, client := receiveServerRequest(t, MethodPermissionsApproval)
	defer closeTestClient(t, client, transport)

	responseCh := readClientMessage(t, transport)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := request.RespondNoPermissions(ctx); err != nil {
		t.Fatalf("RespondNoPermissions() error = %v", err)
	}
	response := <-responseCh
	if got := string(response["result"]); got != `{"permissions":{},"scope":"turn"}` {
		t.Fatalf("permissions result = %s", got)
	}
}

func receiveServerRequest(t *testing.T, method string) (*ServerRequest, *memoryTransport, *Client) {
	return receiveServerRequestWithParams(t, method, map[string]any{})
}

func receiveServerRequestWithParams(t *testing.T, method string, params any) (*ServerRequest, *memoryTransport, *Client) {
	t.Helper()
	transport := newMemoryTransport("")
	client := NewClient(transport, Options{})
	if err := transport.send(map[string]any{"id": "request-1", "method": method, "params": params}); err != nil {
		t.Fatal(err)
	}
	select {
	case event := <-client.Events():
		if event.Kind != EventServerRequest || event.Request == nil {
			t.Fatalf("server request event = %+v", event)
		}
		return event.Request, transport, client
	case <-time.After(time.Second):
		t.Fatal("server request event was not received")
		return nil, nil, nil
	}
}

func readClientMessage(t *testing.T, transport *memoryTransport) <-chan map[string]json.RawMessage {
	t.Helper()
	result := make(chan map[string]json.RawMessage, 1)
	go func() {
		message, err := transport.readClientMessage()
		if err != nil {
			t.Errorf("read client response: %v", err)
		}
		result <- message
	}()
	return result
}

func closeTestClient(t *testing.T, client *Client, transport *memoryTransport) {
	t.Helper()
	transport.finish(nil)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := client.Close(ctx); err != nil {
		t.Errorf("Close() error = %v", err)
	}
}
