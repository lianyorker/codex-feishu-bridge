package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCreateArchiveUsesReleaseModesAndKeepsUnicodeNames(t *testing.T) {
	source := t.TempDir()
	files := map[string]string{
		"codex-feishu-gateway": "gateway",
		"codex-feishu-worker":  "worker",
		"install-linux.sh":     "#!/bin/sh\n",
		"install-macos.sh":     "#!/bin/sh\n",
		"config.example.json":  "{}\n",
		"使用教程.md":              "docs\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(source, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	output := filepath.Join(t.TempDir(), "release.tar.gz")
	if err := createArchive(source, output, "package"); err != nil {
		t.Fatalf("createArchive() error = %v", err)
	}

	file, err := os.Open(output)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	gzipReader, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer gzipReader.Close()
	reader := tar.NewReader(gzipReader)
	seen := make(map[string]int64)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		seen[header.Name] = header.Mode
	}
	for _, name := range []string{"codex-feishu-gateway", "codex-feishu-worker", "install-linux.sh", "install-macos.sh"} {
		if got := seen["package/"+name]; got != 0o755 {
			t.Errorf("%s mode = %#o, want 0755", name, got)
		}
	}
	for _, name := range []string{"config.example.json", "使用教程.md"} {
		if got := seen["package/"+name]; got != 0o644 {
			t.Errorf("%s mode = %#o, want 0644", name, got)
		}
	}
}

