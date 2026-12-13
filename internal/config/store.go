package config

// store.go holds domain-free configuration I/O: atomic writes, YAML and JSON handling, strict decoding,
// and validation before load and write. The caller supplies the schema check as ValidateBytes.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"gopkg.in/yaml.v3"
)

// ValidateBytes is the injected schema check: given a file path (for format/extension) and its
// candidate bytes, it returns nil if the bytes satisfy the caller's strict schema, else a fault.
// The store accepts this as a parameter so it never learns the typed schema; a caller supplies a
// validator backed by its own typed decode.
type ValidateBytes func(path string, b []byte) error

// IsYAML reports whether path should be parsed/serialized as YAML (vs JSON), by extension.
func IsYAML(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".yaml", ".yml":
		return true
	}
	return false
}

// YAMLToJSON converts YAML bytes to JSON bytes (YAML is a superset of JSON, so a single set of
// `json:` tags can stay a caller's schema source of truth for typed decoding).
func YAMLToJSON(b []byte) ([]byte, error) {
	var v any
	if err := yaml.Unmarshal(b, &v); err != nil {
		return nil, err
	}
	return json.Marshal(v)
}

// DecodeStrict strict-decodes JSON bytes into dst, rejecting unknown struct fields and any content
// after the first JSON value. dst is any so the store stays schema-agnostic; callers pass a pointer
// to their own typed config value.
func DecodeStrict(b []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("unexpected content after the configuration value")
	}
	return nil
}

// LoadRawMap reads a config file into a generic key→value map AFTER the injected validator accepts
// it, so a caller can inspect which keys are explicitly present (vs defaults). Returns the
// validator's error if the file does not satisfy the schema (so a caller never reads a malformed
// source).
func LoadRawMap(path string, validate ValidateBytes) (map[string]any, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fault.Wrap(fault.Config, fmt.Sprintf("read config %q", path), err)
	}
	if verr := validate(path, b); verr != nil {
		return nil, verr
	}
	root := map[string]any{}
	if uerr := yaml.Unmarshal(b, &root); uerr != nil {
		return nil, fault.Wrap(fault.Config, fmt.Sprintf("parse config %q", path), uerr)
	}
	return root, nil
}

// ApplyPatchToFile is the single config-mutation write path: it validates the existing config at
// path (if present) with the injected validator, applies the patch to the decoded map (creating
// nested maps, preserving unrelated fields, erroring rather than overwriting a malformed shape),
// ensures `schemaVersion`, and writes the result only after the injected validator re-accepts the
// serialized bytes. It creates the file/dir if absent and never writes secrets. An existing file
// that fails validation is refused and left byte-for-byte unchanged.
func ApplyPatchToFile(path string, patch Patch, validate ValidateBytes) error {
	root := map[string]any{}
	if b, err := os.ReadFile(path); err != nil {
		// Only a missing file starts from an empty config; an unreadable one is never replaced.
		if !errors.Is(err, fs.ErrNotExist) {
			return fault.Wrap(fault.Config, fmt.Sprintf("read existing config %q", path), err)
		}
	} else {
		// Refuse to touch a config that doesn't already validate — surface the schema error
		// rather than silently preserving an unknown/bad key.
		if verr := validate(path, b); verr != nil {
			return verr
		}
		if uerr := yaml.Unmarshal(b, &root); uerr != nil {
			return fault.Wrap(fault.Config, fmt.Sprintf("parse existing config %q", path), uerr)
		}
		if root == nil {
			root = map[string]any{}
		}
	}
	if err := patch.Apply(root); err != nil {
		return err
	}
	out, err := serializeValidated(path, root, validate)
	if err != nil {
		return err
	}
	return WriteFileAtomic(path, out)
}

// CreateFromPatch creates the config file at path holding only the patch's values (plus
// `schemaVersion`), and refuses when a file already exists there, including one another writer
// created after the caller last looked: nothing is ever replaced. The result must satisfy the
// injected validator. A refusal for an existing file wraps fs.ErrExist.
func CreateFromPatch(path string, patch Patch, validate ValidateBytes) error {
	root := map[string]any{}
	if err := patch.Apply(root); err != nil {
		return err
	}
	out, err := serializeValidated(path, root, validate)
	if err != nil {
		return err
	}
	return CreateFileExclusive(path, out)
}

