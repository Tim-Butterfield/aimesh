package mode

import (
	"fmt"
	"strings"

	"github.com/Tim-Butterfield/aimesh/internal/explore/schema"
)

// Task parameters that belong to one mode, by their RawTask JSON name.
const (
	ParamArtifact          = "artifact"
	ParamOptions           = "options"
	ParamCompareCriteria   = "compareCriteria"
	ParamTarget            = "target"
	ParamUnit              = "unit"
	ParamHorizon           = "horizon"
	ParamConditioningEvent = "conditioningEvent"
)

// ParameterOwner returns the mode that uses the mode-specific task parameter p, or "" for a parameter
// every mode takes.
func ParameterOwner(p string) string {
	switch p {
	case ParamArtifact:
		return Challenge
	case ParamOptions, ParamCompareCriteria:
		return Compare
	case ParamTarget, ParamUnit, ParamHorizon, ParamConditioningEvent:
		return Forecast
	}
	return ""
}

// suppliedParameters returns the mode-specific parameters raw sets, in a fixed order.
func suppliedParameters(raw schema.RawTask) []string {
	var out []string
	for _, p := range []struct {
		name string
		set  bool
	}{
		{ParamArtifact, strings.TrimSpace(raw.Artifact) != ""},
		{ParamOptions, len(raw.Options) > 0},
		{ParamCompareCriteria, len(raw.CompareCriteria) > 0},
		{ParamTarget, strings.TrimSpace(raw.Target) != ""},
		{ParamUnit, strings.TrimSpace(raw.Unit) != ""},
		{ParamHorizon, strings.TrimSpace(raw.Horizon) != ""},
		{ParamConditioningEvent, strings.TrimSpace(raw.ConditioningEvent) != ""},
	} {
		if p.set {
			out = append(out, p.name)
		}
	}
	return out
}

// checkParameters refuses a mode-specific parameter supplied to a mode that does not use it, and a blank
// declared option, so a parameter is never silently ignored or dropped.
func checkParameters(name string, raw schema.RawTask) error {
	if name == "" {
		name = DefaultName
	}
	for _, p := range suppliedParameters(raw) {
		if owner := ParameterOwner(p); owner != name {
			return fmt.Errorf("%s does not belong to mode %q and was refused rather than ignored (it is used by mode %q); "+
				"a parameter that is silently dropped reads as accepted", p, name, owner)
		}
	}
	for _, o := range raw.Options {
		if strings.TrimSpace(o) == "" {
			return fmt.Errorf("options contains a blank entry: every declared option must name something")
		}
	}
	return nil
}
