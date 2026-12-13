// Package doctor performs local readiness checks for review: config layers, adapter availability
// and profile resolvability. It makes no model call unless the deep probe is requested.
package doctor

import (
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"sort"
	"strings"

	mdoctor "github.com/Tim-Butterfield/aimesh/internal/doctor"
	"github.com/Tim-Butterfield/aimesh/internal/fake"
	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/access/config"
	"github.com/Tim-Butterfield/modelcall"
)

// Check and Report re-export internal/doctor's result types.
type (
	Check  = mdoctor.Check
	Report = mdoctor.Report
)

// Input is what doctor needs for static checks.
type Input struct {
	Config      config.Config
	Layers      config.Layers                // which config layers were discovered/loaded
	Adapters    map[string]modelcall.Adapter // registered adapters (fake + shell recipes)
	ArtifactDir string
	Workspace   string // optional path under review
	Profile     string // optional: also check this profile's readiness (e.g. fully-local-ollama)
	// Resolved is the plan the caller already resolved for Profile, when it has one, so readiness is
	// judged against the lanes that will run, including `--set` overrides and a composed panel. A
	// standalone `doctor` leaves it nil and checks the profile.
	Resolved *review.RunPlan
	// ResolvedSeats is the resolved reviewer panel for Resolved. Lanes[reviewer] is only seat 1, so
	// the other seats' adapters are checked from here.
	ResolvedSeats []review.LaneResolution
	Probe         bool // run a no-model binary probe of the selected profile's adapters
	// ProbeDeep additionally makes one real, bounded model call per required adapter in a throwaway
	// directory. It spends tokens, so it is separate from the free Probe, which it implies.
	ProbeDeep bool
	// Ctx bounds the probes; nil means context.Background().
	Ctx context.Context
}

// layerDetail describes a config layer for doctor output.
func layerDetail(path string, loaded bool, fallback string) string {
	if loaded && path != "" {
		return "loaded: " + path
	}
	if path != "" {
		return "absent: " + path
	}
	return "absent: " + fallback
}

