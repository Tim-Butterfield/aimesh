// Command boundarycheck enforces the modelcall boundary. It fails when:
//   - modelcall imports any aimesh package (internal/review, internal/explore or anything else);
//   - modelcall depends, transitively, on anything but the standard library and its own packages;
//   - a modelcall package other than the HTTP client adapter depends on net/http, or that adapter
//     uses net/http to serve rather than to send requests;
//   - internal/review and internal/explore import each other, test files included;
//   - a modelcall exported identifier contains an app-domain denylist term;
//   - a sunset-path marker does not cite its removal task id.
//
// Both domains live in one Go module, so this check is the only thing that prevents a cross-domain
// import.
//
// Denylist terms match whole camelCase or underscore-separated words, so `preview` does not match
// `review`. Exported identifiers fail, comments in non-test files warn, and test files are skipped.
package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

const (
	modPrefix = "github.com/Tim-Butterfield/aimesh"
	// libMod is the library module, a dependency of the root module. Its directory is resolved by
	// libModuleDir, so the checks run against the exact source the build uses.
	libMod = "github.com/Tim-Butterfield/modelcall"
	// The domains are internal packages of the root module.
	reviewPkg  = modPrefix + "/internal/review"
	explorePkg = modPrefix + "/internal/explore"
)

// httpClientPkg is the one modelcall package that may depend on net/http: the hosted-API model
// adapter, which sends requests and serves nothing. modelcall stays free of servers and UI; an outbound
// client is how a hosted API is reached. Any other modelcall package that depends on net/http fails,
// including one that imports this package, so the dependency cannot spread.
const httpClientPkg = libMod + "/httpapi"

// httpServerNames are the net/http identifiers that serve rather than send. httpClientPkg's non-test
// files must not use them.
var httpServerNames = map[string]bool{
	"ListenAndServe": true, "ListenAndServeTLS": true, "Serve": true, "ServeTLS": true,
	"Server": true, "ServeMux": true, "NewServeMux": true, "Handle": true, "HandleFunc": true,
	"Handler": true, "HandlerFunc": true, "ResponseWriter": true, "FileServer": true,
	"FileServerFS": true, "ServeFile": true, "ServeFileFS": true, "ServeContent": true,
	"StripPrefix": true, "TimeoutHandler": true, "DefaultServeMux": true,
}

// reviewDir / exploreDir are the on-disk roots the import-graph checks are run from.
var (
	reviewDir  = filepath.Join("internal", "review")
	exploreDir = filepath.Join("internal", "explore")
)

var denylist = map[string]bool{
	"review": true, "reviewer": true, "finding": true, "remediation": true,
	"lane": true, "roster": true, "explorer": true, "collator": true,
	"synthesis": true, "task": true, "reviewmesh": true, "exploremesh": true,
}

// protocolExemptions permit a denylist term in one modelcall package because an external standard
// names the concept there. Entries are keyed by package path prefix and term, so the term still
// fails everywhere else in modelcall.
//
// Add an entry only for a term an external specification names, scoped to the narrowest package
// that implements it. There are none today.
var protocolExemptions = map[string]map[string]bool{}

// exemptTerm reports whether a protocol exemption permits term in the modelcall-relative file. The
// path is slash-normalized because the keys use forward slashes and Windows paths do not.
func exemptTerm(file, term string) bool {
	file = filepath.ToSlash(file)
	for prefix, terms := range protocolExemptions {
		if strings.HasPrefix(file, prefix) && terms[term] {
			return true
		}
	}
	return false
}

func main() {
	root, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, "boundarycheck: cannot resolve cwd:", err)
		os.Exit(2)
	}
	var failures, warnings []string

	// (1) Import-graph checks. A library that cannot be located fails the check rather than skipping it.
	libDir, err := libModuleDir(root)
	if err != nil {
		failures = append(failures, err.Error())
	} else {
		// A listing or parse that fails is itself a failure: an empty answer would pass every rule.
		if deps, lerr := listPackageDeps(libDir); lerr != nil {
			failures = append(failures, lerr.Error())
		} else {
			failures = append(failures, httpFailures(deps)...)
		}
		failures = append(failures, scanHTTPServerUse(filepath.Join(libDir, "httpapi"))...)
		if deps, lerr := listDepsStd(libDir); lerr != nil {
			failures = append(failures, lerr.Error())
		} else {
			failures = append(failures, libraryDepFailures(deps)...)
		}
	}
	// The domain boundary; see the package comment. A missing domain directory fails rather than
	// skipping the check, since a wrong working directory or a renamed domain would otherwise pass.
	failures = append(failures, domainCheck(root, reviewDir, "internal/review", explorePkg, "internal/explore")...)
	failures = append(failures, domainCheck(root, exploreDir, "internal/explore", reviewPkg, "internal/review")...)

	// (2) Denylist source scan of modelcall.
	if libDir != "" {
		f, w := scanLibrary(libDir)
		failures, warnings = append(failures, f...), append(warnings, w...)
	}

	// (3) Sunset-path markers cite their removal task id.
	failures = append(failures, scanSunsetMarkers(root)...)

	for _, w := range warnings {
		fmt.Println("warn (baseline):", w)
	}
	if len(failures) > 0 {
		for _, f := range failures {
			fmt.Fprintln(os.Stderr, "FAIL:", f)
		}
		os.Exit(1)
	}
	fmt.Println("boundary-check: OK")
}

