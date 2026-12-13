package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/explore/pipeline"
	"github.com/Tim-Butterfield/aimesh/internal/explore/schema"
)

// The human summary discloses every explorer call whose identity was not verified, with its round, as the
// MCP and ACP results do.
func TestPrintSummary_DisclosesExplorerIdentityCaveats(t *testing.T) {
	var b bytes.Buffer
	printSummary(&b, pipeline.Result{Envelopes: []schema.Envelope{
		{Identity: schema.ExplorerIdentity{Adapter: "a", Model: "verified-one"}, IdentityStatus: schema.IdentityVerified},
		{Identity: schema.ExplorerIdentity{Adapter: "b", Model: "weak-one"}, IdentityStatus: schema.IdentityUnknown, IdentityCaveat: "no evidence"},
	}})
	out := b.String()
	if !strings.Contains(out, "identity not verified") || !strings.Contains(out, "weak-one") || !strings.Contains(out, "round 1") {
		t.Errorf("summary does not disclose the unverified explorer:\n%s", out)
	}
	if strings.Contains(out, "verified-one") {
		t.Errorf("summary flags a verified explorer:\n%s", out)
	}
}