// serializeValidated ensures `schemaVersion`, serializes root in the target file's format (YAML for
// .yaml/.yml, JSON otherwise, so the validator's parser matches), and returns the bytes only when the
// validator accepts them.
func serializeValidated(path string, root map[string]any, validate ValidateBytes) ([]byte, error) {
	if _, ok := root["schemaVersion"]; !ok {
		root["schemaVersion"] = 1
	}
	var out []byte
	var err error
	if IsYAML(path) {
		out, err = yaml.Marshal(root)
	} else {
		out, err = json.MarshalIndent(root, "", "  ")
		out = append(out, '\n') // match the JSON writer's trailing newline for a .json target
	}
	if err != nil {
		return nil, fault.Wrap(fault.Internal, "marshal config", err)
	}
	// The written result must itself satisfy the validator.
	if verr := validate(path, out); verr != nil {
		return nil, fault.Wrap(fault.Config, "refusing to write a config that would not reload", verr)
	}
	return out, nil
}

// CreateFileExclusive writes b to path only if path does not exist, and never replaces a file another
// writer created meanwhile. The content is written and synced to a temp file in the same directory and
// published with a hard link, which fails when the target exists, so the file appears complete or not
// at all. On a filesystem without hard links it falls back to an exclusive create. A refusal for an
// existing file wraps fs.ErrExist.
func CreateFileExclusive(path string, b []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fault.Wrap(fault.Config, "create config dir", err)
	}
	exists := func(err error) error {
		return fault.Wrap(fault.Config, fmt.Sprintf("config %q already exists; it was left unchanged", path), err).
			WithReason("config_exists")
	}
	tmp, err := os.CreateTemp(dir, ".aimesh-config-*.tmp")
	if err != nil {
		return fault.Wrap(fault.Config, "create temp config", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, werr := tmp.Write(b); werr != nil {
		tmp.Close()
		return fault.Wrap(fault.Config, "write temp config", werr)
	}
	if serr := tmp.Sync(); serr != nil {
		tmp.Close()
		return fault.Wrap(fault.Config, "sync temp config", serr)
	}
	if cherr := tmp.Chmod(0o644); cherr != nil {
		tmp.Close()
		return fault.Wrap(fault.Config, "chmod temp config", cherr)
	}
	if cerr := tmp.Close(); cerr != nil {
		return fault.Wrap(fault.Config, "close temp config", cerr)
	}
	lerr := os.Link(tmpName, path)
	if lerr == nil {
		return nil
	}
	if errors.Is(lerr, fs.ErrExist) {
		return exists(lerr)
	}
	// No hard links here: an exclusive create still never replaces an existing file.
	f, oerr := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if oerr != nil {
		if errors.Is(oerr, fs.ErrExist) {
			return exists(oerr)
		}
		return fault.Wrap(fault.Config, "create config", oerr)
	}
	if _, werr := f.Write(b); werr != nil {
		f.Close()
		os.Remove(path)
		return fault.Wrap(fault.Config, "write config", werr)
	}
	if serr := f.Sync(); serr != nil {
		f.Close()
		os.Remove(path)
		return fault.Wrap(fault.Config, "sync config", serr)
	}
	if cerr := f.Close(); cerr != nil {
		return fault.Wrap(fault.Config, "close config", cerr)
	}
	return nil
}

// WriteFileAtomic writes serialized configuration bytes to path atomically: it creates the parent
// directory, writes and syncs a temp file in the same directory, then renames it over the target, so an
// interruption never leaves a partial file. The temp file is removed on every failure path.
func WriteFileAtomic(path string, b []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fault.Wrap(fault.Config, "create config dir", err)
	}
	// A replaced file keeps its permission bits, so a mode the user tightened survives the write.
	mode := os.FileMode(0o644)
	if fi, serr := os.Stat(path); serr == nil && fi.Mode().IsRegular() {
		mode = fi.Mode().Perm()
	}
	tmp, err := os.CreateTemp(dir, ".aimesh-config-*.tmp")
	if err != nil {
		return fault.Wrap(fault.Config, "create temp config", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op once renamed; guarantees cleanup on every error/panic path
	if _, werr := tmp.Write(b); werr != nil {
		tmp.Close()
		return fault.Wrap(fault.Config, "write temp config", werr)
	}
	// fsync the data to disk before the rename so a crash can't leave the renamed target pointing
	// at unflushed (empty/partial) contents. chmod on the open descriptor (not the path) avoids a
	// TOCTOU race.
	if serr := tmp.Sync(); serr != nil {
		tmp.Close()
		return fault.Wrap(fault.Config, "sync temp config", serr)
	}
	if cherr := tmp.Chmod(mode); cherr != nil {
		tmp.Close()
		return fault.Wrap(fault.Config, "chmod temp config", cherr)
	}
	if cerr := tmp.Close(); cerr != nil {
		return fault.Wrap(fault.Config, "close temp config", cerr)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fault.Wrap(fault.Config, "replace config", err)
	}
	return nil
}
