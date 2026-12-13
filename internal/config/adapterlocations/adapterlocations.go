// Package adapterlocations reads and writes the shared adapter configuration, `adapters.yaml`, in the
// user and project `.aimesh` directories, written atomically via internal/config. It holds:
//
//   - `adapters.<name>.path`, a machine-local binary path override for a built-in adapter recipe;
//   - `acpAdapters.<name>`, user-defined ACP adapter instances (title, binary path, and the arguments
//     that start the CLI's ACP server), driven by modelcall/acpagent.
package adapterlocations

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/Tim-Butterfield/aimesh/internal/adapterinfo"
	"github.com/Tim-Butterfield/aimesh/internal/config"
	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/localstate"
)

const (
	// SchemaVersion is the adapters.yaml schema version.
	SchemaVersion = 1
	// FileName is the location file's name under a `.aimesh` home directory.
	FileName = "adapters.yaml"
)

// Entry is one adapter's configured location. Path is presence-aware: nil inherits a lower layer, and a
// non-nil value, including the empty string (use PATH), overrides it.
type Entry struct {
	Path *string `yaml:"path,omitempty"`
}

// ACPInstance is one user-defined ACP adapter: a Title, the binary Path (empty looks up the instance
// name on PATH), the Args that start the CLI's ACP server over stdio (such as ["--acp"] or ["acp"]),
// and the Model the session reported when validated, used as the instance's default model. Unlike
// Entry it has no presence-aware clear.
type ACPInstance struct {
	Title string   `yaml:"title,omitempty"`
	Path  string   `yaml:"path,omitempty"`
	Args  []string `yaml:"args,omitempty"`
	Model string   `yaml:"model,omitempty"`
}

// Locations is the typed adapter-location file: path overrides for code-owned recipes plus user-defined
// ACP adapter instances.
type Locations struct {
	SchemaVersion int                    `yaml:"schemaVersion"`
	Adapters      map[string]Entry       `yaml:"adapters"`
	ACPAdapters   map[string]ACPInstance `yaml:"acpAdapters,omitempty"`
}

// FilePath returns the adapters.yaml path under a given `.aimesh` home directory.
func FilePath(aimeshHome string) string { return filepath.Join(aimeshHome, FileName) }

// UserHomeBase returns the base directory containing the user-scope `.aimesh/`, delegating to
// localstate, which owns the AIMESH_HOME override.
func UserHomeBase() (string, error) { return localstate.UserHomeBase() }

// UserLocationsPath is the user-scope adapters.yaml path: <UserHomeBase>/.aimesh/adapters.yaml.
func UserLocationsPath() (string, error) {
	base, err := UserHomeBase()
	if err != nil {
		return "", err
	}
	return FilePath(filepath.Join(base, localstate.HomeDirName)), nil
}

// ProjectLocationsPath is the project-scope adapters.yaml path: under the VCS root found by walking up
// from cwd (localstate.FindRoot), or, outside a repository, under cwd's own `.aimesh` when `aimesh init`
// created it in folder mode. ok is false when neither applies.
func ProjectLocationsPath(cwd string) (string, bool) {
	if root, ok := localstate.FindRoot(cwd); ok {
		return FilePath(filepath.Join(root, localstate.HomeDirName)), true
	}
	if home, ok := localstate.ProjectHomeFor(cwd); ok {
		return FilePath(home), true
	}
	return "", false
}

// ResolvePaths loads the effective adapter binary-path overrides: the user layer overlaid by the project
// layer. A missing file is an absent layer; a malformed file is an error. The result is the name→path map
// passed to shell.Registry and acpagent.Registry.
func ResolvePaths(cwd string) (map[string]string, error) {
	var layers []Locations
	if up, err := UserLocationsPath(); err == nil {
		u, err := Load(up)
		if err != nil {
			return nil, err
		}
		layers = append(layers, u)
	}
	if pp, ok := ProjectLocationsPath(cwd); ok {
		p, err := Load(pp)
		if err != nil {
			return nil, err
		}
		layers = append(layers, p) // project overlays user
	}
	return Paths(layers...), nil
}

// Load reads a locations file. A missing file yields an empty result without error; a malformed file or
// an unsupported schemaVersion is rejected.
func Load(path string) (Locations, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return Locations{SchemaVersion: SchemaVersion, Adapters: map[string]Entry{}, ACPAdapters: map[string]ACPInstance{}}, nil
		}
		return Locations{}, err
	}
	var loc Locations
	if err := yaml.Unmarshal(b, &loc); err != nil {
		return Locations{}, fmt.Errorf("%s: %w", path, err)
	}
	if loc.SchemaVersion != 0 && loc.SchemaVersion != SchemaVersion {
		return Locations{}, fmt.Errorf("%s: unsupported schemaVersion %d (want %d)", path, loc.SchemaVersion, SchemaVersion)
	}
	if loc.Adapters == nil {
		loc.Adapters = map[string]Entry{}
	}
	if loc.ACPAdapters == nil {
		loc.ACPAdapters = map[string]ACPInstance{}
	}
	return loc, nil
}

