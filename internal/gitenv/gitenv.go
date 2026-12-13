// Package gitenv builds the environment aimesh runs git in.
package gitenv

import (
	"os"
	"runtime"
	"strings"
)

// Clean returns a minimal environment with every git-control and user-config variable removed (all
// GIT_*, HOME, XDG_CONFIG_HOME), keeping only the basics a subprocess needs, so git cannot read
// inherited config or be redirected by an inherited GIT_DIR, GIT_WORK_TREE or GIT_CONFIG_COUNT.
// Windows variable names are case-insensitive (PATH is usually spelled Path there), so on Windows the
// names are matched without regard to case.
func Clean() []string {
	return clean(os.Environ(), runtime.GOOS == "windows")
}

func clean(environ []string, foldCase bool) []string {
	keep := map[string]bool{
		"PATH": true, "PATHEXT": true, // resolve the git binary (+ Windows extensions)
		"SystemRoot": true, "SYSTEMROOT": true, "ComSpec": true, "COMSPEC": true, // Windows basics
		"TEMP": true, "TMP": true, "TMPDIR": true, // temp dirs
	}
	var out []string
	for _, kv := range environ {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if foldCase {
			k = strings.ToUpper(k)
		}
		if keep[k] {
			out = append(out, kv)
		}
	}
	return out
}
