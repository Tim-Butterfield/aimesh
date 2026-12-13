package manager

import (
	"fmt"
	"sort"
	"strings"

	"github.com/Tim-Butterfield/aimesh/internal/adapterinfo"
	"github.com/Tim-Butterfield/aimesh/internal/config/adapterlocations"

	"github.com/Tim-Butterfield/aimesh/internal/httpident"
	"github.com/Tim-Butterfield/aimesh/internal/identity"
	"github.com/Tim-Butterfield/modelcall/httpapi"
	"github.com/Tim-Butterfield/modelcall/shell"

	"github.com/Tim-Butterfield/aimesh/internal/explore/registry"
	"github.com/Tim-Butterfield/aimesh/internal/explore/roster"
)

// This file holds read-only views of the roster and adapter configuration, returned as plain DTOs.

// ExplorerViewDTO describes one explorer slot.
type ExplorerViewDTO struct {
	Index          int    `json:"index"`
	Adapter        string `json:"adapter"`
	AdapterDisplay string `json:"adapterDisplay"`
	Model          string `json:"model"`
	Effort         string `json:"effort"`
}

// CollatorViewDTO describes the collator slot.
type CollatorViewDTO struct {
	Adapter        string `json:"adapter"`
	AdapterDisplay string `json:"adapterDisplay"`
	Model          string `json:"model"`
	Effort         string `json:"effort"`
}

// RosterViewDTO describes the default profile's roster.
type RosterViewDTO struct {
	Explorers []ExplorerViewDTO `json:"explorers"`
	Collator  CollatorViewDTO   `json:"collator"`
	// Canonicalizers is empty, meaning the host derives them, or exactly two.
	Canonicalizers []ExplorerViewDTO `json:"canonicalizers"`
}

// AdapterUseDTO names a roster slot that uses an adapter: Ref is the slot key (such as "explorer-0") and
// Role its label (such as "explorer 1").
type AdapterUseDTO struct {
	Ref  string `json:"ref"`
	Role string `json:"role"`
}

// AdapterViewDTO describes one adapter. Its JSON shape matches the review domain's adapter view.
type AdapterViewDTO struct {
	Name            string          `json:"name"`        // stable key
	DisplayName     string          `json:"displayName"` // product name for display
	Provider        string          `json:"provider,omitempty"`
	Implemented     bool            `json:"implemented"` // a shell or hosted-API recipe, a configured ACP instance, or `fake`
	Configured      bool            `json:"configured"`  // `fake`, a recorded path, an ACP instance, or a hosted API whose key is set
	Used            bool            `json:"used"`        // referenced by at least one roster slot
	UsedBy          []AdapterUseDTO `json:"usedBy"`
	Path            string          `json:"path,omitempty"`
	ModelIdentity   string          `json:"modelIdentity,omitempty"`
	SpecOnly        bool            `json:"specOnly"` // never verified against the real CLI
	RemovableConfig bool            `json:"removableConfig"`
	IsACP           bool            `json:"isAcp"`
	IsHTTP          bool            `json:"isHttp"` // a hosted API reached over HTTP: no binary, a key in the environment
	ACPArgs         []string        `json:"acpArgs,omitempty"`
}

// specOnlyAdapters lists shell recipes not yet verified against their real CLI; they are refused. Every
// shipped recipe is verified (see docs/adapters.md), so the set is empty. Add a new unverified recipe here.
var specOnlyAdapters = map[string]bool{}

// adapterDisplay returns an adapter's label: an ACP instance's configured title (or "ACP: <name>"),
// else adapterinfo.Display.
func (m *Manager) adapterDisplay(name string) string {
	if _, ok := m.acpInstances[name]; ok {
		if t := m.acpTitle(name); t != "" {
			return t
		}
		return "ACP: " + name
	}
	return adapterinfo.Display(name)
}

// acpTitle returns an ACP instance's title from the shared adapters.yaml, or "" if unavailable.
func (m *Manager) acpTitle(name string) string {
	loc, err := adapterlocations.Load(m.sharedPath)
	if err != nil {
		return ""
	}
	if inst, ok := loc.ACPAdapters[name]; ok {
		return strings.TrimSpace(inst.Title)
	}
	return ""
}

// RosterView returns the default profile's roster.
func (m *Manager) RosterView() RosterViewDTO {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := RosterViewDTO{
		Explorers:      make([]ExplorerViewDTO, 0, len(m.roster.Explorers)),
		Canonicalizers: make([]ExplorerViewDTO, 0, len(m.roster.Canonicalizers)),
	}
	for i, e := range m.roster.Explorers {
		out.Explorers = append(out.Explorers, ExplorerViewDTO{
			Index: i, Adapter: e.Adapter, AdapterDisplay: m.adapterDisplay(e.Adapter), Model: e.Model, Effort: e.Effort,
		})
	}
	for i, cz := range m.roster.Canonicalizers {
		out.Canonicalizers = append(out.Canonicalizers, ExplorerViewDTO{
			Index: i, Adapter: cz.Adapter, AdapterDisplay: m.adapterDisplay(cz.Adapter), Model: cz.Model, Effort: cz.Effort,
		})
	}
	c := m.roster.Collator
	out.Collator = CollatorViewDTO{
		Adapter: c.Adapter, AdapterDisplay: m.adapterDisplay(c.Adapter), Model: c.Model, Effort: c.Effort,
	}
	return out
}

