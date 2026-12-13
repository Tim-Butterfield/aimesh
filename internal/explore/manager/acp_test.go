package manager

import (
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/config/adapterlocations"
)

// An add with no name never overwrites an instance already saved under the derived key.
func TestSaveACP_AnUnnamedAddTakesAFreeName(t *testing.T) {
	m := newTestManager(t, fakeRoster())
	bin := fakeBinary(t, "agent")
	if err := adapterlocations.Update(m.sharedPath, func(loc *adapterlocations.Locations) {
		loc.ACPAdapters["acp-agent"] = adapterlocations.ACPInstance{Title: "Kept", Path: "/elsewhere/agent"}
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SaveACP("", "", bin, nil); err != nil {
		t.Fatal(err)
	}
	loc, err := adapterlocations.Load(m.sharedPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := loc.ACPAdapters["acp-agent"]; got.Title != "Kept" || got.Path != "/elsewhere/agent" {
		t.Errorf("the existing instance was overwritten: %+v", got)
	}
	if got, ok := loc.ACPAdapters["acp-agent-2"]; !ok || got.Path != bin {
		t.Errorf("acp-agent-2 = %+v (present %v), want the new instance", got, ok)
	}
}

// Two managers (as two processes would) adding the same binary at once with no name each get their
// own instance: the name is picked inside the locked update, not from an earlier read.
func TestSaveACP_ConcurrentUnnamedAddsTakeDistinctNames(t *testing.T) {
	_, cwd := testEnv(t)
	bin := fakeBinary(t, "agent")
	var managers []*Manager
	for range 2 {
		m, err := New(cwd, fakeRoster())
		if err != nil {
			t.Fatal(err)
		}
		managers = append(managers, m)
	}
	var wg sync.WaitGroup
	for _, m := range managers {
		wg.Go(func() {
			if _, err := m.SaveACP("", "", bin, nil); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	loc, err := adapterlocations.Load(managers[0].sharedPath)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for n := range loc.ACPAdapters {
		names = append(names, n)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"acp-agent", "acp-agent-2"}) {
		t.Errorf("saved instances %v, want acp-agent and acp-agent-2", names)
	}
}

// A re-save whose handshake fails keeps what the earlier save captured for the same binary, is never
// reported as validated, and, with no title given, keeps the saved title.
func TestSaveACP_FailedHandshakeKeepsTheSavedInstance(t *testing.T) {
	m := newTestManager(t, fakeRoster())
	bin := fakeBinary(t, "agent") // exits at once: the handshake fails
	if err := adapterlocations.Update(m.sharedPath, func(loc *adapterlocations.Locations) {
		loc.ACPAdapters["acp-agent"] = adapterlocations.ACPInstance{
			Title: "Old", Path: bin, Args: []string{"acp", "--stdio"}, Model: "captured-model",
		}
	}); err != nil {
		t.Fatal(err)
	}
	msgs, err := m.SaveACP("acp-agent", "New title", bin, nil)
	if err != nil {
		t.Fatal(err)
	}
	loc, err := adapterlocations.Load(m.sharedPath)
	if err != nil {
		t.Fatal(err)
	}
	got := loc.ACPAdapters["acp-agent"]
	if got.Model != "captured-model" || !slices.Equal(got.Args, []string{"acp", "--stdio"}) || got.Title != "New title" {
		t.Errorf("saved %+v, want the new title with the captured model and args kept", got)
	}
	joined := strings.Join(msgs, "\n")
	if !strings.Contains(joined, "captured-model is kept") {
		t.Errorf("the warning does not say the model was kept: %v", msgs)
	}
	if strings.Contains(joined, "validated") {
		t.Errorf("a failed handshake is reported as validated: %v", msgs)
	}

	// Re-saving with no title keeps the title the instance has, not the probe's suggestion.
	if _, err := m.SaveACP("acp-agent", "", bin, nil); err != nil {
		t.Fatal(err)
	}
	loc, _ = adapterlocations.Load(m.sharedPath)
	if got := loc.ACPAdapters["acp-agent"].Title; got != "New title" {
		t.Errorf("title = %q, want the saved %q kept", got, "New title")
	}

	// A different binary is a different agent: its old model is not carried over.
	if _, err := m.SaveACP("acp-agent", "", fakeBinary(t, "other-agent"), nil); err != nil {
		t.Fatal(err)
	}
	loc, _ = adapterlocations.Load(m.sharedPath)
	if mdl := loc.ACPAdapters["acp-agent"].Model; mdl != "" {
		t.Errorf("a new binary kept the old binary's model %q", mdl)
	}
}
