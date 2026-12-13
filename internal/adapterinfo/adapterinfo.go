// Package adapterinfo describes the adapters modelcall ships, for both application domains: which
// names exist and how to label them. Everything is derived from modelcall's shell and hosted-API
// registries, so an adapter added to modelcall is selectable and labeled here with no change to aimesh.
// The override tables hold only the labels the registries cannot supply.
package adapterinfo

import (
	"slices"
	"sort"
	"strings"

	"github.com/Tim-Butterfield/modelcall/httpapi"
	"github.com/Tim-Butterfield/modelcall/shell"
)

// displayOverrides are product names the derived label gets wrong.
var displayOverrides = map[string]string{
	"agy-cli": "Antigravity",
}

// providerOverrides are provider names where a recipe's egress destination does not read as one.
var providerOverrides = map[string]string{
	"agy-cli":   "Google",
	"devin-cli": "Cognition",
}

// Shipped returns the name of every shell and hosted-API recipe modelcall ships, sorted.
func Shipped() []string {
	var names []string
	for name := range shell.Recipes() {
		names = append(names, name)
	}
	names = append(names, httpapi.Names()...)
	sort.Strings(names)
	return names
}

// IsShipped reports whether name is a shell or hosted-API recipe modelcall ships.
func IsShipped(name string) bool {
	return slices.Contains(Shipped(), name)
}

// Display returns the product name for an adapter key: an override, else a hosted-API recipe's title,
// else the key split on hyphens and underscores with a trailing `cli` segment dropped and each word
// capitalized. The `cli` segment distinguishes a terminal binary from a desktop app and is not part of
// the product name; the only segment is never dropped.
func Display(key string) string {
	if d, ok := displayOverrides[key]; ok {
		return d
	}
	if r, ok := httpapi.Recipes()[key]; ok && strings.TrimSpace(r.Title) != "" {
		return r.Title
	}
	return TitleCaseKey(key)
}

// TitleCaseKey renders an adapter key as words: split on hyphens and underscores, a trailing `cli`
// segment dropped unless it is the only one, each word capitalized.
func TitleCaseKey(key string) string {
	if key == "" {
		return ""
	}
	words := strings.FieldsFunc(key, func(r rune) bool { return r == '-' || r == '_' })
	if len(words) > 1 && strings.EqualFold(words[len(words)-1], "cli") {
		words = words[:len(words)-1]
	}
	for i, w := range words {
		if w != "" {
			words[i] = strings.ToUpper(w[:1]) + w[1:]
		}
	}
	return strings.Join(words, " ")
}

// Provider returns the provider name for a shipped recipe, for display only: an override, else the
// recipe's egress destination when content leaves the machine. It is empty for a local adapter and
// for a name modelcall does not ship.
func Provider(key string) string {
	if p, ok := providerOverrides[key]; ok {
		return p
	}
	e, ok := shell.EgressFor(key)
	if !ok {
		e, ok = httpapi.EgressFor(key)
	}
	if !ok || e.Local {
		return ""
	}
	return e.Destination
}
