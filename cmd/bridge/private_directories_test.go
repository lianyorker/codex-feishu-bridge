package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPrepareBridgePrivateDirectoriesClaimsFreshDirectories(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "bridge-data")
	codexHome := filepath.Join(dataDir, "codex-home")
	if err := prepareBridgePrivateDirectories(dataDir, codexHome); err != nil {
		t.Fatal(err)
	}
	assertPrivateDirectoryMarker(t, dataDir)
	assertPrivateDirectoryMarker(t, codexHome)
}

func TestPrepareBridgePrivateDirectoriesSkipsHostCodexHome(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "bridge-data")
	hostCodexHome := filepath.Join(root, "host-codex-home")
	if err := os.Mkdir(hostCodexHome, 0o700); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(hostCodexHome, "auth.json")
	if err := os.WriteFile(sentinel, []byte("host"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := prepareBridgePrivateDirectories(dataDir, ""); err != nil {
		t.Fatal(err)
	}
	assertPrivateDirectoryMarker(t, dataDir)
	if contents, err := os.ReadFile(sentinel); err != nil || string(contents) != "host" {
		t.Fatalf("host Codex sentinel changed: contents=%q error=%v", contents, err)
	}
	if _, err := os.Stat(filepath.Join(hostCodexHome, privateDirectoryMarker)); !os.IsNotExist(err) {
		t.Fatalf("host Codex home received a marker: %v", err)
	}
}

func TestPrepareBridgePrivateDirectoriesRejectsUnownedNonEmptyDataDir(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "host-tree")
	if err := os.Mkdir(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(dataDir, "sentinel.txt")
	if err := os.WriteFile(sentinel, []byte("host"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := prepareBridgePrivateDirectories(dataDir, filepath.Join(root, "codex-home"))
	if err == nil || !strings.Contains(err.Error(), "non-empty") {
		t.Fatalf("prepareBridgePrivateDirectories() error = %v", err)
	}
	if contents, readErr := os.ReadFile(sentinel); readErr != nil || string(contents) != "host" {
		t.Fatalf("host sentinel changed: contents=%q error=%v", contents, readErr)
	}
	if _, statErr := os.Stat(filepath.Join(dataDir, privateDirectoryMarker)); !os.IsNotExist(statErr) {
		t.Fatalf("unowned data directory received a marker: %v", statErr)
	}
}

func TestPrepareBridgePrivateDirectoriesRejectsUnownedNonEmptyCodexHome(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "bridge-data")
	codexHome := filepath.Join(root, "host-codex-home")
	if err := os.Mkdir(codexHome, 0o700); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(codexHome, "auth.json")
	if err := os.WriteFile(sentinel, []byte("host"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := prepareBridgePrivateDirectories(dataDir, codexHome)
	if err == nil || !strings.Contains(err.Error(), "non-empty") {
		t.Fatalf("prepareBridgePrivateDirectories() error = %v", err)
	}
	if contents, readErr := os.ReadFile(sentinel); readErr != nil || string(contents) != "host" {
		t.Fatalf("host Codex sentinel changed: contents=%q error=%v", contents, readErr)
	}
}

func TestPrepareBridgePrivateDirectoriesMigratesRecognizedLegacyData(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "bridge-data")
	codexHome := filepath.Join(dataDir, "codex-home")
	if err := os.MkdirAll(codexHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "state.json"), []byte(`{"version":2,"sessions":{},"tasks":{},"events":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexHome, "auth.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := prepareBridgePrivateDirectories(dataDir, codexHome); err != nil {
		t.Fatal(err)
	}
	assertPrivateDirectoryMarker(t, dataDir)
	assertPrivateDirectoryMarker(t, codexHome)
}

func TestPrepareBridgePrivateDirectoriesRecognizesCurrentState(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "bridge-data")
	codexHome := filepath.Join(dataDir, "codex-home")
	if err := os.MkdirAll(codexHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "state.json"), []byte(`{"version":5,"sessions":{},"tasks":{},"events":[],"thread_controls":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexHome, "auth.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := prepareBridgePrivateDirectories(dataDir, codexHome); err != nil {
		t.Fatal(err)
	}
	assertPrivateDirectoryMarker(t, dataDir)
	assertPrivateDirectoryMarker(t, codexHome)
}

func TestPrepareBridgePrivateDirectoriesRejectsInvalidMarker(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "bridge-data")
	if err := os.Mkdir(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, privateDirectoryMarker), []byte("invalid"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := prepareBridgePrivateDirectories(dataDir, filepath.Join(root, "codex-home"))
	if err == nil || !strings.Contains(err.Error(), "marker") {
		t.Fatalf("prepareBridgePrivateDirectories() error = %v", err)
	}
}

func assertPrivateDirectoryMarker(t *testing.T, path string) {
	t.Helper()
	contents, err := os.ReadFile(filepath.Join(path, privateDirectoryMarker))
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != privateDirectoryMarkerText {
		t.Fatalf("marker contents = %q", contents)
	}
}
