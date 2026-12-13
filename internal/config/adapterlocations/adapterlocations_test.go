package adapterlocations

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Tim-Butterfield/aimesh/internal/adapterinfo"
	"github.com/Tim-Butterfield/aimesh/internal/localstate"
)

func TestLoad_MissingIsEmpty(t *testing.T) {
	loc, err := Load(filepath.Join(t.TempDir(), "nope.yaml"))
	if err != nil {
		t.Fatalf("missing file must be absent, not an error: %v", err)
	}
	if len(loc.Adapters) != 0 {
		t.Errorf("missing file should yield no adapters, got %v", loc.Adapters)
	}
}

func TestWriteLoad_RoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "adapters.yaml")
	in := Locations{Adapters: map[string]Entry{
		"claude-code": {Path: new("/opt/claude")},
		"codex-cli":   {Path: new("")}, // explicit clear
	}}
	if err := Write(p, in); err != nil {
		t.Fatalf("write: %v", err)
	}
	loc, err := Load(p)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if loc.SchemaVersion != SchemaVersion {
		t.Errorf("schemaVersion = %d", loc.SchemaVersion)
	}
	if loc.Adapters["claude-code"].Path == nil || *loc.Adapters["claude-code"].Path != "/opt/claude" {
		t.Errorf("claude path not round-tripped: %+v", loc.Adapters["claude-code"])
	}
	// explicit clear round-trips as a non-nil empty string (distinguishable from omission)
	if e := loc.Adapters["codex-cli"]; e.Path == nil || *e.Path != "" {
		t.Errorf("explicit clear must round-trip as non-nil empty, got %+v", e)
	}
}

func TestLoad_RejectsBadSchemaVersion(t *testing.T) {
	p := filepath.Join(t.TempDir(), "adapters.yaml")
	_ = os.WriteFile(p, []byte("schemaVersion: 99\nadapters: {}\n"), 0o644)
	if _, err := Load(p); err == nil {
		t.Error("an unsupported schemaVersion must be rejected")
	}
}

func TestUpdate_TransactionalPreserves(t *testing.T) {
	p := filepath.Join(t.TempDir(), "adapters.yaml")
	// Update on a missing file starts from empty and creates it.
	if err := Update(p, func(l *Locations) { l.Adapters["a"] = Entry{Path: new("/a")} }); err != nil {
		t.Fatalf("update 1: %v", err)
	}
	// A second, unrelated update must preserve the first (real read-modify-write, not clobber).
	if err := Update(p, func(l *Locations) { l.ACPAdapters["x"] = ACPInstance{Path: "/x", Args: []string{"--acp"}} }); err != nil {
		t.Fatalf("update 2: %v", err)
	}
	loc, err := Load(p)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if loc.Adapters["a"].Path == nil || *loc.Adapters["a"].Path != "/a" {
		t.Errorf("first update's path was lost: %+v", loc.Adapters["a"])
	}
	if loc.ACPAdapters["x"].Path != "/x" || len(loc.ACPAdapters["x"].Args) != 1 {
		t.Errorf("second update's instance was lost: %+v", loc.ACPAdapters["x"])
	}
}

