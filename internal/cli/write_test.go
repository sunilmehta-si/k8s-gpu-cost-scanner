package cli

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteToReplacesTheFileWhole(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gpucost.prom")
	if err := os.WriteFile(path, []byte("old report\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// While the new report is being written, the old one is still what a reader sees.
	err := writeTo(path, io.Discard, func(w io.Writer) error {
		io.WriteString(w, "new rep")
		if got, _ := os.ReadFile(path); string(got) != "old report\n" {
			t.Errorf("mid-write the file reads %q", got)
		}
		_, err := io.WriteString(w, "ort\n")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != "new report\n" {
		t.Errorf("file = %q", got)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o644 {
		t.Errorf("mode = %v", info.Mode().Perm())
	}

	// A write that fails leaves the report that was there, and nothing beside it.
	boom := errors.New("boom")
	if err := writeTo(path, io.Discard, func(w io.Writer) error { io.WriteString(w, "half"); return boom }); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "new report\n" {
		t.Errorf("after a failed write the file = %q", got)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("left behind: %v", entries)
	}
}

func TestWriteToStdoutAndDevices(t *testing.T) {
	var b strings.Builder
	if err := writeTo("", &b, func(w io.Writer) error { _, err := io.WriteString(w, "report"); return err }); err != nil || b.String() != "report" {
		t.Errorf("stdout: %q, %v", b.String(), err)
	}
	// A device is written in place, not renamed over.
	if err := writeTo(os.DevNull, io.Discard, func(w io.Writer) error { _, err := io.WriteString(w, "report"); return err }); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(os.DevNull); err != nil || info.Mode().IsRegular() {
		t.Errorf("%s was replaced by a file: %v %v", os.DevNull, info, err)
	}
	if err := writeTo(filepath.Join(t.TempDir(), "no", "such", "dir", "r.txt"), io.Discard, func(io.Writer) error { return nil }); err == nil {
		t.Error("a missing directory is no error")
	}
}