// adapterUsageLocked maps each adapter name to the roster slots that use it: explorers in order, the
// collator, then canonicalizers. The caller holds m.mu.
func (m *Manager) adapterUsageLocked() map[string][]AdapterUseDTO {
	uses := map[string][]AdapterUseDTO{}
	for i, e := range m.roster.Explorers {
		if e.Adapter != "" {
			uses[e.Adapter] = append(uses[e.Adapter], AdapterUseDTO{Ref: fmt.Sprintf("explorer-%d", i), Role: fmt.Sprintf("explorer %d", i+1)})
		}
	}
	if c := m.roster.Collator.Adapter; c != "" {
		uses[c] = append(uses[c], AdapterUseDTO{Ref: "collator", Role: "collator"})
	}
	// Canonicalizers count as uses, so an adapter used only for canonicalization cannot be removed.
	for i, cz := range m.roster.Canonicalizers {
		if cz.Adapter != "" {
			uses[cz.Adapter] = append(uses[cz.Adapter], AdapterUseDTO{
				Ref: fmt.Sprintf("canonicalizer-%d", i), Role: fmt.Sprintf("canonicalizer %s", string(rune('a'+i))),
			})
		}
	}
	return uses
}

// removalUsageLocked returns the slots that block removing an adapter: the default profile's slots, as
// adapterUsageLocked reports them, then one entry for each other profile that names it, sorted by
// profile name. The caller holds m.mu.
func (m *Manager) removalUsageLocked(name string) []AdapterUseDTO {
	uses := m.adapterUsageLocked()[name]
	var others []string
	for pname, p := range m.profiles.Profiles {
		if pname == m.profiles.DefaultProfile {
			continue
		}
		r := p.Roster()
		named := r.Collator.Adapter == name
		for _, e := range append(append([]roster.Explorer(nil), r.Explorers...), r.Canonicalizers...) {
			named = named || e.Adapter == name
		}
		if named {
			others = append(others, pname)
		}
	}
	sort.Strings(others)
	for _, pname := range others {
		uses = append(uses, AdapterUseDTO{Ref: "profile-" + pname, Role: "profile " + pname})
	}
	return uses
}

// userLayerAdaptersLocked returns the adapters with a saved path in the user-scope adapters.yaml, the only
// layer removal can clear. An unreadable file yields none.
func (m *Manager) userLayerAdaptersLocked() map[string]bool {
	out := map[string]bool{}
	if loc, err := adapterlocations.Load(m.sharedPath); err == nil {
		for n, e := range loc.Adapters {
			if e.Path != nil {
				out[n] = true
			}
		}
	}
	return out
}

// AdapterViews returns every shell and hosted-API recipe and configured ACP instance, sorted by name.
// The `fake` test adapter is not listed.
func (m *Manager) AdapterViews() []AdapterViewDTO {
	m.mu.Lock()
	defer m.mu.Unlock()

	usage := m.adapterUsageLocked()
	userLayer := m.userLayerAdaptersLocked()
	recipes := shell.Recipes()

	nameSet := map[string]bool{}
	for n := range recipes {
		nameSet[n] = true
	}
	for _, n := range httpapi.Names() {
		nameSet[n] = true
	}
	for n := range m.acpInstances {
		nameSet[n] = true
	}
	names := make([]string, 0, len(nameSet))
	for n := range nameSet {
		names = append(names, n)
	}
	sort.Strings(names)

	out := make([]AdapterViewDTO, 0, len(names))
	for _, name := range names {
		inst, isACP := m.acpInstances[name]
		recipe, isRecipe := recipes[name]
		hosted, isHTTP := httpapi.Recipes()[name]
		isFake := name == registry.FakeAdapter

		v := AdapterViewDTO{
			Name:            name,
			DisplayName:     m.adapterDisplay(name),
			Provider:        adapterinfo.Provider(name),
			Implemented:     isRecipe || isHTTP || isACP || isFake,
			IsHTTP:          isHTTP,
			Used:            len(usage[name]) > 0,
			UsedBy:          usage[name],
			SpecOnly:        specOnlyAdapters[name],
			IsACP:           isACP,
			RemovableConfig: !isFake && (userLayer[name] || isACP),
		}
		switch {
		case isFake:
			v.Configured = true
		case isACP:
			v.Configured = true
			v.Path = inst.Path
			v.ACPArgs = inst.Args
			v.ModelIdentity = string(acpEvidence)
		case isRecipe:
			p, hasPath := m.adapterPaths[name]
			v.Configured = hasPath
			v.Path = p
			v.ModelIdentity = string(identity.TierOf(recipe.Evidence))
		case isHTTP:
			// A hosted API has no path; it is configured when its key is set.
			v.Configured, _ = httpapi.New(hosted, 0, httpident.Options()...).Available()
			v.ModelIdentity = string(identity.TierOf(hosted.Evidence))
		}
		out = append(out, v)
	}
	return out
}

// acpEvidence is the identity-evidence tier an ACP adapter records when it selects the requested
// model: the agent accepted the selection.
const acpEvidence = identity.TierInvocationTag
