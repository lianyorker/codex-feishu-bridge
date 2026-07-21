package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

func main() {
	source := flag.String("source", "", "directory to archive")
	output := flag.String("output", "", "output .tar.gz path")
	root := flag.String("root", "", "archive root directory")
	inspectBinary := flag.String("inspect-binary", "", "binary whose target should be verified")
	expectedOS := flag.String("goos", "", "expected binary operating system")
	expectedArch := flag.String("goarch", "", "expected binary architecture")
	flag.Parse()
	var err error
	if *inspectBinary != "" {
		err = assertBinaryTarget(*inspectBinary, *expectedOS, *expectedArch)
	} else {
		err = createArchive(*source, *output, *root)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func assertBinaryTarget(filePath, expectedOS, expectedArch string) error {
	if expectedOS == "" || expectedArch == "" {
		return errors.New("goos and goarch are required with inspect-binary")
	}
	actualOS, actualArch, err := detectBinaryTarget(filePath)
	if err != nil {
		return fmt.Errorf("inspect binary target: %w", err)
	}
	if actualOS != expectedOS || actualArch != expectedArch {
		return fmt.Errorf("binary target is %s/%s, expected %s/%s", actualOS, actualArch, expectedOS, expectedArch)
	}
	return nil
}

func detectBinaryTarget(filePath string) (string, string, error) {
	file, err := os.Open(filePath)
	if err != nil {
		return "", "", err
	}
	defer file.Close()

	header := make([]byte, 64)
	n, err := file.Read(header)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", "", err
	}
	header = header[:n]

	if len(header) >= 2 && string(header[:2]) == "MZ" {
		if len(header) < 64 {
			return "", "", errors.New("truncated PE header")
		}
		peOffset := int64(binary.LittleEndian.Uint32(header[0x3c:0x40]))
		peHeader := make([]byte, 6)
		if _, err := file.ReadAt(peHeader, peOffset); err != nil {
			return "", "", fmt.Errorf("read PE header: %w", err)
		}
		if string(peHeader[:4]) != "PE\x00\x00" {
			return "", "", errors.New("invalid PE signature")
		}
		arch, err := architectureForMachine(binary.LittleEndian.Uint16(peHeader[4:6]), 0x8664, 0xaa64)
		return "windows", arch, err
	}

	if len(header) >= 20 && string(header[:4]) == "\x7fELF" {
		if header[4] != 2 || header[5] != 1 {
			return "", "", errors.New("release ELF must be 64-bit little-endian")
		}
		arch, err := architectureForMachine(binary.LittleEndian.Uint16(header[18:20]), 0x3e, 0xb7)
		return "linux", arch, err
	}

	if len(header) >= 8 && string(header[:4]) == "\xcf\xfa\xed\xfe" {
		machine := binary.LittleEndian.Uint32(header[4:8])
		var arch string
		switch machine {
		case 0x01000007:
			arch = "amd64"
		case 0x0100000c:
			arch = "arm64"
		default:
			return "", "", fmt.Errorf("unsupported Mach-O CPU %#x", machine)
		}
		return "darwin", arch, nil
	}

	return "", "", errors.New("unsupported binary format")
}

func architectureForMachine(machine, amd64, arm64 uint16) (string, error) {
	switch machine {
	case amd64:
		return "amd64", nil
	case arm64:
		return "arm64", nil
	default:
		return "", fmt.Errorf("unsupported machine %#x", machine)
	}
}

func createArchive(source, output, root string) (resultErr error) {
	if strings.TrimSpace(source) == "" || strings.TrimSpace(output) == "" {
		return errors.New("source and output are required")
	}
	if root == "" || path.Base(root) != root || root == "." || root == ".." {
		return errors.New("root must be one safe path segment")
	}
	source, err := filepath.Abs(source)
	if err != nil {
		return fmt.Errorf("resolve source: %w", err)
	}
	info, err := os.Stat(source)
	if err != nil {
		return fmt.Errorf("stat source: %w", err)
	}
	if !info.IsDir() {
		return errors.New("source must be a directory")
	}
	output, err = filepath.Abs(output)
	if err != nil {
		return fmt.Errorf("resolve output: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(output), 0o755); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}
	if strings.HasSuffix(strings.ToLower(output), ".zip") {
		return createZipArchive(source, output, root)
	}
	if !strings.HasSuffix(strings.ToLower(output), ".tar.gz") {
		return errors.New("output must end with .zip or .tar.gz")
	}

	temp, err := os.CreateTemp(filepath.Dir(output), filepath.Base(output)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temporary archive: %w", err)
	}
	tempPath := temp.Name()
	defer func() {
		if resultErr != nil {
			_ = os.Remove(tempPath)
		}
	}()

	gzipWriter := gzip.NewWriter(temp)
	tarWriter := tar.NewWriter(gzipWriter)
	closeArchive := func() error {
		return errors.Join(tarWriter.Close(), gzipWriter.Close(), temp.Close())
	}

	walkErr := filepath.WalkDir(source, func(current string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		entryInfo, err := entry.Info()
		if err != nil {
			return err
		}
		if !entryInfo.IsDir() && !entryInfo.Mode().IsRegular() {
			return fmt.Errorf("unsupported release entry %s", current)
		}
		relative, err := filepath.Rel(source, current)
		if err != nil {
			return err
		}
		name := root
		if relative != "." {
			name = path.Join(root, filepath.ToSlash(relative))
		}
		header, err := tar.FileInfoHeader(entryInfo, "")
		if err != nil {
			return err
		}
		header.Name = name
		header.Uid = 0
		header.Gid = 0
		header.Uname = "root"
		header.Gname = "root"
		if entryInfo.IsDir() {
			header.Name += "/"
			header.Mode = 0o755
		} else {
			header.Mode = int64(releaseFileMode(entry.Name()))
		}
		if err := tarWriter.WriteHeader(header); err != nil {
			return err
		}
		if entryInfo.IsDir() {
			return nil
		}
		file, err := openReleaseFile(current)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(tarWriter, file)
		closeErr := file.Close()
		return errors.Join(copyErr, closeErr)
	})
	if walkErr != nil {
		_ = closeArchive()
		return fmt.Errorf("build archive: %w", walkErr)
	}
	if err := closeArchive(); err != nil {
		return fmt.Errorf("close archive: %w", err)
	}
	if err := os.Rename(tempPath, output); err != nil {
		return fmt.Errorf("publish archive: %w", err)
	}
	return nil
}

func createZipArchive(source, output, root string) (resultErr error) {
	temp, err := os.CreateTemp(filepath.Dir(output), filepath.Base(output)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temporary ZIP: %w", err)
	}
	tempPath := temp.Name()
	defer func() {
		if resultErr != nil {
			_ = temp.Close()
			_ = os.Remove(tempPath)
		}
	}()

	writer := zip.NewWriter(temp)
	walkErr := filepath.WalkDir(source, func(current string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		entryInfo, err := entry.Info()
		if err != nil {
			return err
		}
		if !entryInfo.IsDir() && !entryInfo.Mode().IsRegular() {
			return fmt.Errorf("unsupported release entry %s", current)
		}
		relative, err := filepath.Rel(source, current)
		if err != nil {
			return err
		}
		name := root
		if relative != "." {
			name = path.Join(root, filepath.ToSlash(relative))
		}
		header, err := zip.FileInfoHeader(entryInfo)
		if err != nil {
			return err
		}
		header.Name = name
		if entryInfo.IsDir() {
			header.Name += "/"
			header.SetMode(0o755 | fs.ModeDir)
		} else {
			header.Method = zip.Deflate
			header.SetMode(releaseFileMode(entry.Name()))
		}
		archiveFile, err := writer.CreateHeader(header)
		if err != nil {
			return err
		}
		if entryInfo.IsDir() {
			return nil
		}
		file, err := openReleaseFile(current)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(archiveFile, file)
		closeErr := file.Close()
		return errors.Join(copyErr, closeErr)
	})
	if walkErr != nil {
		_ = writer.Close()
		_ = temp.Close()
		return fmt.Errorf("build ZIP archive: %w", walkErr)
	}
	if err := errors.Join(writer.Close(), temp.Close()); err != nil {
		return fmt.Errorf("close ZIP archive: %w", err)
	}
	if err := os.Rename(tempPath, output); err != nil {
		return fmt.Errorf("publish ZIP archive: %w", err)
	}
	return nil
}

func openReleaseFile(filePath string) (*os.File, error) {
	var lastErr error
	for attempt := 1; attempt <= 40; attempt++ {
		file, err := os.Open(filePath)
		if err == nil {
			return file, nil
		}
		lastErr = err
		time.Sleep(time.Duration(attempt) * 25 * time.Millisecond)
	}
	return nil, fmt.Errorf("open release file after retries: %w", lastErr)
}

func releaseFileMode(name string) fs.FileMode {
	if name == "codex-feishu-gateway" || name == "codex-feishu-worker" || strings.HasSuffix(name, ".sh") {
		return 0o755
	}
	return 0o644
}
