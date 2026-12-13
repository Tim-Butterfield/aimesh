package mode

import (
	"strings"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/explore/schema"
)

// Every surface runs ValidateTask, so a parameter sent to a mode that does not use it is refused on the
// CLI and ACP as on MCP, never silently ignored.
func TestValidateTask_RefusesAnotherModesParameter(t *testing.T) {
	base := schema.RawTask{Purpose: "p", Criteria: []string{"c"}}
	for _, tc := range []struct {
		name, mode string
		set        func(*schema.RawTask)
		want       string
	}{
		{"artifact to map", Map, func(r *schema.RawTask) { r.Artifact = "code" }, ParamArtifact},
		{"artifact to the default mode", "", func(r *schema.RawTask) { r.Artifact = "code" }, ParamArtifact},
		{"options to forecast", Forecast, func(r *schema.RawTask) {
			r.Target, r.Unit, r.Horizon, r.Options = "t", "u", "h", []string{"a", "b"}
		}, ParamOptions},
		{"target to challenge", Challenge, func(r *schema.RawTask) { r.Artifact, r.Target = "code", "t" }, ParamTarget},
		{"blank option to compare", Compare, func(r *schema.RawTask) {
			r.Options = []string{"a", " ", "b"}
			r.CompareCriteria = []schema.CompareCriterion{{Name: "cost", Direction: schema.LowerIsBetter, Role: schema.RoleDimension}}
		}, "blank entry"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := base
			tc.set(&raw)
			err := ValidateTask(tc.mode, raw)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("ValidateTask(%q) = %v, want a refusal naming %q", tc.mode, err, tc.want)
			}
		})
	}
	ok := base
	ok.Artifact = "code"
	if err := ValidateTask(Challenge, ok); err != nil {
		t.Errorf("a challenge with its artifact must pass: %v", err)
	}
}
