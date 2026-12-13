package cli

import (
	"bytes"
	"encoding/json"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Tim-Butterfield/modelcall/shell"

	"github.com/Tim-Butterfield/aimesh/internal/calltimeout"
	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/launchflags"
)

// --call-timeout is validated before anything runs: zero, negative, above the maximum and fractional
// seconds are usage errors, never clamped.
func TestExplore_CallTimeout_RefusesOutOfRange(t *testing.T) {
	for _, v := range []string{"0s", "-5m", "2h0m1s", "3h", "1500ms"} {
		var out, errb bytes.Buffer
		code := Run([]string{"explore", "--purpose", "p", "--criteria", "c", "--dry-run", "--call-timeout", v}, &out, &errb)
		if code != int(fault.Usage) {
			t.Errorf("--call-timeout %s: exit %d, want usage %d (stderr %q)", v, code, fault.Usage, errb.String())
		}
		if !strings.Contains(errb.String(), "--call-timeout") {
			t.Errorf("--call-timeout %s: the refusal must name the flag: %q", v, errb.String())
		}
	}
	var out, errb bytes.Buffer
	if code := Run([]string{"explore", "--purpose", "p", "--criteria", "c", "--call-timeout", "soon"}, &out, &errb); code == 0 {
		t.Error("an unparseable --call-timeout must be refused")
	}
}

// A valid --call-timeout is what the run is shaped and recorded with; omitted, the default applies.
func TestExplore_CallTimeout_RecordedInShape(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want int
	}{
		{nil, int(calltimeout.Default / time.Second)},
		{[]string{"--call-timeout", "45m"}, 45 * 60},
		{[]string{"--call-timeout", "2h"}, int(calltimeout.Max / time.Second)},
	} {
		var out, errb bytes.Buffer
		args := append([]string{"explore", "--purpose", "p", "--criteria", "c", "--dry-run", "--json"}, tc.args...)
		if code := Run(args, &out, &errb); code != 0 {
			t.Fatalf("%v: exit %d, stderr %s", tc.args, code, errb.String())
		}
		var res struct {
			CallTimeoutSeconds int `json:"callTimeoutSeconds"`
			Shape              struct {
				CallTimeoutSeconds int `json:"callTimeoutSeconds"`
			} `json:"shape"`
		}
		if err := json.Unmarshal(out.Bytes(), &res); err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		if res.Shape.CallTimeoutSeconds != tc.want || res.CallTimeoutSeconds != tc.want {
			t.Errorf("%v: shape %d, result %d, want %d", tc.args, res.Shape.CallTimeoutSeconds, res.CallTimeoutSeconds, tc.want)
		}
	}
}

// The MCP and ACP servers build a registry per run, at that run's per-call limit, from the launch set.
func TestLaunchRegistry_BuildsAtTheRequestedCallTimeout(t *testing.T) {
	names := make([]string, 0, len(shell.Recipes()))
	for n := range shell.Recipes() {
		names = append(names, n)
	}
	if len(names) == 0 {
		t.Skip("modelcall ships no shell recipe")
	}
	sort.Strings(names)
	name := names[0]
	set := launchflags.NewSet(launchflags.Adapter{Name: name, Source: launchflags.SourceFlag})
	build, err := launchRegistry(set)
	if err != nil {
		t.Fatalf("launchRegistry: %v", err)
	}
	for _, d := range []time.Duration{calltimeout.Default, 90 * time.Minute} {
		sa, ok := build(d)[name].(*shell.Adapter)
		if !ok || sa.Timeout != d {
			t.Errorf("build(%v)[%q] = %T, want a shell adapter with that timeout", d, name, build(d)[name])
		}
	}
}
