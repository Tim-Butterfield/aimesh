package app

import (
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/config/adapterlocations"
	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/localstate"
)

// An ACP instance under a shipped adapter's name fails every app load and names the repair command. An
// app built for removing that entry loads without it, the removal succeeds even though shipped profiles
// use the shipped adapter, and the next ordinary load is clean.
func TestNew_ACPRemovalRepairsAShippedNameEntry(t *testing.T) {
	home := t.TempDir()
	t.Setenv(localstate.HomeEnvVar, home)
	t.Chdir(t.TempDir())
	up := adapterlocations.FilePath(filepath.Join(home, localstate.HomeDirName))
	if err := adapterlocations.Write(up, adapterlocations.Locations{ACPAdapters: map[string]adapterlocations.ACPInstance{
		"claude-code": {Path: "/opt/bin/other-acp"},
		"acp-mine":    {Path: "/opt/bin/mine"},
	}}); err != nil {
		t.Fatal(err)
	}

	_, err := New(Options{})
	if err == nil || !strings.Contains(err.Error(), "aimesh review setup --acp remove --name claude-code") {
		t.Fatalf("New = %v; want a refusal naming the repair command", err)
	}
	if fault.CodeOf(err) != fault.Config {
		t.Errorf("the refusal is a configuration fault, got code %d", fault.CodeOf(err))
	}
	if _, err := New(Options{ACPRemoval: "acp-mine"}); err == nil {
		t.Error("removing a different entry must not exempt the clash")
	}

	a, err := New(Options{ACPRemoval: "claude-code"})
	if err != nil {
		t.Fatalf("New for the removal: %v", err)
	}
	if p := a.Cfg.Adapters["claude-code"].Path; p == "/opt/bin/other-acp" {
		t.Error("the entry being removed was loaded over the shipped adapter")
	}
	res, err := a.SetupManager(io.Discard).RemoveACPAdapter("claude-code")
	if err != nil || !res.Removed {
		t.Fatalf("RemoveACPAdapter = %+v, %v; want it removed", res, err)
	}

	b, err := New(Options{})
	if err != nil {
		t.Fatalf("the load after the removal: %v", err)
	}
	if _, ok := b.Cfg.Adapters["acp-mine"]; !ok {
		t.Error("the other ACP instance must survive the removal")
	}
}
