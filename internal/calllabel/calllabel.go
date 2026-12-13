// Package calllabel carries aimesh's role and phase labels for one model call on its context. The
// labels are audit and test metadata only; no adapter reads them.
package calllabel

import "context"

type key struct{}

type labels struct{ role, phase string }

// With returns a context labelled with the call's role and phase.
func With(ctx context.Context, role, phase string) context.Context {
	return context.WithValue(ctx, key{}, labels{role: role, phase: phase})
}

// Role returns the role label set by With, or "".
func Role(ctx context.Context) string {
	l, _ := ctx.Value(key{}).(labels)
	return l.role
}

// Phase returns the phase label set by With, or "".
func Phase(ctx context.Context) string {
	l, _ := ctx.Value(key{}).(labels)
	return l.phase
}