// Run executes the static checks.
func Run(in Input) Report {
	var r Report
	add := func(name string, ok bool, detail string) {
		r.Checks = append(r.Checks, Check{Name: name, OK: ok, Detail: detail})
	}

	// Config layers, lowest precedence first. These checks are informational and always OK.
	add("config: shipped defaults loaded", true, "built-in seed (defaultProfile=default)")
	add("config: user/global config", true, layerDetail(in.Layers.UserPath, in.Layers.UserLoaded, "~/.aimesh/review/config.yaml"))
	add("config: project config (optional)", true, layerDetail(in.Layers.ProjectPath, in.Layers.ProjectLoaded, "<repo-root>/.aimesh/review/config.yaml"))
	if in.Layers.ExplicitPath != "" {
		add("config: --config override", true, layerDetail(in.Layers.ExplicitPath, in.Layers.ExplicitLoaded, in.Layers.ExplicitPath))
	}

	// Shared adapter-location layers (`.aimesh/adapters.yaml`), also informational.
	add("adapters: user shared locations", true, layerDetail(in.Layers.SharedUserPath, in.Layers.SharedUserLoaded, "~/.aimesh/adapters.yaml"))
	if in.Layers.SharedProjectHasRoot {
		add("adapters: project shared locations", true, layerDetail(in.Layers.SharedProjectPath, in.Layers.SharedProjectLoaded, in.Layers.SharedProjectPath))
	}
	// A saved path overridden by a higher layer is the documented precedence (user < project), so it is
	// informational; it is reported because the user may think the lower layer's path is active.
	if len(in.Layers.AdapterPathShadowed) > 0 {
		parts := make([]string, 0, len(in.Layers.AdapterPathShadowed))
		for _, name := range in.Layers.AdapterPathShadowed {
			if src := in.Layers.AdapterPathSource[name]; src != "" {
				parts = append(parts, name+" (effective: "+src+")")
			} else {
				parts = append(parts, name)
			}
		}
		add("adapters: shadowed saved paths", true,
			fmt.Sprintf("a higher layer overrides a lower layer's saved path for: %s (`aimesh review list` shows the effective path)", strings.Join(parts, ", ")))
	}
	// A config-defined `<name>-default` entry wins over the one an ACP instance would synthesize; it is
	// informational, since the user wrote it, but the instance's validated model is then not the default.
	if len(in.Layers.ACPCatalogKept) > 0 {
		add("adapters: ACP default models", true,
			fmt.Sprintf("kept the configured catalog entr(y/ies) %s instead of the ACP instance's validated model", strings.Join(in.Layers.ACPCatalogKept, ", ")))
	}

	// The count excludes hidden profiles; readiness still uses the full map.
	visibleProfiles := 0
	for name := range in.Config.Profiles {
		if !config.IsHiddenProfile(name) {
			visibleProfiles++
		}
	}
	add("config: profiles present", len(in.Config.Profiles) > 0,
		fmt.Sprintf("%d profile(s)", visibleProfiles))
	add("config: model catalog present", len(in.Config.ModelCatalog) > 0,
		fmt.Sprintf("%d catalog entr(y/ies)", len(in.Config.ModelCatalog)))

	defProf := in.Config.DefaultProfile
	_, hasDef := in.Config.Profiles[defProf]
	add("config: default profile resolvable", defProf == "" || hasDef,
		fmt.Sprintf("defaultProfile=%q", defProf))

	// Only the target profile's adapters are required, so an unrelated profile never fails a run's
	// preflight. Other adapters are reported without failing doctor.
	target := in.Profile
	if target == "" {
		target = in.Config.DefaultProfile
	}
	profilesToCheck := dedupNonEmpty(target)
	// Resolution consults current availability exactly as a run does, so a lane that falls back along
	// its adapterPreference lands on the adapter a run would call.
	available := make(map[string]bool, len(in.Adapters))
	for name, a := range in.Adapters {
		ok, _ := a.Available()
		available[name] = ok
	}
	resolved := map[string]resolvedProfile{}
	required := map[string]bool{}
	for _, pn := range profilesToCheck {
		rp := resolveProfile(in, pn, pn == target, available)
		resolved[pn] = rp
		// The adapters a resolved profile will call are the required ones. A run's preflight passes its
		// resolved plan, whose `--set` overrides and composed panel may replace the profile's lanes.
		if rp.err == nil {
			for a := range resolvedAdapters(rp.plan, rp.seats) {
				required[a] = true
			}
			continue
		}
		for a := range profileAdapters(in.Config, pn) {
			required[a] = true
		}
	}

	// The internal `fake` adapter is listed only under the test gate.
	names := sortedAdapterNames(in.Config.Adapters)
	if !fake.Enabled() {
		names = slices.DeleteFunc(names, func(n string) bool { return n == "fake" })
	}
	r.Checks = append(r.Checks, mdoctor.AdapterAvailability(in.Adapters, names, required)...)

	// Profile readiness: each profile resolves and its lane adapters are available. The resolved
	// lanes also supply the deep probe's model arguments.
	var deepSeats []mdoctor.DeepSeat
	// Lanes[reviewer] aliases panel seat 1, so the same seat is met twice; each distinct call is probed once.
	seenDeep := map[mdoctor.DeepSeat]bool{}
	for _, pn := range profilesToCheck {
		rp := resolved[pn]
		if rp.err != nil {
			add("profile: "+pn+" ready", false, rp.err.Error())
			continue
		}
		lanes := append([]review.LaneResolution{}, rp.seats...)
		for _, lane := range rp.plan.Lanes {
			lanes = append(lanes, lane)
		}
		// Every unavailable adapter is named, and an adapter with no runnable registration counts as
		// unavailable: a run could not call it either.
		missing := map[string]string{}
		for _, lane := range lanes {
			if lane.Adapter == "" {
				continue
			}
			if ds := (mdoctor.DeepSeat{Adapter: lane.Adapter, ModelArg: string(lane.ModelArg), Effort: lane.Effort}); !seenDeep[ds] {
				seenDeep[ds] = true
				deepSeats = append(deepSeats, ds)
			}
			if _, ok := in.Adapters[lane.Adapter]; !ok {
				missing[lane.Adapter] = lane.Adapter + " (not registered)"
			} else if !available[lane.Adapter] {
				missing[lane.Adapter] = lane.Adapter
			}
		}
		if len(missing) > 0 {
			names := make([]string, 0, len(missing))
			for _, k := range slices.Sorted(maps.Keys(missing)) {
				names = append(names, missing[k])
			}
			add("profile: "+pn+" ready", false, "requires unavailable adapter(s) "+strings.Join(names, ", "))
		} else {
			add("profile: "+pn+" ready", true, "lanes resolvable + adapters available")
		}
	}

	// The free binary probe runs before the deep probe, so a missing binary is reported before any
	// spend.
	if in.Probe || in.ProbeDeep {
		ctx := in.Ctx
		if ctx == nil {
			ctx = context.Background()
		}
		r.Checks = append(r.Checks, mdoctor.ProbeAdapters(ctx, in.Adapters, names, required)...)
		if in.ProbeDeep {
			r.Checks = append(r.Checks, mdoctor.ProbeAdaptersDeep(ctx, in.Adapters, deepSeats)...)
		}
	}

	add("artifact dir writable", mdoctor.WritableDir(in.ArtifactDir), in.ArtifactDir)

	if in.Workspace != "" {
		_, err := os.Stat(in.Workspace)
		add("workspace path exists", err == nil, in.Workspace)
	}

	r.Finalize()
	return r
}