func TestCreateZipArchiveKeepsTopLevelDirectoryAndFiles(t *testing.T) {
	source := t.TempDir()
	for name, content := range map[string]string{
		"codex-feishu-gateway.exe": "gateway",
		"install-windows.ps1":      "installer",
		"使用教程.md":                  "docs",
	} {
		if err := os.WriteFile(filepath.Join(source, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	output := filepath.Join(t.TempDir(), "release.zip")
	if err := createArchive(source, output, "package"); err != nil {
		t.Fatalf("createArchive() ZIP error = %v", err)
	}
	reader, err := zip.OpenReader(output)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	seen := make(map[string]bool)
	for _, file := range reader.File {
		seen[file.Name] = true
	}
	for _, name := range []string{"package/", "package/codex-feishu-gateway.exe", "package/install-windows.ps1", "package/使用教程.md"} {
		if !seen[name] {
			t.Errorf("ZIP archive is missing %q", name)
		}
	}
}

func TestDetectBinaryTarget(t *testing.T) {
	tests := []struct {
		name     string
		data     []byte
		wantOS   string
		wantArch string
	}{
		{name: "windows amd64", data: peFixture(0x8664), wantOS: "windows", wantArch: "amd64"},
		{name: "linux amd64", data: elfFixture(0x3e), wantOS: "linux", wantArch: "amd64"},
		{name: "linux arm64", data: elfFixture(0xb7), wantOS: "linux", wantArch: "arm64"},
		{name: "darwin amd64", data: machoFixture(0x01000007), wantOS: "darwin", wantArch: "amd64"},
		{name: "darwin arm64", data: machoFixture(0x0100000c), wantOS: "darwin", wantArch: "arm64"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			filePath := filepath.Join(t.TempDir(), "binary")
			if err := os.WriteFile(filePath, test.data, 0o600); err != nil {
				t.Fatal(err)
			}
			gotOS, gotArch, err := detectBinaryTarget(filePath)
			if err != nil {
				t.Fatal(err)
			}
			if gotOS != test.wantOS || gotArch != test.wantArch {
				t.Fatalf("detectBinaryTarget() = %s/%s, want %s/%s", gotOS, gotArch, test.wantOS, test.wantArch)
			}
			if err := assertBinaryTarget(filePath, test.wantOS, test.wantArch); err != nil {
				t.Fatalf("assertBinaryTarget() error = %v", err)
			}
			if err := assertBinaryTarget(filePath, test.wantOS, "wrong"); err == nil {
				t.Fatal("assertBinaryTarget() accepted the wrong architecture")
			}
		})
	}
}

func TestDetectBinaryTargetRejectsInvalidFiles(t *testing.T) {
	for _, data := range [][]byte{nil, []byte("not a binary"), []byte("MZ")} {
		filePath := filepath.Join(t.TempDir(), "binary")
		if err := os.WriteFile(filePath, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := detectBinaryTarget(filePath); err == nil {
			t.Fatalf("detectBinaryTarget() accepted %q", data)
		}
	}
}

func TestDetectBinaryTargetRejectsInvalidTargetHeaders(t *testing.T) {
	invalidPESignature := peFixture(0x8664)
	copy(invalidPESignature[0x40:0x44], "PX\x00\x00")
	outOfBoundsPE := peFixture(0x8664)
	binary.LittleEndian.PutUint32(outOfBoundsPE[0x3c:0x40], 0x1000)
	non64BitELF := elfFixture(0x3e)
	non64BitELF[4] = 1
	bigEndianELF := elfFixture(0x3e)
	bigEndianELF[5] = 2

	tests := []struct {
		name      string
		data      []byte
		wantError string
	}{
		{name: "PE invalid signature", data: invalidPESignature, wantError: "invalid PE signature"},
		{name: "PE out-of-bounds e_lfanew", data: outOfBoundsPE, wantError: "read PE header"},
		{name: "PE unknown machine", data: peFixture(0x1234), wantError: "unsupported machine 0x1234"},
		{name: "ELF not 64-bit", data: non64BitELF, wantError: "64-bit little-endian"},
		{name: "ELF not little-endian", data: bigEndianELF, wantError: "64-bit little-endian"},
		{name: "ELF unknown machine", data: elfFixture(0x1234), wantError: "unsupported machine 0x1234"},
		{name: "Mach-O unknown CPU", data: machoFixture(0x12345678), wantError: "unsupported Mach-O CPU 0x12345678"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			filePath := filepath.Join(t.TempDir(), "binary")
			if err := os.WriteFile(filePath, test.data, 0o600); err != nil {
				t.Fatal(err)
			}
			_, _, err := detectBinaryTarget(filePath)
			if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("detectBinaryTarget() error = %v, want containing %q", err, test.wantError)
			}
		})
	}
}

func TestAssertBinaryTargetRejectsMissingTargetAndWrongOS(t *testing.T) {
	filePath := filepath.Join(t.TempDir(), "binary")
	if err := os.WriteFile(filePath, peFixture(0x8664), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name         string
		expectedOS   string
		expectedArch string
		wantError    string
	}{
		{name: "missing goos", expectedArch: "amd64", wantError: "goos and goarch are required"},
		{name: "missing goarch", expectedOS: "windows", wantError: "goos and goarch are required"},
		{name: "wrong OS", expectedOS: "linux", expectedArch: "amd64", wantError: "binary target is windows/amd64, expected linux/amd64"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := assertBinaryTarget(filePath, test.expectedOS, test.expectedArch)
			if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("assertBinaryTarget() error = %v, want containing %q", err, test.wantError)
			}
		})
	}
}

func peFixture(machine uint16) []byte {
	data := make([]byte, 0x80)
	copy(data, "MZ")
	binary.LittleEndian.PutUint32(data[0x3c:0x40], 0x40)
	copy(data[0x40:0x44], "PE\x00\x00")
	binary.LittleEndian.PutUint16(data[0x44:0x46], machine)
	return data
}

func elfFixture(machine uint16) []byte {
	data := make([]byte, 20)
	copy(data, "\x7fELF")
	data[4] = 2
	data[5] = 1
	binary.LittleEndian.PutUint16(data[18:20], machine)
	return data
}

func machoFixture(machine uint32) []byte {
	data := make([]byte, 8)
	copy(data, "\xcf\xfa\xed\xfe")
	binary.LittleEndian.PutUint32(data[4:8], machine)
	return data
}
