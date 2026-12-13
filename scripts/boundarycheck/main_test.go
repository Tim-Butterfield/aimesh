package main

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Only the client adapter may depend on net/http; a package that imports it inherits the dependency
// and fails.
func TestHTTPFailures_OnlyTheClientPackageMayDependOnHTTP(t *testing.T) {
	deps := map[string][]string{
		httpClientPkg:             {"context", "net/http", "net/http/httptrace"},
		libMod + "/model/shell":   {"os/exec"},
		libMod + "/model/wrapper": {httpClientPkg, "net/http"},
		libMod + "/doctor":        {"net/http/pprof"},
	}
	got := httpFailures(deps)
	if len(got) != 2 {
		t.Fatalf("httpFailures = %q, want failures for doctor and model/wrapper only", got)
	}
	for _, f := range got {
		if strings.HasPrefix(f, httpClientPkg+" ") {
			t.Errorf("the client package itself failed: %s", f)
		}
	}
}

func TestHTTPServerUses(t *testing.T) {
	cases := []struct {
		name, src string
		fails     bool
	}{
		{"client", `package p; import "net/http"; func f() { _, _ = http.NewRequest("GET", "", nil); _ = http.DefaultClient }`, false},
		{"server", `package p; import "net/http"; func f() { _ = http.ListenAndServe(":0", nil) }`, true},
		{"renamed import", `package p; import h "net/http"; var _ h.Handler`, true},
		{"handler type", `package p; import "net/http"; func f(w http.ResponseWriter) {}`, true},
		{"subpackage", `package p; import "net/http/httptest"; var _ = httptest.NewServer`, true},
		{"other package named http", `package p; import http "example.com/http"; var _ = http.Serve`, false},
		{"dot import", `package p; import . "net/http"; var _ = ListenAndServe`, true},
	}
	for _, c := range cases {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "x.go", c.src, 0)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := httpServerUses(fset, f); (len(got) > 0) != c.fails {
			t.Errorf("%s: httpServerUses = %q, want fails=%v", c.name, got, c.fails)
		}
	}
}

// An acronym prefix does not hide a denylisted word, and camelCase boundaries still split.
func TestSplitWords(t *testing.T) {
	cases := map[string]string{
		"URLReviewer":  "url reviewer",
		"PreviewArgs":  "preview args",
		"HTTPTaskID":   "http task id",
		"snake_Review": "snake review",
		"ID":           "id",
	}
	for in, want := range cases {
		if got := strings.Join(splitWords(in), " "); got != want {
			t.Errorf("splitWords(%q) = %q, want %q", in, got, want)
		}
	}
}

// A failed `go list` is reported, never read as "no imports".
func TestGoList_FailureIsAnError(t *testing.T) {
	if _, err := listDeps(filepath.Join(t.TempDir(), "no-such-dir")); err == nil {
		t.Error("listDeps in a missing directory returned no error")
	}
}

// A test-only import of the other domain is a cross-domain import: go list -test reports it as a
// test variant, whose line still begins with the package path. A package that merely shares the
// prefix is not the domain.
func TestCrossImports_CountsTestVariants(t *testing.T) {
	deps := []string{
		modPrefix + "/internal/fault",
		explorePkg + "/roster [" + reviewPkg + "/run.test]",
		explorePkg + "x/other",
	}
	got := crossImports(deps, "internal/review", explorePkg, "internal/explore")
	if len(got) != 1 || !strings.Contains(got[0], explorePkg+"/roster") {
		t.Errorf("crossImports = %q, want exactly the test-variant import", got)
	}
}

// listDeps includes test imports, so an import that only a _test.go file makes is seen.
func TestListDeps_IncludesTestImports(t *testing.T) {
	// The fixture is a standalone module, so an inherited workspace file (GOWORK=<file> make gate)
	// must not apply to it.
	t.Setenv("GOWORK", "off")
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":      "module example.com/m\n\ngo 1.21\n",
		"a/a.go":      "package a\n",
		"b/b.go":      "package b\n",
		"a/a_test.go": "package a\n\nimport _ \"example.com/m/b\"\n",
	}
	for rel, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	deps, err := listDeps(filepath.Join(dir, "a"))
	if err != nil {
		t.Fatal(err)
	}
	if got := crossImports(deps, "a", "example.com/m/b", "b"); len(got) == 0 {
		t.Errorf("a test-only import was not seen; deps = %q", deps)
	}
}

