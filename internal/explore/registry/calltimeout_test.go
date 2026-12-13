package registry

import (
	"sort"
	"testing"
	"time"

	"github.com/Tim-Butterfield/modelcall/acpagent"
	"github.com/Tim-Butterfield/modelcall/httpapi"
	"github.com/Tim-Butterfield/modelcall/shell"

	"github.com/Tim-Butterfield/aimesh/internal/explore/roster"
)

// firstKey returns the alphabetically first key of m, so the test names a shipped adapter without
// hardcoding one.
func firstKey[V any](t *testing.T, m map[string]V) string {
	t.Helper()
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	if len(keys) == 0 {
		t.Skip("modelcall ships no adapter of this kind")
	}
	sort.Strings(keys)
	return keys[0]
}

// The per-call limit Build is given reaches every kind of adapter it builds: modelcall's Call carries no
// timeout, so the adapter's own Timeout is the only place the limit can take effect.
func TestBuild_CallTimeoutReachesAdapters(t *testing.T) {
	shellName := firstKey(t, shell.Recipes())
	httpName := firstKey(t, httpapi.Recipes())
	plan := planOf(t, roster.Roster{
		Explorers: []roster.Explorer{
			{Adapter: shellName, Model: "m1"},
			{Adapter: httpName, Model: "m2"},
		},
		Collator: roster.Collator{Adapter: "my-acp-agent", Model: "mc"},
	})
	insts := map[string]acpagent.Instance{"my-acp-agent": {Name: "my-acp-agent", Detect: "my-agent"}}
	const limit = 47 * time.Minute
	reg, unknown := Build(plan, nil, insts, limit)
	if len(unknown) != 0 {
		t.Fatalf("unexpected unknown adapters: %v", unknown)
	}
	if sa, ok := reg[shellName].(*shell.Adapter); !ok || sa.Timeout != limit {
		t.Errorf("shell adapter %q: %T timeout %v, want %v", shellName, reg[shellName], timeoutOf(reg[shellName]), limit)
	}
	if ha, ok := reg[httpName].(*httpapi.Adapter); !ok || ha.Timeout != limit {
		t.Errorf("HTTP adapter %q: %T, want *httpapi.Adapter with timeout %v", httpName, reg[httpName], limit)
	}
	if aa, ok := reg["my-acp-agent"].(*acpagent.Adapter); !ok || aa.Timeout != limit {
		t.Errorf("ACP adapter: %T, want *acpagent.Adapter with timeout %v", reg["my-acp-agent"], limit)
	}
}

// timeoutOf reports a shell adapter's timeout for a failure message.
func timeoutOf(a any) time.Duration {
	if sa, ok := a.(*shell.Adapter); ok {
		return sa.Timeout
	}
	return 0
}
