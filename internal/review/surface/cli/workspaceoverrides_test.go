package cli

import (
	"slices"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/workspace"
)

// --set workspace.include / workspace.exclude build the invocation's overrides, one path per value,
// and leave every other --set to the seat parser.
func TestSplitWorkspaceSets(t *testing.T) {
	rest, ov, err := splitWorkspaceSets([]string{
		"reviewer.model=m", "workspace.include=internal/build/", "workspace.include=cmd/dist", "workspace.exclude=",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rest, []string{"reviewer.model=m"}) {
		t.Errorf("rest = %q", rest)
	}
	if ov == nil || !slices.Equal(ov.Include, []string{"cmd/dist", "internal/build"}) || ov.Exclude == nil || len(ov.Exclude) != 0 {
		t.Fatalf("overrides = %#v, want two includes and an emptied exclude", ov)
	}
	if _, ov, _ := splitWorkspaceSets([]string{"reviewer.model=m"}); ov != nil {
		t.Errorf("no workspace key must leave the overrides nil, got %#v", ov)
	}
	for set, reason := range map[string]string{
		"workspace.include=.git": workspace.ReasonIncludeProtected,
		"workspace.include=/abs": workspace.ReasonOverridePathInvalid,
		"workspace.exclude=../x": workspace.ReasonOverridePathInvalid,
		"workspace.includes=x":   "",
		"workspace.include":      "",
	} {
		_, _, err := splitWorkspaceSets([]string{set})
		if err == nil {
			t.Errorf("%s: want a refusal", set)
			continue
		}
		if reason != "" && fault.ReasonOf(err) != reason {
			t.Errorf("%s: reason %q, want %q", set, fault.ReasonOf(err), reason)
		}
	}
}
