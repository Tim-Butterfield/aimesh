package gitenv

import (
	"slices"
	"testing"
)

func TestClean_KeepsBasicsDropsGitControl(t *testing.T) {
	env := []string{"PATH=/bin", "GIT_DIR=/x", "HOME=/h", "TMPDIR=/t"}
	got := clean(env, false)
	if !slices.Equal(got, []string{"PATH=/bin", "TMPDIR=/t"}) {
		t.Errorf("clean = %v", got)
	}
}

// Windows spells PATH as Path; variable names there are case-insensitive.
func TestClean_FoldsCaseOnWindows(t *testing.T) {
	env := []string{`Path=C:\Windows`, `SystemRoot=C:\Windows`, `Git_Dir=C:\x`}
	got := clean(env, true)
	if !slices.Equal(got, []string{`Path=C:\Windows`, `SystemRoot=C:\Windows`}) {
		t.Errorf("clean = %v", got)
	}
	if got := clean([]string{"Path=/bin"}, false); len(got) != 0 {
		t.Errorf("case-sensitive clean kept %v", got)
	}
}
