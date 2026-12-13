package evidence

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/explore/mode"
	"github.com/Tim-Butterfield/aimesh/internal/explore/schema"
)

// rewriteJSON decodes a run-directory artifact, lets edit change it, and writes it back.
func rewriteJSON[T any](t *testing.T, dir, name string, edit func(*T)) {
	t.Helper()
	path := filepath.Join(dir, name)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	var v T
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	edit(&v)
	out, _ := json.MarshalIndent(v, "", "  ")
	if err := os.WriteFile(path, out, 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

// TestExport_RecordsPanelAndEveryCallVerdict: a run with no governance report still exports its frozen
// panel, and the canonicalizer and collator calls carry their identity verdicts.
func TestExport_RecordsPanelAndEveryCallVerdict(t *testing.T) {
	mapDir := capturedRun(t, schema.RawTask{Purpose: "pick a store", Criteria: []string{"operability"}, Mode: mode.Map})
	out := filepath.Join(t.TempDir(), "map.db")
	if _, err := Export(mapDir, out, Options{}); err != nil {
		t.Fatalf("export map: %v", err)
	}
	db := openDB(t, out)
	if got := scalar[int](t, db, `SELECT panel_selected FROM explorations`); got != 3 {
		t.Errorf("a map run must export its frozen panel of 3, got panel_selected=%d", got)
	}
	if got := scalar[int](t, db, `SELECT quorum FROM explorations`); got < 2 {
		t.Errorf("a map run must export its frozen quorum, got %d", got)
	}
	if got := scalar[int](t, db, `SELECT COUNT(*) FROM panel_members`); got != 3 {
		t.Errorf("a map run must export its panel members, got %d", got)
	}
	if got := scalar[int](t, db, `SELECT COUNT(*) FROM identity_records WHERE call_id='call:collate' AND status != ''`); got != 1 {
		t.Errorf("the collate call must carry its identity verdict, got %d record(s)", got)
	}

	shortDir := capturedRun(t, shortlistTask())
	out2 := filepath.Join(t.TempDir(), "shortlist.db")
	if _, err := Export(shortDir, out2, Options{}); err != nil {
		t.Fatalf("export shortlist: %v", err)
	}
	db2 := openDB(t, out2)
	if got := scalar[int](t, db2, `SELECT COUNT(*) FROM calls c JOIN identity_records i USING (exploration_id, call_id)
		WHERE c.role='canonicalizer' AND c.phase='canonicalize'`); got < 2 {
		t.Errorf("both dual canonicalizer calls must export with identity records, got %d", got)
	}
}

// TestExport_ConfirmationSilenceRejectionsAndAlternatives: absences, rejected challenges, identity caveats,
// raisers and alternative partitions recorded in confirmation.json reach the database.
func TestExport_ConfirmationSilenceRejectionsAndAlternatives(t *testing.T) {
	dir := capturedRun(t, shortlistTask())
	rewriteJSON(t, dir, fileConfirmation, func(c *map[string]any) {
		who := map[string]any{"adapter": "explorer-A", "model": "model-A", "effort": "high"}
		(*c)["absent"] = []any{map[string]any{"explorer": who, "reason": "timed out"}}
		(*c)["rejected"] = []any{map[string]any{
			"challenge": map[string]any{"type": "wrong_merge", "canonicalId": "nope", "reason": "r", "by": who},
			"reason":    "unknown canonical id",
		}}
		(*c)["identityCaveats"] = []any{map[string]any{"explorer": who, "identityStatus": "unverified", "caveat": "no evidence"}}
		(*c)["contested"] = []any{map[string]any{
			"heldCanonicalIds": []any{"x"}, "direction": "alternative_joins", "source": "wrong_split_challenge",
			"reason": "same thing", "ruleVersion": "v", "raisedBy": []any{who},
			"alternativeEntities": []any{map[string]any{"label": "x+y", "rawNominations": []any{"X"},
				"contributions": []any{map[string]any{"sourceExplorer": who, "envelopeRef": "envelope#0"}}}},
		}}
	})
	out := filepath.Join(t.TempDir(), "evidence.db")
	if _, err := Export(dir, out, Options{}); err != nil {
		t.Fatalf("export: %v", err)
	}
	db := openDB(t, out)
	for table, want := range map[string]int{
		"confirmation_absences": 1, "rejected_challenges": 1, "confirmation_identity_caveats": 1,
		"contested_mapping_raisers": 1, "contested_alternative_contributions": 1,
	} {
		if got := scalar[int](t, db, `SELECT COUNT(*) FROM `+table); got != want {
			t.Errorf("%s: %d row(s), want %d", table, got, want)
		}
	}
}

// TestExport_FrozenButUntalliedDecisionIsNotBalloted: a run that froze its decision inputs but halted before
// the tally records a decision with no entries; the mode contract must not report a ballot.
func TestExport_FrozenButUntalliedDecisionIsNotBalloted(t *testing.T) {
	dir := capturedRun(t, shortlistTask())
	rewriteJSON(t, dir, fileDecision, func(d *map[string]any) {
		for _, k := range []string{"entries", "ballots", "cast", "participation", "quorumMet", "tieOutcome", "conditional", "rendering"} {
			delete(*d, k)
		}
	})
	out := filepath.Join(t.TempDir(), "evidence.db")
	if _, err := Export(dir, out, Options{}); err != nil {
		t.Fatalf("export: %v", err)
	}
	db := openDB(t, out)
	if got := scalar[int](t, db, `SELECT balloted FROM mode_contracts`); got != 0 {
		t.Errorf("a decision with no tally must export balloted=0, got %d", got)
	}
	if got := scalar[string](t, db, `SELECT terminal_kind FROM mode_contracts`); got == "ballot" {
		t.Errorf("a run that never tallied must not report terminal_kind 'ballot'")
	}
}

// TestExport_SubstitutedSeatProbesGetDistinctCallIDs: a substituted canonicalizer slot records one probe per
// candidate under the same role; each must export as its own call.
func TestExport_SubstitutedSeatProbesGetDistinctCallIDs(t *testing.T) {
	dir := capturedRun(t, shortlistTask())
	probes := 0
	rewriteJSON(t, dir, filePreflight, func(recs *[]map[string]any) {
		if len(*recs) == 0 {
			t.Fatal("the run recorded no pre-flight probe")
		}
		first := (*recs)[0]
		for i := range 2 {
			dup := map[string]any{}
			for k, v := range first {
				dup[k] = v
			}
			dup["role"] = "canonicalizer-b"
			dup["caveat"] = "probe " + string(rune('1'+i))
			*recs = append(*recs, dup)
		}
		for _, r := range *recs {
			if r["role"] == "canonicalizer-b" {
				probes++
			}
		}
	})
	out := filepath.Join(t.TempDir(), "evidence.db")
	if _, err := Export(dir, out, Options{}); err != nil {
		t.Fatalf("a run with repeated probes under one role must export: %v", err)
	}
	db := openDB(t, out)
	const where = `FROM calls WHERE role='canonicalizer' AND phase='preflight' AND call_id LIKE 'preflight:canonicalizer-b%'`
	distinct := scalar[int](t, db, `SELECT COUNT(DISTINCT call_id) `+where)
	rows := scalar[int](t, db, `SELECT COUNT(*) `+where)
	if distinct != probes || rows != probes {
		t.Errorf("each of the %d probes under the substituted role must be its own call: %d distinct call ids over %d rows", probes, distinct, rows)
	}
}

// TestExport_LedgerRowWithUnrecordedEnvelopeIsRefused: a mapping whose envelope the run directory does not
// record fails the export rather than being dropped while the revision still counts the row.
func TestExport_LedgerRowWithUnrecordedEnvelopeIsRefused(t *testing.T) {
	dir := capturedRun(t, shortlistTask())
	path := filepath.Join(dir, fileMergeLedger)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	lines := strings.SplitN(string(b), "\n", 2)
	var row map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &row); err != nil {
		t.Fatalf("parse ledger row: %v", err)
	}
	row["envelopeRef"] = "envelope#99"
	first, _ := json.Marshal(row)
	if err := os.WriteFile(path, []byte(string(first)+"\n"+lines[1]), 0o644); err != nil {
		t.Fatalf("write ledger: %v", err)
	}
	_, err = Export(dir, filepath.Join(t.TempDir(), "x.db"), Options{})
	if err == nil || !strings.Contains(err.Error(), "envelope#99") {
		t.Fatalf("a ledger row citing an unrecorded envelope must fail the export, got: %v", err)
	}
}