func dirExists(p string) bool { fi, err := os.Stat(p); return err == nil && fi.IsDir() }

// domainCheck lists the dependencies of every package under root/dir, test files included, and
// reports each one under the forbidden domain's package path.
func domainCheck(root, dir, name, forbiddenPkg, forbiddenName string) []string {
	if !dirExists(filepath.Join(root, dir)) {
		return []string{fmt.Sprintf("%s not found under %s, so its import boundary could not be checked; run the check from the repository root", name, root)}
	}
	deps, err := listDeps(filepath.Join(root, dir))
	if err != nil {
		return []string{err.Error()}
	}
	return crossImports(deps, name, forbiddenPkg, forbiddenName)
}

// crossImports reports each dependency under forbiddenPkg. A test variant is listed as
// "pkg [pkg.test]", which still begins with its package path.
func crossImports(deps []string, name, forbiddenPkg, forbiddenName string) (failures []string) {
	for _, ip := range deps {
		if ip == forbiddenPkg || strings.HasPrefix(ip, forbiddenPkg+"/") || strings.HasPrefix(ip, forbiddenPkg+" ") {
			failures = append(failures, name+" imports "+forbiddenName+" ("+ip+"): domain↔domain")
		}
	}
	return failures
}

// libModuleDir returns the directory of the library module as the root module resolves it: the module
// cache for a published version, or a local directory a workspace or replace points at.
func libModuleDir(root string) (string, error) {
	cmd := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", libMod)
	cmd.Dir = root
	out, err := cmd.Output()
	dir := strings.TrimSpace(string(out))
	if err != nil || dir == "" || !dirExists(dir) {
		return "", fmt.Errorf("cannot locate %s (go list -m: %v); run `go mod download %s`", libMod, err, libMod)
	}
	return dir, nil
}

// sunsetRemovalTaskID is the task id every sunset-path marker must cite.
const sunsetRemovalTaskID = "MCP26-SUNSET"

// scanSunsetMarkers reports every sunset-path marker that does not cite sunsetRemovalTaskID, as
// CONTRIBUTING.md requires. The removal is found by searching for the id, so a marker without it
// would be missed. It scans every Go file in the repository, test files included; a directory or
// file it cannot read is a failure, since the markers in it could not be checked.
func scanSunsetMarkers(root string) (failures []string) {
	skipDir := map[string]bool{
		".git": true, ".aikit": true, "node_modules": true, "testdata": true,
	}
	if !dirExists(root) {
		return []string{fmt.Sprintf("cannot scan %s for sunset-path markers: not a directory", root)}
	}
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			failures = append(failures, fmt.Sprintf("cannot scan %s for sunset-path markers: %v", path, err))
			return nil
		}
		if d.IsDir() {
			if skipDir[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		// Skip this checker's own source, which contains the marker token as a literal.
		if strings.HasPrefix(filepath.ToSlash(rel), "scripts/boundarycheck/") {
			return nil
		}
		b, rerr := os.ReadFile(path)
		if rerr != nil {
			failures = append(failures, fmt.Sprintf("cannot read %s for sunset-path markers: %v", rel, rerr))
			return nil
		}
		for i, line := range strings.Split(string(b), "\n") {
			if !strings.Contains(line, "SUNSET-PATH") {
				continue
			}
			if strings.Contains(line, sunsetRemovalTaskID) {
				continue
			}
			failures = append(failures, fmt.Sprintf(
				"%s:%d: a SUNSET-PATH marker does not cite its removal task id (%s). "+
					"CONTRIBUTING.md requires the id, because the removal is done by grepping for it: %s",
				rel, i+1, sunsetRemovalTaskID, strings.TrimSpace(line)))
		}
		return nil
	})
	return failures
}