// The lock that serializes Update is a sibling file created exclusively. A lock older than
// staleLockAge belongs to a writer that died, since an Update holds it only for one load and write.
const (
	lockSuffix   = ".lock"
	staleLockAge = 30 * time.Second
	lockWait     = 10 * time.Second
	lockPoll     = 5 * time.Millisecond
)

// Update is a transactional read-modify-write of a locations file: it loads (missing is empty), applies
// mutate, and writes atomically, holding an interprocess lock (a sibling `.lock` file created
// exclusively) across all three, so writers that share the file do not overwrite each other's edits.
// A writer that edits the file without Update is not serialized.
func Update(path string, mutate func(*Locations)) error {
	unlock, err := lockFile(path)
	if err != nil {
		return err
	}
	defer unlock()
	loc, err := Load(path)
	if err != nil {
		return err
	}
	mutate(&loc)
	return Write(path, loc)
}

// lockID identifies one lock file: its identity and the random token its holder wrote into it. The
// token tells two locks apart where a filesystem reuses a removed file's inode number.
type lockID struct {
	fi    os.FileInfo
	token string
}

// readLock returns the id of the lock file at p. The identity comes from the open file, not the path:
// on Windows a FileInfo from a path resolves its file ID later, by that path, so it stops matching
// once the lock is renamed aside.
func readLock(p string) (lockID, error) {
	f, err := os.Open(p)
	if err != nil {
		return lockID{}, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return lockID{}, err
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return lockID{}, err
	}
	return lockID{fi: fi, token: string(b)}, nil
}

// sameLock reports whether the file at p is the lock id names.
func sameLock(p string, id lockID) bool {
	got, err := readLock(p)
	return err == nil && os.SameFile(got.fi, id.fi) && got.token == id.token
}

// lockFile takes the lock for path, waiting up to lockWait for another holder, and returns its
// release. A lock older than staleLockAge is broken (breakStaleLock) and taken over. The release
// removes the lock only while it is still the one this call created, so a holder that outlived
// staleLockAge never removes its successor's lock.
func lockFile(path string) (func(), error) {
	lock := path + lockSuffix
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(lockWait)
	for {
		f, err := os.OpenFile(lock, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			mine, werr := ownLock(f)
			if werr != nil {
				_ = os.Remove(lock)
				return nil, fmt.Errorf("%s: take the update lock: %w", path, werr)
			}
			return func() {
				if sameLock(lock, mine) {
					_ = os.Remove(lock)
				}
			}, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, fmt.Errorf("%s: take the update lock: %w", path, err)
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("%s: another writer holds %s; if no aimesh process is running, remove that file", path, lock)
		}
		// The age check stats the path and opens nothing: Windows refuses to remove a file another
		// process has open, so a waiter holding the lock open would keep its holder from releasing it.
		if fi, serr := os.Stat(lock); serr == nil && time.Since(fi.ModTime()) > staleLockAge {
			if id, rerr := readLock(lock); rerr == nil {
				breakStaleLock(lock, id)
			}
			continue
		}
		time.Sleep(lockPoll)
	}
}

