package mcp

import (
	"regexp"
	"strings"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/explore/pipeline"
	"github.com/Tim-Butterfield/aimesh/internal/explore/schema"
)

// declaredTools is the tool set TestToolsList_DeclaresTheContract pins against tools/list.
var declaredTools = map[string]bool{
	"explore": true, "explore_list": true, "explore_doctor": true,
	"explore_run_status": true, "explore_run_result": true, "agents_md": true,
}

// A finished run's executed panel names each explorer that did not contribute; the plan still lists it.
func TestPanelEcho_NamesDroppedExplorers(t *testing.T) {
	out := pipeline.Result{Dropped: []pipeline.Dropped{{Explorer: schema.ExplorerIdentity{Adapter: "fake", Model: "m2"}, Reason: "invalid JSON"}}}
	exec := panelPick{source: "adhoc"}.echo(&out)["executed"].(map[string]any)
	dropped, _ := exec["droppedExplorers"].([]map[string]any)
	if len(dropped) != 1 || dropped[0]["model"] != "m2" || dropped[0]["reason"] != "invalid JSON" {
		t.Errorf("droppedExplorers = %v, want the m2 seat with its reason", exec["droppedExplorers"])
	}
}

// TestModelFacingText_NamesOnlyDeclaredTools: an agent following the instructions or a schema description
// must reach a tool that exists, so every tool named there carries its declared name.
func TestModelFacingText_NamesOnlyDeclaredTools(t *testing.T) {
	named := regexp.MustCompile(`\bexplore_[a-z_]+\b`)
	for name, text := range map[string]string{
		"instructions": instructions, "explore input schema": exploreInputSchema,
		"explore description": exploreToolDescription, "run result schema": runResultSchema,
	} {
		for _, tool := range named.FindAllString(text, -1) {
			if !declaredTools[tool] {
				t.Errorf("%s names tool %q, which is not declared", name, tool)
			}
		}
		for _, bare := range []string{"Call list ", "from list ", "the list tool", "list and doctor"} {
			if strings.Contains(text, bare) {
				t.Errorf("%s names a tool without its declared name: %q", name, bare)
			}
		}
	}
}
