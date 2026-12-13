package mcp

import (
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/review/engine/runview"
)

// The fields the projection schema advertises for a merged or written finding reach the MCP response.
func TestFindingMaps_CarriesAlsoReportedAndRemediation(t *testing.T) {
	view := runview.View{Findings: []runview.Finding{
		{Fingerprint: "sha1:x", ID: "F1", AlsoReported: []string{"B"}, Remediation: "marker"},
		{Fingerprint: "sha1:y", ID: "F2"},
	}}
	rows, _ := findingMaps(view)
	if got, _ := rows[0]["alsoReported"].([]string); len(got) != 1 || got[0] != "B" {
		t.Errorf("alsoReported = %v", rows[0]["alsoReported"])
	}
	if rows[0]["remediation"] != "marker" {
		t.Errorf("remediation = %v", rows[0]["remediation"])
	}
	if _, ok := rows[1]["alsoReported"]; ok {
		t.Errorf("an empty list is omitted, got %v", rows[1])
	}
	if _, ok := rows[1]["remediation"]; ok {
		t.Errorf("an empty remediation is omitted, got %v", rows[1])
	}
}
