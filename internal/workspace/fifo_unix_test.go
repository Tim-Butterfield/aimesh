//go:build unix

package workspace

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A FIFO is refused before it is opened, so a read of one returns at once instead of blocking for a
// writer that never comes. The deadline below only bounds a failing run; a passing one returns
// immediately.
func TestReadUnder_RefusesAFIFOWithoutBlocking(t *testing.T) {
	root := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(root, "pipe"), 0o644); err != nil {
		t.Skipf("mkfifo unsupported: %v", err)
	}
	type result struct{ err error }
	for name, read := range map[string]func() error{
		"ReadUnder": func() error { _, err := ReadUnder(root, "pipe", 0); return err },
		"StatUnder": func() error { _, err := StatUnder(root, "pipe"); return err },
	} {
		done := make(chan result, 1)
		go func() { done <- result{read()} }()
		select {
		case r := <-done:
			if ReasonOf(r.err) != ReasonNotRegular {
				t.Errorf("%s of a FIFO: err %v, want %q", name, r.err, ReasonNotRegular)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s of a FIFO blocked", name)
		}
	}
}

// A FIFO in the workspace is withheld from the copy and recorded as a caveat.
func TestCopy_RecordsAWithheldFIFO(t *testing.T) {
	live := t.TempDir()
	writeFile(t, filepath.Join(live, "main.go"), "package main\n")
	if err := syscall.Mkfifo(filepath.Join(live, "pipe"), 0o644); err != nil {
		t.Skipf("mkfifo unsupported: %v", err)
	}
	ws := New(t.TempDir())
	h, err := ws.Copy(live, true, "fifo")
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Cleanup(h)
	if !hasCaveat(h.Caveats, "pipe", ReasonNotRegular) {
		t.Errorf("caveats = %+v, want pipe / %s", h.Caveats, ReasonNotRegular)
	}
}
