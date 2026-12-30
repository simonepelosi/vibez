package assets

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

type failingTempFile struct {
	*os.File
	chmodErr error
	writeErr error
	closeErr error
	closed   bool
}

func (f *failingTempFile) Chmod(mode os.FileMode) error {
	if f.chmodErr != nil {
		return f.chmodErr
	}
	return f.File.Chmod(mode)
}

func (f *failingTempFile) Write(p []byte) (int, error) {
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	return f.File.Write(p)
}

func (f *failingTempFile) Close() error {
	f.closed = true
	err := f.File.Close()
	if f.closeErr != nil {
		return f.closeErr
	}
	return err
}

func TestWriteAtomicFile_SuccessAndOverwrite(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "asset.svg")

	first := []byte("<svg>v1</svg>")
	if err := writeAtomicFile(dst, first, 0o600); err != nil {
		t.Fatalf("writeAtomicFile initial: %v", err)
	}
	got, err := os.ReadFile(dst) //nolint:gosec // test fixture path
	if err != nil {
		t.Fatalf("ReadFile initial: %v", err)
	}
	if !bytes.Equal(got, first) {
		t.Fatalf("got %q, want %q", got, first)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(dst)
		if err != nil {
			t.Fatalf("Stat initial: %v", err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("perm = %o, want 0600", info.Mode().Perm())
		}
	}

	second := []byte("<svg>v2</svg>")
	if err := writeAtomicFile(dst, second, 0o644); err != nil {
		t.Fatalf("writeAtomicFile overwrite: %v", err)
	}
	got, err = os.ReadFile(dst) //nolint:gosec // test fixture path
	if err != nil {
		t.Fatalf("ReadFile overwrite: %v", err)
	}
	if !bytes.Equal(got, second) {
		t.Fatalf("got %q, want %q", got, second)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "asset.svg" {
		t.Fatalf("unexpected directory entries after atomic write: %v", entries)
	}
}

func TestWriteAtomicFile_ReplacesSymlinkSafely(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(dir, "victim.txt")
	if err := os.WriteFile(outside, []byte("untouched"), 0o600); err != nil {
		t.Fatalf("WriteFile outside: %v", err)
	}

	dst := filepath.Join(dir, "target.svg")
	if err := os.Symlink(outside, dst); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if err := writeAtomicFile(dst, []byte("replacement"), 0o600); err != nil {
		t.Fatalf("writeAtomicFile: %v", err)
	}
	gotOutside, err := os.ReadFile(outside) //nolint:gosec // test fixture path
	if err != nil || string(gotOutside) != "untouched" {
		t.Fatalf("outside file changed: %q (err=%v)", gotOutside, err)
	}
	info, err := os.Lstat(dst)
	if err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("dst should be a regular file, mode=%v err=%v", info.Mode(), err)
	}
}

func TestWriteAtomicFile_CreateTempError(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "does-not-exist", "file.svg")
	if err := writeAtomicFile(dst, []byte("data"), 0o600); err == nil {
		t.Fatal("expected error when target directory does not exist")
	}
}

func TestWriteAtomicFile_TempFileOperationErrors(t *testing.T) {
	sentinel := errors.New("injected failure")

	cases := []struct {
		name     string
		chmodErr error
		writeErr error
		closeErr error
	}{
		{name: "chmod", chmodErr: sentinel},
		{name: "write", writeErr: sentinel},
		{name: "close", closeErr: sentinel},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			dst := filepath.Join(dir, "file.svg")
			var stub *failingTempFile

			origCreate := createTempFile
			t.Cleanup(func() { createTempFile = origCreate })
			createTempFile = func(d, pattern string) (atomicTempFile, error) {
				f, err := os.CreateTemp(d, pattern)
				if err != nil {
					return nil, err
				}
				stub = &failingTempFile{
					File:     f,
					chmodErr: tc.chmodErr,
					writeErr: tc.writeErr,
					closeErr: tc.closeErr,
				}
				return stub, nil
			}

			err := writeAtomicFile(dst, []byte("payload"), 0o600)
			if !errors.Is(err, sentinel) {
				t.Fatalf("writeAtomicFile() error = %v, want %v", err, sentinel)
			}
			if stub == nil || !stub.closed {
				t.Fatal("expected temp file to be closed on failure")
			}
			if _, statErr := os.Stat(stub.Name()); !os.IsNotExist(statErr) {
				t.Fatalf("temp file %q was not cleaned up (stat err = %v)", stub.Name(), statErr)
			}
		})
	}
}

func TestWriteAtomicFile_RenameError(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "existing-dir")
	if err := os.MkdirAll(dst, 0o750); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dst, "keep"), []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile child: %v", err)
	}

	if err := writeAtomicFile(dst, []byte("data"), 0o600); err == nil {
		t.Fatal("expected error renaming temp file over existing directory")
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "existing-dir" {
		t.Fatalf("temp file not cleaned up after rename failure: %v", entries)
	}
}
