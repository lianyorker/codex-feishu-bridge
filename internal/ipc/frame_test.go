package ipc

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"
)

func TestFrameRoundTripAndLimit(t *testing.T) {
	var buffer bytes.Buffer
	want := map[string]any{"kind": "test", "value": "ok"}
	if err := writeFrame(&buffer, want); err != nil {
		t.Fatal(err)
	}
	payload, err := readFrame(&buffer)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(payload); got != `{"kind":"test","value":"ok"}` {
		t.Fatalf("frame payload = %s", got)
	}

	var oversized bytes.Buffer
	var header [4]byte
	binary.BigEndian.PutUint32(header[:], MaxFrameSize+1)
	oversized.Write(header[:])
	if _, err := readFrame(&oversized); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("oversized frame error = %v", err)
	}
	if err := writeFrame(&bytes.Buffer{}, string(bytes.Repeat([]byte{'x'}, MaxFrameSize))); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("oversized write error = %v", err)
	}
}