// ownLock writes a random token into a newly created lock file, closes it, and returns its id.
func ownLock(f *os.File) (lockID, error) {
	var rnd [16]byte
	_, err := rand.Read(rnd[:])
	token := hex.EncodeToString(rnd[:])
	if err == nil {
		_, err = f.WriteString(token)
	}
	var fi os.FileInfo
	if err == nil {
		fi, err = f.Stat()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return lockID{fi: fi, token: token}, err
}

// breakStaleLock removes lock only if it is still the lock judged stale. The lock is first renamed
// aside, which only one contender can do to a given file; a contender that moved a different lock
// (a waiter broke the stale one first and has taken the lock since) links it back, so that holder
// keeps its lock.
func breakStaleLock(lock string, stale lockID) {
	aside := fmt.Sprintf("%s.stale-%d-%d", lock, os.Getpid(), time.Now().UnixNano())
	if os.Rename(lock, aside) != nil {
		return // gone already, or taken aside by another contender
	}
	if !sameLock(aside, stale) {
		_ = os.Link(aside, lock)
	}
	_ = os.Remove(aside)
}

// Write serializes locations to path atomically, stamping the current schemaVersion.
func Write(path string, loc Locations) error {
	loc.SchemaVersion = SchemaVersion
	if loc.Adapters == nil {
		loc.Adapters = map[string]Entry{}
	}
	b, err := yaml.Marshal(loc)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return config.WriteFileAtomic(path, b)
}

// Paths flattens layered locations (lowest precedence first) into a name→path map: a later non-nil Path
// overrides and a nil Path inherits. A final empty Path means use PATH and is omitted.
func Paths(layers ...Locations) map[string]string {
	merged := map[string]string{} // final resolved override
	present := map[string]bool{}  // whether any layer set an explicit override (incl. clear)
	for _, loc := range layers {
		for name, e := range loc.Adapters {
			if e.Path != nil {
				merged[name] = *e.Path
				present[name] = true
			}
		}
	}
	out := map[string]string{}
	for name := range present {
		if p := merged[name]; p != "" {
			out[name] = p
		}
	}
	return out
}

// ACPInstances flattens layered locations (lowest precedence first) into the effective ACP adapter
// instances by name; a later layer's entry replaces an earlier one.
func ACPInstances(layers ...Locations) map[string]ACPInstance {
	out := map[string]ACPInstance{}
	for _, loc := range layers {
		maps.Copy(out, loc.ACPAdapters)
	}
	return out
}

// ResolveACPInstances loads the effective ACP adapter instances: the user layer overlaid by the project
// layer. A missing file is an absent layer; a malformed file, or an instance with a reserved name
// (CheckACPNames), is an error.
func ResolveACPInstances(cwd string) (map[string]ACPInstance, error) {
	return resolveACPInstances(cwd, "")
}

// ResolveACPInstancesForRemoval is ResolveACPInstances for a command that removes the ACP instance
// named removing: an entry under that name that uses a reserved name is neither refused nor loaded,
// so the removal can repair the file. Every other reserved-name entry is still refused.
func ResolveACPInstancesForRemoval(cwd, removing string) (map[string]ACPInstance, error) {
	return resolveACPInstances(cwd, removing)
}

func resolveACPInstances(cwd, removing string) (map[string]ACPInstance, error) {
	var layers []Locations
	if up, err := UserLocationsPath(); err == nil {
		u, err := Load(up)
		if err != nil {
			return nil, err
		}
		if err := CheckACPNamesForRemoval(up, &u, removing); err != nil {
			return nil, err
		}
		layers = append(layers, u)
	}
	if pp, ok := ProjectLocationsPath(cwd); ok {
		p, err := Load(pp)
		if err != nil {
			return nil, err
		}
		if err := CheckACPNamesForRemoval(pp, &p, removing); err != nil {
			return nil, err
		}
		layers = append(layers, p)
	}
	return ACPInstances(layers...), nil
}

// FakeAdapter is the name of aimesh's internal test adapter, which no ACP instance may take.
const FakeAdapter = "fake"

// ReservedACPName reports whether an ACP instance may not use name, and why: it is the name of an
// adapter modelcall ships or of the internal test adapter. An instance under such a name would replace
// that adapter, and its identity evidence, for every profile, roster and panel that names it.
func ReservedACPName(name string) (reason string, reserved bool) {
	switch {
	case adapterinfo.IsShipped(name):
		return fmt.Sprintf("the shipped adapter %q", name), true
	case name == FakeAdapter:
		return fmt.Sprintf("the internal test adapter %q", name), true
	}
	return "", false
}

// CheckACPNames refuses a loaded locations file holding an ACP instance under a reserved name
// (ReservedACPName). The error names the file, every clashing entry and the adapter each clashes with,
// and how to remove the entry. Load does not apply it, so a write through Update can still remove one.
func CheckACPNames(path string, loc Locations) error {
	return CheckACPNamesForRemoval(path, &loc, "")
}

// CheckACPNamesForRemoval is CheckACPNames for a command that removes the instance named removing: a
// reserved-name entry under that name is not refused and is deleted from loc, so it is never loaded.
// An empty removing exempts nothing.
func CheckACPNamesForRemoval(path string, loc *Locations, removing string) error {
	var clashes, names []string
	for _, name := range slices.Sorted(maps.Keys(loc.ACPAdapters)) {
		reason, reserved := ReservedACPName(name)
		if !reserved {
			continue
		}
		if removing != "" && name == removing {
			delete(loc.ACPAdapters, name)
			continue
		}
		clashes = append(clashes, fmt.Sprintf("acpAdapters.%s clashes with %s", name, reason))
		names = append(names, name)
	}
	if len(clashes) == 0 {
		return nil
	}
	return fault.New(fault.Config, fmt.Sprintf("%s: %s; rename or remove the entry by editing the file, or remove it with %s",
		path, strings.Join(clashes, "; "), removalHint(path, names[0])))
}

// removalHint names the setup commands that remove the ACP instance name from the file at path. Both
// apps write the user file; only review writes the project file, with --scope project.
func removalHint(path, name string) string {
	if up, err := UserLocationsPath(); err == nil && filepath.Clean(up) == filepath.Clean(path) {
		return fmt.Sprintf("`aimesh review setup --acp remove --name %s` or `aimesh explore setup --acp remove --name %s`", name, name)
	}
	return fmt.Sprintf("`aimesh review setup --acp remove --scope project --name %s`", name)
}
