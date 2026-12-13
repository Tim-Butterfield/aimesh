package config

import (
	"path/filepath"
	"sync"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/config/adapterlocations"
)

// AddACPInstance picks a free name inside its atomic update: an existing name is never overwritten,
// and concurrent adds of one base each get their own name.
func TestAddACPInstance_NeverReusesAName(t *testing.T) {
	path := filepath.Join(t.TempDir(), "adapters.yaml")
	if err := SetACPInstance(path, "acp-agent", ACPInstance{Title: "first", Path: "/bin/a"}); err != nil {
		t.Fatal(err)
	}
	const n = 6
	names := make([]string, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			name, err := AddACPInstance(path, "acp-agent", ACPInstance{Path: "/bin/a"})
			if err != nil {
				t.Error(err)
			}
			names[i] = name
		}()
	}
	wg.Wait()
	seen := map[string]bool{"acp-agent": true}
	for _, name := range names {
		if seen[name] {
			t.Errorf("name %q was given twice: %v", name, names)
		}
		seen[name] = true
	}
	loc, err := adapterlocations.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(loc.ACPAdapters) != n+1 {
		t.Errorf("saved instances = %v, want %d", loc.ACPAdapters, n+1)
	}
}