// goList runs `go list` in dir and returns its output. A failure is an error naming the command and
// carrying go's own stderr.
func goList(dir string, args ...string) (string, error) {
	cmd := exec.Command("go", append([]string{"list"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		detail := err.Error()
		if ee, ok := err.(*exec.ExitError); ok && len(ee.Stderr) > 0 {
			detail = strings.TrimSpace(string(ee.Stderr))
		}
		return "", fmt.Errorf("go list %s in %s failed, so its import rules could not be checked: %s", strings.Join(args, " "), dir, detail)
	}
	return string(out), nil
}

// listDeps returns the transitive import paths of every package in moduleDir, test imports
// included, since the boundary rules have no test exemption.
func listDeps(moduleDir string) ([]string, error) {
	out, err := goList(moduleDir, "-deps", "-test", "-f", "{{.ImportPath}}", "./...")
	if err != nil {
		return nil, err
	}
	var res []string
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if line != "" {
			res = append(res, line)
		}
	}
	return res, nil
}

// dep is one transitive dependency and whether it belongs to the standard library.
type dep struct {
	path string
	std  bool
}

// listDepsStd returns the transitive dependencies of every package in moduleDir, test imports
// included, each marked as standard library or not.
func listDepsStd(moduleDir string) ([]dep, error) {
	out, err := goList(moduleDir, "-deps", "-test", "-f", "{{.Standard}} {{.ImportPath}}", "./...")
	if err != nil {
		return nil, err
	}
	var res []dep
	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		std, path, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		// A test variant is listed as "pkg [pkg.test]"; the package path is what is judged.
		path, _, _ = strings.Cut(path, " ")
		res = append(res, dep{path: path, std: std == "true"})
	}
	return res, nil
}

// libraryDepFailures reports each library dependency that is an aimesh package (a reverse import)
// or is neither standard library nor one of the library's own packages (a third-party dependency).
func libraryDepFailures(deps []dep) (failures []string) {
	seen := map[string]bool{}
	for _, d := range deps {
		// A package's external test package (pkg_test) and test binary (pkg.test) are the library's own.
		own := strings.TrimSuffix(strings.TrimSuffix(d.path, ".test"), "_test")
		if d.std || seen[d.path] || own == libMod || strings.HasPrefix(own, libMod+"/") {
			continue
		}
		seen[d.path] = true
		switch {
		case strings.HasPrefix(d.path, explorePkg):
			failures = append(failures, "modelcall imports internal/explore ("+d.path+"): reverse import")
		case strings.HasPrefix(d.path, reviewPkg):
			failures = append(failures, "modelcall imports internal/review ("+d.path+"): reverse import")
		case d.path == modPrefix || strings.HasPrefix(d.path, modPrefix+"/"):
			failures = append(failures, "modelcall imports an aimesh package ("+d.path+"): reverse import")
		default:
			failures = append(failures, "modelcall depends on "+d.path+": modelcall may depend only on the standard library and its own packages")
		}
	}
	return failures
}

// listPackageDeps maps each package in moduleDir to its transitive import paths.
func listPackageDeps(moduleDir string) (map[string][]string, error) {
	out, err := goList(moduleDir, "-f", "{{.ImportPath}}{{range .Deps}} {{.}}{{end}}", "./...")
	if err != nil {
		return nil, err
	}
	res := map[string][]string{}
	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		if f := strings.Fields(line); len(f) > 0 {
			res[f[0]] = f[1:]
		}
	}
	return res, nil
}

// httpFailures reports each modelcall package other than httpClientPkg that depends on net/http.
func httpFailures(deps map[string][]string) (failures []string) {
	pkgs := make([]string, 0, len(deps))
	for p := range deps {
		pkgs = append(pkgs, p)
	}
	sort.Strings(pkgs)
	for _, pkg := range pkgs {
		if pkg == httpClientPkg {
			continue
		}
		for _, ip := range deps[pkg] {
			if ip == "net/http" || strings.HasPrefix(ip, "net/http/") {
				failures = append(failures, fmt.Sprintf("%s depends on HTTP (%s): only %s may, as a client; modelcall must stay UI/HTTP-server-free", pkg, ip, httpClientPkg))
				break
			}
		}
	}
	return failures
}

// scanHTTPServerUse reports, in dir's non-test files, each direct import of a net/http subpackage
// (httptest, pprof, cgi and the like serve or test; a client needs none) and each use of a net/http
// identifier that serves.
func scanHTTPServerUse(dir string) (failures []string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil // no HTTP client adapter to scan
		}
		return []string{fmt.Sprintf("cannot read %s, so its HTTP use could not be checked: %v", dir, err)}
	}
	fset := token.NewFileSet()
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, perr := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		if perr != nil {
			failures = append(failures, fmt.Sprintf("cannot parse %s, so its HTTP use could not be checked: %v", name, perr))
			continue
		}
		failures = append(failures, httpServerUses(fset, file)...)
	}
	return failures
}

