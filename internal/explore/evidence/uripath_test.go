package evidence

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// A destination the write denylist allows is exported even when its name begins with `env`: the
// temporary file beside it must not form a `.env*` name.
func TestExport_EnvPrefixedDestinationIsAllowed(t *testing.T) {
	dir := capturedRun(t, shortlistTask())
	dest := filepath.Join(t.TempDir(), "envelopes.db")
	if _, err := Export(dir, dest, Options{}); err != nil {
		t.Fatalf("export to %s: %v", dest, err)
	}
}

// A destination whose name holds `#`, `?` or `%` is exported to exactly that file: the SQLite URI is
// escaped, so the path is not cut at a query or fragment and nothing is written beside it.
func TestExport_URISpecialCharactersInDestination(t *testing.T) {
	dir := capturedRun(t, shortlistTask())
	for _, name := range []string{"out#1.db", "out?x=1.db", "out%41.db"} {
		t.Run(name, func(t *testing.T) {
			if runtime.GOOS == "windows" && strings.ContainsAny(name, `?`) {
				t.Skip("Windows file names cannot contain ?")
			}
			destDir := t.TempDir()
			dest := filepath.Join(destDir, name)
			if _, err := Export(dir, dest, Options{}); err != nil {
				t.Fatalf("export: %v", err)
			}
			fi, err := os.Stat(dest)
			if err != nil || fi.Size() == 0 {
				t.Fatalf("the database was not written to %s: %v", name, err)
			}
			entries, err := os.ReadDir(destDir)
			if err != nil {
				t.Fatalf("read dir: %v", err)
			}
			if len(entries) != 1 {
				var names []string
				for _, e := range entries {
					names = append(names, e.Name())
				}
				t.Fatalf("export left files beside the destination: %v", names)
			}
		})
	}
}
