//go:build unix

package cli

import (
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// A report names the cluster's namespaces, workloads and models. A new one was 0644 whatever the umask, so a job
// that runs under umask 077 to keep its files to itself opened its reports to everyone on the machine.
func TestWriteToFollowsTheUmask(t *testing.T) {
	for mask, want := range map[int]os.FileMode{0o077: 0o600, 0o027: 0o640, 0o022: 0o644, 0: 0o644} {
		path := filepath.Join(t.TempDir(), "report.json")
		old := syscall.Umask(mask)
		err := writeTo(path, io.Discard, func(w io.Writer) error { _, err := io.WriteString(w, "report\n"); return err })
		syscall.Umask(old)
		if err != nil {
			t.Fatal(err)
		}
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != want {
			t.Errorf("umask %03o: a new report is %v, want %v", mask, info.Mode().Perm(), want)
		}
	}
}
