package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	privateDirectoryMarker     = ".codex-feishu-bridge-owned"
	privateDirectoryMarkerText = "codex-feishu-bridge private directory v1\n"
	maxLegacyStateSize         = 64 << 20
)

func prepareBridgePrivateDirectories(dataDir, codexHome string) error {
	if strings.TrimSpace(codexHome) != "" && samePath(dataDir, codexHome) {
		return errors.New("data_dir and codex.home must be separate directories")
	}
	if err := ensureBridgePrivateDirectory(dataDir, "data_dir"); err != nil {
		return err
	}
	if err := claimBridgePrivateDirectory(dataDir, "data_dir", legacyBridgeDataDirectory); err != nil {
		return err
	}
	if strings.TrimSpace(codexHome) == "" {
		return nil
	}
	if err := ensureBridgePrivateDirectory(codexHome, "codex.home"); err != nil {
		return err
	}
	codexInsideData, err := strictPathChild(dataDir, codexHome)
	if err != nil {
		return fmt.Errorf("compare data_dir and codex.home: %w", err)
	}
	allowExistingCodexHome := func(string, []os.DirEntry) (bool, error) {
		return codexInsideData, nil
	}
	if err := claimBridgePrivateDirectory(codexHome, "codex.home", allowExistingCodexHome); err != nil {
		return err
	}
	return nil
}

func ensureBridgePrivateDirectory(path, name string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(path, 0o700); err != nil {
			return fmt.Errorf("create %s: %w", name, err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect %s: %w", name, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%s must be a directory and not a symbolic link", name)
	}
	return nil
}

func claimBridgePrivateDirectory(path, name string, allowExisting func(string, []os.DirEntry) (bool, error)) error {
	entries, err := os.ReadDir(path)
	if err != nil {
		return fmt.Errorf("inspect %s ownership: %w", name, err)
	}
	markerPath := filepath.Join(path, privateDirectoryMarker)
	for _, entry := range entries {
		if entry.Name() == privateDirectoryMarker {
			if err := validatePrivateDirectoryMarker(markerPath); err != nil {
				return fmt.Errorf("validate %s ownership marker: %w", name, err)
			}
			return nil
		}
	}
	if len(entries) != 0 {
		allowed, err := allowExisting(path, entries)
		if err != nil {
			return fmt.Errorf("inspect legacy %s: %w", name, err)
		}
		if !allowed {
			return fmt.Errorf("%s %q is non-empty and has no %s marker", name, path, privateDirectoryMarker)
		}
	}
	file, err := os.OpenFile(markerPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create %s ownership marker: %w", name, err)
	}
	_, writeErr := io.WriteString(file, privateDirectoryMarkerText)
	closeErr := file.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		_ = os.Remove(markerPath)
		return fmt.Errorf("write %s ownership marker: %w", name, err)
	}
	return nil
}

func validatePrivateDirectoryMarker(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() != int64(len(privateDirectoryMarkerText)) {
		return errors.New("marker must be a regular file with the expected size")
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if string(contents) != privateDirectoryMarkerText {
		return errors.New("marker content is invalid")
	}
	return nil
}

func legacyBridgeDataDirectory(path string, entries []os.DirEntry) (bool, error) {
	allowedNames := map[string]bool{
		"state.json": true,
		"state.lock": true,
		"tmp-images": true,
		"codex-home": true,
	}
	hasState := false
	for _, entry := range entries {
		if !allowedNames[entry.Name()] {
			return false, nil
		}
		if entry.Name() == "state.json" {
			hasState = true
		}
	}
	if !hasState {
		return false, nil
	}
	statePath := filepath.Join(path, "state.json")
	info, err := os.Lstat(statePath)
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxLegacyStateSize {
		return false, nil
	}
	file, err := os.Open(statePath)
	if err != nil {
		return false, err
	}
	defer file.Close()
	var state struct {
		Version int `json:"version"`
	}
	decoder := json.NewDecoder(io.LimitReader(file, maxLegacyStateSize+1))
	if err := decoder.Decode(&state); err != nil || state.Version < 1 || state.Version > 5 {
		return false, nil
	}
	return true, nil
}

func strictPathChild(parent, child string) (bool, error) {
	parent, err := filepath.Abs(parent)
	if err != nil {
		return false, err
	}
	child, err = filepath.Abs(child)
	if err != nil {
		return false, err
	}
	relative, err := filepath.Rel(parent, child)
	if err != nil {
		return false, err
	}
	return relative != "." && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)), nil
}
