package cli

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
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

// A report names the cluster's namespaces, workloads and models, and its owner may keep the file to themselves.
// Renaming a new file over it must not open it to everyone: the replacement has the permissions the file had.
func TestWriteToKeepsTheFilesPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no permission bits to keep")
	}
	path := filepath.Join(t.TempDir(), "report.json")
	if err := os.WriteFile(path, []byte("old report\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeTo(path, io.Discard, func(w io.Writer) error { _, err := io.WriteString(w, "new report\n"); return err }); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != "new report\n" {
		t.Errorf("file = %q", got)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Errorf("a report kept at 0600 is %v after it was replaced", info.Mode().Perm())
	}
	// A report written for the first time is to be read, as before.
	fresh := filepath.Join(t.TempDir(), "report.json")
	if err := writeTo(fresh, io.Discard, func(w io.Writer) error { _, err := io.WriteString(w, "report\n"); return err }); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(fresh); info.Mode().Perm() != 0o644 {
		t.Errorf("a new report is %v", info.Mode().Perm())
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

// A report published under a fixed name through a link, latest.json to the day's file, is written where the link
// points. The new report was renamed over the link itself: the target kept the old report for whoever reads it, and
// the link was gone.
func TestWriteToFollowsALink(t *testing.T) {
	report := func(w io.Writer) error { _, err := io.WriteString(w, "new report\n"); return err }
	for name, there := range map[string]bool{"a target that exists": true, "a target not written yet": false} {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "shared", "data"), 0o755); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(dir, "shared", "data", "report.json")
		if there {
			if err := os.WriteFile(target, []byte("old report\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		// Two links, relative to where they stand, the first in a directory that is a link itself.
		link := filepath.Join(dir, "pub", "latest.json")
		for from, to := range map[string]string{filepath.Join(dir, "pub"): filepath.Join("shared", "data"), filepath.Join(dir, "shared", "data", "latest.json"): filepath.Join("..", "current.json"),
			filepath.Join(dir, "shared", "current.json"): filepath.Join("data", "report.json")} {
			if err := os.Symlink(to, from); err != nil {
				t.Skip("no symbolic links here:", err)
			}
		}
		if err := writeTo(link, io.Discard, report); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got, _ := os.ReadFile(target); string(got) != "new report\n" {
			t.Errorf("%s: the target reads %q", name, got)
		}
		if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Errorf("%s: the link was replaced by a file: %v %v", name, info, err)
		}
		if info, err := os.Stat(target); there && (err != nil || info.Mode().Perm() != 0o600) && runtime.GOOS != "windows" {
			t.Errorf("%s: the target's permissions are %v", name, info.Mode().Perm())
		}
	}
	// A link that leads back to itself leads nowhere.
	loop := filepath.Join(t.TempDir(), "loop")
	if err := os.Symlink("loop", loop); err != nil {
		t.Fatal(err)
	}
	if err := writeTo(loop, io.Discard, report); err == nil {
		t.Error("a link to itself was written through")
	}
}

// /dev/stdout is standard output wherever that goes. Sent to a file by the shell, it reads as a regular file, so the
// report was to be renamed over /dev/stdout: refused by the system, or done, for root in a container.
func TestWriteToDevStdoutIsStandardOutput(t *testing.T) {
	if _, err := os.Stat("/dev/stdout"); err != nil {
		t.Skip("no /dev/stdout here")
	}
	f, err := os.Create(filepath.Join(t.TempDir(), "redirected"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	io.WriteString(f, "before\n")
	if err := writeTo("/dev/stdout", f, func(w io.Writer) error { _, err := io.WriteString(w, "report\n"); return err }); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(f.Name()); string(got) != "before\nreport\n" {
		t.Errorf("standard output has %q", got)
	}
}

// A report that cannot be written is an error about the file asked for, not about the temporary one beside it.
func TestWriteToErrorsNameThePathGiven(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nodir", "report.json")
	err := writeTo(path, io.Discard, func(io.Writer) error { return nil })
	if err == nil || err.Error() != "open "+path+": no such file or directory" && runtime.GOOS != "windows" {
		t.Errorf("err = %v", err)
	}
	if err == nil || !errors.Is(err, os.ErrNotExist) || strings.Contains(err.Error(), ".report.json.") {
		t.Errorf("err = %v", err)
	}
}