// httpServerUses reports the serving net/http identifiers one parsed file uses, under whatever name
// the file imports net/http as.
func httpServerUses(fset *token.FileSet, file *ast.File) (failures []string) {
	local := ""
	for _, im := range file.Imports {
		path := strings.Trim(im.Path.Value, `"`)
		if strings.HasPrefix(path, "net/http/") {
			pos := fset.Position(im.Pos())
			failures = append(failures, fmt.Sprintf("%s:%d imports %s: the HTTP client adapter may use net/http only to send requests", filepath.Base(pos.Filename), pos.Line, path))
		}
		if path != "net/http" {
			continue
		}
		local = "http"
		if im.Name != nil {
			local = im.Name.Name
		}
		if local == "." {
			// A dot-import makes every net/http identifier unqualified, so a use could not be told apart.
			pos := fset.Position(im.Pos())
			failures = append(failures, fmt.Sprintf("%s:%d dot-imports net/http: its uses cannot be checked, so the HTTP client adapter must import it by name", filepath.Base(pos.Filename), pos.Line))
			local = ""
		}
	}
	if local == "" {
		return failures
	}
	ast.Inspect(file, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if id, ok := sel.X.(*ast.Ident); ok && id.Name == local && httpServerNames[sel.Sel.Name] {
			pos := fset.Position(sel.Pos())
			failures = append(failures, fmt.Sprintf("%s:%d uses net/http.%s: the HTTP client adapter must not serve", filepath.Base(pos.Filename), pos.Line, sel.Sel.Name))
		}
		return true
	})
	return failures
}

func scanLibrary(dir string) (failures, warnings []string) {
	fset := token.NewFileSet()
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			// An unreadable directory hides its identifiers, so it fails rather than passes.
			failures = append(failures, fmt.Sprintf("cannot scan %s for denylisted terms: %v", path, err))
			return nil
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		rel, _ := filepath.Rel(dir, path)
		// Slash-normalize rel, which feeds the protocolExemptions prefix lookup and the report.
		rel = filepath.ToSlash(rel)
		if strings.HasSuffix(path, "_test.go") {
			return nil // test files are not scanned
		}
		file, perr := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if perr != nil {
			failures = append(failures, fmt.Sprintf("cannot parse modelcall/%s, so its identifiers could not be checked: %v", rel, perr))
			return nil
		}
		// Strict tier: exported identifiers.
		ast.Inspect(file, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.TypeSpec:
				checkIdent(x.Name, rel, &failures)
			case *ast.FuncDecl:
				checkIdent(x.Name, rel, &failures)
			case *ast.ValueSpec:
				for _, nm := range x.Names {
					checkIdent(nm, rel, &failures)
				}
			case *ast.Field:
				for _, nm := range x.Names {
					checkIdent(nm, rel, &failures)
				}
			}
			return true
		})
		// Comments only warn. Protocol exemptions apply here too, so a package can name the concepts
		// of the specification it implements.
		for _, cg := range file.Comments {
			for _, w := range wordsIn(cg.Text()) {
				if denylist[w] && !exemptTerm(rel, w) {
					warnings = append(warnings, fmt.Sprintf("comment in modelcall/%s uses app term %q", rel, w))
					break
				}
			}
		}
		return nil
	})
	return failures, warnings
}

func checkIdent(id *ast.Ident, file string, failures *[]string) {
	if id == nil || !id.IsExported() {
		return
	}
	for _, w := range splitWords(id.Name) {
		if denylist[w] && !exemptTerm(file, w) {
			*failures = append(*failures, fmt.Sprintf("modelcall exported identifier %q (modelcall/%s) contains denylisted app term %q", id.Name, file, w))
		}
	}
}

// splitWords breaks an identifier into lowercase words at camelCase (lower→upper) boundaries,
// before the last capital of an acronym followed by a lowercase letter (`URLReviewer` → [url
// reviewer]), and at underscores, so `PreviewArgs` → [preview args] (not matching `review`).
func splitWords(s string) []string {
	var words []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			words = append(words, strings.ToLower(cur.String()))
			cur.Reset()
		}
	}
	runes := []rune(s)
	for i, r := range runes {
		if r == '_' {
			flush()
			continue
		}
		if i > 0 && isUpper(r) {
			acronymEnd := isUpper(runes[i-1]) && i+1 < len(runes) && runes[i+1] >= 'a' && runes[i+1] <= 'z'
			if !isUpper(runes[i-1]) || acronymEnd {
				flush()
			}
		}
		cur.WriteRune(r)
	}
	flush()
	return words
}

func isUpper(r rune) bool { return r >= 'A' && r <= 'Z' }

// wordsIn lowercases free text and splits on non-letters, for comment scanning.
func wordsIn(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return r < 'a' || r > 'z'
	})
}