// resolvedProfile is one profile's resolution: its plan and every reviewer seat (the plan's reviewer
// lane aliases only the first), or the error that stopped it.
type resolvedProfile struct {
	plan  review.RunPlan
	seats []review.LaneResolution
	err   error
}

// resolveProfile resolves a profile against current availability. The caller's resolved plan wins for
// the target profile, keeping its overrides and composed panel, less the lanes its mode skips (a
// report run never calls the remediation worker). A profile resolved here has no mode yet and keeps
// every lane, since a write run may use it.
func resolveProfile(in Input, pn string, isTarget bool, available map[string]bool) resolvedProfile {
	if in.Resolved != nil && isTarget {
		plan := *in.Resolved
		if plan.Mode == review.ModeReport {
			if _, ok := plan.Lanes[review.RoleRemediationWorker]; ok {
				plan.Lanes = maps.Clone(plan.Lanes)
				delete(plan.Lanes, review.RoleRemediationWorker)
			}
		}
		return resolvedProfile{plan: plan, seats: in.ResolvedSeats}
	}
	rreq := config.ResolveRequest{Profile: pn, Surface: "cli", Available: available}
	plan, err := in.Config.Resolve(rreq)
	if err != nil {
		return resolvedProfile{err: err}
	}
	seats, err := in.Config.ResolvePanel(rreq)
	if err != nil {
		return resolvedProfile{err: err}
	}
	return resolvedProfile{plan: plan, seats: seats}
}

// resolvedAdapters lists the adapters a resolved plan's lanes and reviewer seats name.
func resolvedAdapters(plan review.RunPlan, seats []review.LaneResolution) map[string]bool {
	out := map[string]bool{}
	for _, lane := range plan.Lanes {
		if lane.Adapter != "" {
			out[lane.Adapter] = true
		}
	}
	for _, seat := range seats {
		if seat.Adapter != "" {
			out[seat.Adapter] = true
		}
	}
	return out
}

// profileAdapters lists the adapters a profile's lanes and reviewer seats name.
func profileAdapters(cfg config.Config, prof string) map[string]bool {
	out := map[string]bool{}
	p, ok := cfg.Profiles[prof]
	if !ok {
		return out
	}
	for _, lane := range p.Lanes {
		if lane.Adapter != "" {
			out[lane.Adapter] = true
		}
	}
	for _, seat := range p.ReviewerSeats() {
		if seat.Adapter != "" {
			out[seat.Adapter] = true
		}
	}
	return out
}

func dedupNonEmpty(names ...string) []string {
	seen := map[string]bool{}
	var out []string
	for _, n := range names {
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	return out
}

func sortedAdapterNames(m map[string]config.Adapter) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}
