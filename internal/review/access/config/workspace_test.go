package config

import (
	"slices"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/workspace"
)

// TestWorkspaceSection_Decodes: the section decodes strictly into include and exclude lists.
func TestWorkspaceSection_Decodes(t *testing.T) {
	c, err := parseConfigBytes("layer.yaml", []byte("workspace:\n  include: [internal/build, cmd/dist]\n  exclude: [testdata/large]\n"))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	got := c.Workspace.Overrides()
	if !slices.Equal(got.Include, []string{"internal/build", "cmd/dist"}) || !slices.Equal(got.Exclude, []string{"testdata/large"}) {
		t.Errorf("decoded %+v", got)
	}
	if (*Workspace)(nil).Overrides().Include != nil {
		t.Error("an absent section is the zero overrides")
	}
}

// TestWorkspaceSection_RefusedAtLoad: an entry whose form is invalid or that would re-include a
// protected path refuses the layer, with the same reason code every surface uses.
func TestWorkspaceSection_RefusedAtLoad(t *testing.T) {
	cases := map[string]struct {
		yaml, reason string
	}{
		"absolute include":   {"workspace:\n  include: [/abs/build]\n", workspace.ReasonOverridePathInvalid},
		"escaping exclude":   {"workspace:\n  exclude: [../sibling]\n", workspace.ReasonOverridePathInvalid},
		"the root":           {"workspace:\n  exclude: [.]\n", workspace.ReasonOverridePathInvalid},
		"git":                {"workspace:\n  include: [.git]\n", workspace.ReasonIncludeProtected},
		"state dir":          {"workspace:\n  include: [.aimesh]\n", workspace.ReasonIncludeProtected},
		"client config":      {"workspace:\n  include: [tools/.cursor/build]\n", workspace.ReasonIncludeProtected},
		"excluded file name": {"workspace:\n  include: [claude_desktop_config.json]\n", workspace.ReasonIncludeProtected},
		"secret":             {"workspace:\n  include: [build/.env.local]\n", workspace.ReasonIncludeProtected},
	}
	for name, c := range cases {
		_, err := parseConfigBytes("layer.yaml", []byte(c.yaml))
		if err == nil {
			t.Errorf("%s: the layer must be refused", name)
			continue
		}
		if fault.CodeOf(err) != fault.Config || fault.ReasonOf(err) != c.reason {
			t.Errorf("%s: code %v reason %q, want config/%s: %v", name, fault.CodeOf(err), fault.ReasonOf(err), c.reason, err)
		}
	}
}

// TestWorkspaceSection_MergesPerList: a higher layer's list replaces a lower layer's, an empty list
// included, and a list it leaves out is inherited.
func TestWorkspaceSection_MergesPerList(t *testing.T) {
	user := Config{Workspace: &Workspace{Include: []string{"internal/build"}, Exclude: []string{"docs"}}}
	project := Config{Workspace: &Workspace{Exclude: []string{"testdata"}}}
	got := merge(merge(Default(), user), project).Workspace.Overrides()
	if !slices.Equal(got.Include, []string{"internal/build"}) || !slices.Equal(got.Exclude, []string{"testdata"}) {
		t.Errorf("merged %+v, want include inherited and exclude replaced", got)
	}
	cleared := merge(merge(Default(), user), Config{Workspace: &Workspace{Include: []string{}}}).Workspace.Overrides()
	if len(cleared.Include) != 0 || !slices.Equal(cleared.Exclude, []string{"docs"}) {
		t.Errorf("an empty higher list must clear the lower one: %+v", cleared)
	}
	if merge(Default(), Config{}).Workspace != nil {
		t.Error("a layer without the section must not create one")
	}
}