// A missing domain directory fails the check rather than skipping it.
func TestDomainCheck_MissingDirectoryFails(t *testing.T) {
	if got := domainCheck(t.TempDir(), reviewDir, "internal/review", explorePkg, "internal/explore"); len(got) != 1 {
		t.Errorf("domainCheck on a tree without the domain = %q, want one failure", got)
	}
}

// An unreadable directory fails the sunset-marker scan rather than hiding its markers.
func TestScanSunsetMarkers_UnreadableDirectoryFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every directory")
	}
	root := t.TempDir()
	locked := filepath.Join(root, "locked")
	if err := os.Mkdir(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(locked, "x.go"), []byte("package x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o755) })
	if _, err := os.ReadDir(locked); err == nil {
		t.Skip("this platform reads a mode-0 directory")
	}
	if got := scanSunsetMarkers(root); len(got) == 0 {
		t.Error("an unreadable directory passed the sunset-marker scan")
	}
}

// withExemptions replaces protocolExemptions for one test, so the lookup is tested independently of
// which exemptions the library currently needs.
func withExemptions(t *testing.T, ex map[string]map[string]bool) {
	t.Helper()
	saved := protocolExemptions
	protocolExemptions = ex
	t.Cleanup(func() { protocolExemptions = saved })
}

// scanLibrary derives paths with filepath.Rel, so an exemption keyed "pkg/" must also match a natively
// joined path such as pkg\file.go on Windows. filepath.Join is used because a literal backslash is an
// ordinary filename character on Unix.
func TestExemptTerm_MatchesANativelyJoinedPath(t *testing.T) {
	withExemptions(t, map[string]map[string]bool{"proto/": {"task": true}})
	if file := filepath.Join("proto", "tasks.go"); !exemptTerm(file, "task") {
		t.Errorf("exemptTerm(%q, \"task\") = false, want true (the proto/ exemption must apply)", file)
	}
}

// The exemption stays keyed by (package, term): tolerating the native separator must not widen it.
func TestExemptTerm_DoesNotLeakOutsideItsPackageOrTerm(t *testing.T) {
	withExemptions(t, map[string]map[string]bool{"proto/": {"task": true}})
	cases := []struct{ file, term string }{
		{filepath.Join("model", "model.go"), "task"},   // right term, wrong package
		{filepath.Join("proto", "tasks.go"), "review"}, // right package, wrong term
	}
	for _, c := range cases {
		if exemptTerm(c.file, c.term) {
			t.Errorf("exemptTerm(%q, %q) = true, want false", c.file, c.term)
		}
	}
}

// The library may depend only on the standard library and its own packages: an aimesh package is a
// reverse import and anything else is a third-party dependency.
func TestLibraryDepFailures(t *testing.T) {
	deps := []dep{
		{path: "context", std: true},
		{path: libMod},
		{path: libMod + "/model"},
		{path: libMod + ".test"},
		{path: modPrefix + "/internal/review/x"},
		{path: modPrefix + "/internal/explore"},
		{path: modPrefix + "/internal/fault"},
		{path: "gopkg.in/yaml.v3"},
		{path: "gopkg.in/yaml.v3"}, // reported once
	}
	got := libraryDepFailures(deps)
	if len(got) != 4 {
		t.Fatalf("libraryDepFailures = %q, want 4 failures (review, explore, fault, yaml)", got)
	}
	for i, want := range []string{"internal/review", "internal/explore", "aimesh package", "standard library"} {
		if !strings.Contains(got[i], want) {
			t.Errorf("failure %d = %q, want it to mention %q", i, got[i], want)
		}
	}
	if clean := libraryDepFailures([]dep{{path: "fmt", std: true}, {path: libMod + "/core"}}); len(clean) != 0 {
		t.Errorf("a stdlib-and-own dependency set failed: %q", clean)
	}
}
