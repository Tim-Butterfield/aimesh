package config

import (
	"maps"
	"slices"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/identity"
	"github.com/Tim-Butterfield/aimesh/internal/review"
)

// A request composed on a surface that reads no saved configuration passes every seat's model string to
// the adapter verbatim — even one that happens to match a catalog key, which must not be rewritten to the
// catalog's model argument.
func TestComposedRoles_ModelMatchingACatalogKeyPassesThroughVerbatim(t *testing.T) {
	c := Default()
	// Sorted, so every run picks the same pair; devin-cli is excluded because its identifiers follow
	// their own effort rules (covered by the Devin tests).
	var key, adapter string
	for _, k := range slices.Sorted(maps.Keys(c.ModelCatalog)) {
		entry := c.ModelCatalog[k]
		for _, a := range slices.Sorted(maps.Keys(entry.Adapters)) {
			if am := entry.Adapters[a]; a != identity.DevinAdapter && am.ModelArg != "" && am.ModelArg != k {
				key, adapter = k, a
				break
			}
		}
		if key != "" {
			break
		}
	}
	if key == "" {
		t.Skip("the shipped catalog has no key whose model argument differs from the key")
	}
	seat := review.SeatSpec{Adapter: adapter, Model: key}
	plan, err := c.Resolve(ResolveRequest{
		Surface: "mcp", Mode: review.ModeReport,
		ReviewerPanel: []review.SeatSpec{seat},
		ComposedRoles: map[review.Role]review.SeatSpec{review.RoleAuthorRemediator: seat},
	})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	for role, lane := range plan.Lanes {
		if string(lane.ModelArg) != key || !lane.ModelPassThrough {
			t.Errorf("%s: modelArg = %q passThrough=%v, want %q passed through verbatim", role, lane.ModelArg, lane.ModelPassThrough, key)
		}
	}
}

// devin-cli carries reasoning effort inside its model identifier, so a verbatim identifier cannot also
// take a separate effort. The seat is refused rather than resolved with the effort silently dropped.
func TestComposedRoles_DevinEffortBesideAVerbatimModelIsRefused(t *testing.T) {
	// The slug alone resolves (see the test below), so the effort beside it is the only reason left.
	seat := review.SeatSpec{Adapter: "devin-cli", Model: "claude-opus-4-8-medium", Effort: "high"}
	_, err := Default().Resolve(ResolveRequest{
		Surface: "mcp", Mode: review.ModeReport,
		ReviewerPanel: []review.SeatSpec{seat},
		ComposedRoles: map[review.Role]review.SeatSpec{review.RoleAuthorRemediator: seat},
	})
	if got := fault.ReasonOf(err); got != "lane_effort_not_separable" {
		t.Fatalf("a devin-cli seat naming both a verbatim model and an effort: reason = %q (err %v), want lane_effort_not_separable", got, err)
	}
}

// A verbatim devin-cli seat follows the same rule as a CLI-composed one: a display name takes a separate
// effort (the adapter renders the slug), while a slug alone carries its own.
func TestComposedRoles_DevinDisplayNameWithEffortResolvesVerbatim(t *testing.T) {
	for _, seat := range []review.SeatSpec{
		{Adapter: "devin-cli", Model: "Claude Opus 4.8", Effort: "medium"},
		{Adapter: "devin-cli", Model: "claude-opus-4-8-medium"},
	} {
		plan, err := Default().Resolve(ResolveRequest{
			Surface: "mcp", Mode: review.ModeReport,
			ReviewerPanel: []review.SeatSpec{seat},
			ComposedRoles: map[review.Role]review.SeatSpec{review.RoleAuthorRemediator: seat},
		})
		if err != nil {
			t.Errorf("verbatim devin seat %q effort %q must resolve: %v", seat.Model, seat.Effort, err)
			continue
		}
		// Both roles keep the model exactly as given, its effort, and the pass-through mark.
		for _, role := range []review.Role{review.RoleReviewer, review.RoleAuthorRemediator} {
			lane, ok := plan.Lanes[role]
			if !ok {
				t.Errorf("seat %q: no %s lane in the plan", seat.Model, role)
				continue
			}
			if string(lane.ModelArg) != seat.Model || lane.Effort != seat.Effort || !lane.ModelPassThrough {
				t.Errorf("seat %q effort %q: %s lane = modelArg %q effort %q passThrough %v, want it verbatim",
					seat.Model, seat.Effort, role, lane.ModelArg, lane.Effort, lane.ModelPassThrough)
			}
		}
	}
}