// Concurrent writers each add their own entry, and every entry survives: no Update overwrites
// another's edit, and none fails for contention.
func TestUpdate_ConcurrentWritersLoseNoEdit(t *testing.T) {
	p := filepath.Join(t.TempDir(), "adapters.yaml")
	const writers, each = 8, 15
	var wg sync.WaitGroup
	errs := make(chan error, writers*each)
	for w := range writers {
		wg.Go(func() {
			for i := range each {
				name := fmt.Sprintf("w%d-%d", w, i)
				if err := Update(p, func(l *Locations) { l.Adapters[name] = Entry{Path: new("/" + name)} }); err != nil {
					errs <- err
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("update: %v", err)
	}
	loc, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(loc.Adapters) != writers*each {
		t.Errorf("%d of %d entries survived concurrent updates", len(loc.Adapters), writers*each)
	}
	if _, err := os.Stat(p + lockSuffix); !os.IsNotExist(err) {
		t.Errorf("the lock file was left behind (err %v)", err)
	}
}

// A lock left by a writer that died is taken over once it is stale, so the file is not locked for
// good.
func TestUpdate_TakesOverAStaleLock(t *testing.T) {
	p := filepath.Join(t.TempDir(), "adapters.yaml")
	lock := p + lockSuffix
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * staleLockAge)
	if err := os.Chtimes(lock, old, old); err != nil {
		t.Fatal(err)
	}
	if err := Update(p, func(l *Locations) { l.Adapters["a"] = Entry{Path: new("/a")} }); err != nil {
		t.Fatalf("update with a stale lock present: %v", err)
	}
}

// A contender that judged a lock stale must not remove a fresh lock that replaced it, and a holder
// that outlived its lock must not remove its successor's.
func TestLock_StaleBreakAndReleaseSpareAFreshHolder(t *testing.T) {
	p := filepath.Join(t.TempDir(), "adapters.yaml")
	lock := p + lockSuffix
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	idOf := func() lockID {
		t.Helper()
		fi, err := os.Stat(lock)
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(lock)
		if err != nil {
			t.Fatal(err)
		}
		return lockID{fi: fi, token: string(b)}
	}
	stale := idOf()

	// The stale lock is replaced by a fresh holder's before this contender acts on its judgement. It
	// is moved rather than removed, so the fresh lock cannot reuse its inode.
	if err := os.Rename(lock, filepath.Join(t.TempDir(), "old.lock")); err != nil {
		t.Fatal(err)
	}
	unlock, err := lockFile(p)
	if err != nil {
		t.Fatal(err)
	}
	fresh := idOf()
	breakStaleLock(lock, stale)
	if !sameLock(lock, fresh) {
		t.Fatal("breaking a stale lock removed the fresh holder's lock")
	}

	// The holder's lock is broken as stale and a successor takes the lock; the holder's release
	// leaves the successor's lock alone.
	breakStaleLock(lock, fresh)
	if _, err := os.Stat(lock); !os.IsNotExist(err) {
		t.Fatalf("the stale lock was not broken: %v", err)
	}
	unlockNext, err := lockFile(p)
	if err != nil {
		t.Fatal(err)
	}
	unlock()
	if _, err := os.Stat(lock); err != nil {
		t.Fatalf("a former holder's release removed its successor's lock: %v", err)
	}
	unlockNext()
	if _, err := os.Stat(lock); !os.IsNotExist(err) {
		t.Fatalf("the holder's release left its lock: %v", err)
	}
	entries, err := os.ReadDir(filepath.Dir(p))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".stale-") {
			t.Errorf("a set-aside lock %q was left behind", e.Name())
		}
	}
}

// A folder-initialized tree (no repository, `.aimesh` in the directory itself) has a project layer:
// its adapters.yaml is loaded, as doctor reports it.
func TestResolve_LoadsAFolderModeProjectLayer(t *testing.T) {
	t.Setenv(localstate.HomeEnvVar, t.TempDir())
	dir := t.TempDir()
	if _, ok := localstate.FindRoot(dir); ok {
		t.Skip("the temp directory is inside a repository")
	}
	if _, ok := ProjectLocationsPath(dir); ok {
		t.Fatal("a directory without .aimesh must have no project layer")
	}
	if _, err := localstate.Init(dir, localstate.InitFolder); err != nil {
		t.Fatal(err)
	}
	p, ok := ProjectLocationsPath(dir)
	if !ok || p != FilePath(filepath.Join(dir, localstate.HomeDirName)) {
		t.Fatalf("ProjectLocationsPath = %q, %v; want the folder's own .aimesh/adapters.yaml", p, ok)
	}
	if err := Update(p, func(l *Locations) {
		l.Adapters["claude-code"] = Entry{Path: new("/opt/claude")}
		l.ACPAdapters["agent"] = ACPInstance{Path: "/opt/agent"}
	}); err != nil {
		t.Fatal(err)
	}
	paths, err := ResolvePaths(dir)
	if err != nil || paths["claude-code"] != "/opt/claude" {
		t.Errorf("ResolvePaths = %v, %v; want the folder layer's override", paths, err)
	}
	inst, err := ResolveACPInstances(dir)
	if err != nil || inst["agent"].Path != "/opt/agent" {
		t.Errorf("ResolveACPInstances = %v, %v; want the folder layer's instance", inst, err)
	}
}

func TestACPInstances_RoundTripAndMerge(t *testing.T) {
	p := filepath.Join(t.TempDir(), "adapters.yaml")
	user := Locations{ACPAdapters: map[string]ACPInstance{
		"acp-claude": {Title: "ACP: Claude", Path: "/opt/claude", Args: []string{"--acp"}},
		"acp-gemini": {Title: "ACP: Gemini", Args: []string{"acp"}},
	}}
	if err := Write(p, user); err != nil {
		t.Fatalf("write: %v", err)
	}
	loc, err := Load(p)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if c := loc.ACPAdapters["acp-claude"]; c.Path != "/opt/claude" || c.Title != "ACP: Claude" || len(c.Args) != 1 || c.Args[0] != "--acp" {
		t.Errorf("acp-claude did not round-trip: %+v", c)
	}
	// A project layer's instance replaces a user one of the same name (wholesale).
	project := Locations{ACPAdapters: map[string]ACPInstance{
		"acp-claude": {Title: "ACP: Claude (project)", Path: "/proj/claude", Args: []string{"--acp", "--stdio"}},
	}}
	merged := ACPInstances(user, project) // user first (lower precedence)
	if c := merged["acp-claude"]; c.Path != "/proj/claude" || len(c.Args) != 2 {
		t.Errorf("project instance should override user: %+v", c)
	}
	if _, ok := merged["acp-gemini"]; !ok {
		t.Errorf("a user-only instance must survive the merge: %v", merged)
	}
}

func TestPaths_InheritanceAndClear(t *testing.T) {
	user := Locations{Adapters: map[string]Entry{
		"claude-code": {Path: new("/user/claude")},
		"codex-cli":   {Path: new("/user/codex")},
		"ollama":      {}, // nil path — no override
	}}
	project := Locations{Adapters: map[string]Entry{
		"claude-code": {Path: new("/proj/claude")}, // overrides user
		"codex-cli":   {Path: new("")},             // explicit clear — removes the override
	}}
	got := Paths(user, project) // user first (lower precedence), project second
	if got["claude-code"] != "/proj/claude" {
		t.Errorf("project should override user: %v", got)
	}
	if _, ok := got["codex-cli"]; ok {
		t.Errorf("an explicit clear must remove the override (fall back to PATH), got %v", got)
	}
	if _, ok := got["ollama"]; ok {
		t.Errorf("a nil path is no override, got %v", got)
	}
}

// Every shipped adapter name and `fake` are reserved; the check names each clashing entry and the
// adapter it clashes with, and leaves other entries alone.
func TestCheckACPNames_RefusesReservedNames(t *testing.T) {
	for _, name := range append(adapterinfo.Shipped(), FakeAdapter) {
		if _, reserved := ReservedACPName(name); !reserved {
			t.Errorf("%q is not reserved", name)
		}
	}
	if _, reserved := ReservedACPName("acp-my-agent"); reserved {
		t.Error("a user-chosen name is reserved")
	}

	shipped := adapterinfo.Shipped()[0]
	loc := Locations{ACPAdapters: map[string]ACPInstance{shipped: {}, FakeAdapter: {}, "acp-my-agent": {}}}
	err := CheckACPNames("/home/u/.aimesh/adapters.yaml", loc)
	if err == nil {
		t.Fatal("CheckACPNames accepted reserved names")
	}
	for _, want := range []string{"/home/u/.aimesh/adapters.yaml", "acpAdapters." + shipped + " clashes with the shipped adapter \"" + shipped + "\"", "acpAdapters.fake clashes with the internal test adapter"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "acp-my-agent") {
		t.Errorf("error %q names an entry that does not clash", err)
	}
	if err := CheckACPNames("p", Locations{ACPAdapters: map[string]ACPInstance{"acp-my-agent": {}}}); err != nil {
		t.Errorf("CheckACPNames refused a non-clashing file: %v", err)
	}
}

// The removal load exempts only the named reserved entry, and never loads it; the user-file refusal
// names both apps' removal commands.
func TestResolveACPInstancesForRemoval_ExemptsOnlyTheNamedEntry(t *testing.T) {
	home := t.TempDir()
	t.Setenv(localstate.HomeEnvVar, home)
	shipped := adapterinfo.Shipped()
	up, err := UserLocationsPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := Write(up, Locations{ACPAdapters: map[string]ACPInstance{shipped[0]: {}, "acp-mine": {Path: "/opt/mine"}}}); err != nil {
		t.Fatal(err)
	}
	_, err = ResolveACPInstances(t.TempDir())
	if err == nil {
		t.Fatal("a reserved-name entry must be refused")
	}
	for _, want := range []string{"aimesh review setup --acp remove --name " + shipped[0], "aimesh explore setup --acp remove --name " + shipped[0], "editing the file"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
	if _, err := ResolveACPInstancesForRemoval(t.TempDir(), "acp-mine"); err == nil {
		t.Error("removing another entry must not exempt the clash")
	}
	inst, err := ResolveACPInstancesForRemoval(t.TempDir(), shipped[0])
	if err != nil {
		t.Fatalf("the removal load: %v", err)
	}
	if _, ok := inst[shipped[0]]; ok || inst["acp-mine"].Path != "/opt/mine" {
		t.Errorf("the removal load must drop only the exempt entry: %v", inst)
	}

	// The exemption covers one name: a second reserved entry is still refused.
	if err := Write(up, Locations{ACPAdapters: map[string]ACPInstance{shipped[0]: {}, FakeAdapter: {}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveACPInstancesForRemoval(t.TempDir(), shipped[0]); err == nil || !strings.Contains(err.Error(), "acpAdapters.fake") {
		t.Errorf("a second reserved entry must still be refused: %v", err)
	}
}

// A reserved-name entry does not block a write through Update, so it can be removed.
func TestUpdate_RemovesAReservedNameEntry(t *testing.T) {
	shipped := adapterinfo.Shipped()[0]
	p := filepath.Join(t.TempDir(), "adapters.yaml")
	if err := Write(p, Locations{ACPAdapters: map[string]ACPInstance{shipped: {Path: "/opt/x"}}}); err != nil {
		t.Fatal(err)
	}
	if err := Update(p, func(l *Locations) { delete(l.ACPAdapters, shipped) }); err != nil {
		t.Fatalf("Update: %v", err)
	}
	loc, err := Load(p)
	if err != nil || CheckACPNames(p, loc) != nil {
		t.Errorf("after removal: %v, %v", err, CheckACPNames(p, loc))
	}
}
