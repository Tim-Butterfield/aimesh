package capture

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Tim-Butterfield/aimesh/internal/audit"

	"github.com/Tim-Butterfield/aimesh/internal/explore/mode"
	"github.com/Tim-Butterfield/aimesh/internal/explore/model/fake"
	"github.com/Tim-Butterfield/aimesh/internal/explore/pipeline"
	"github.com/Tim-Butterfield/aimesh/internal/explore/roster"
	"github.com/Tim-Butterfield/aimesh/internal/explore/schema"
)

// capturedLedger is the whole-ledger file Dump writes per revision.
type capturedLedger struct {
	Rows              []json.RawMessage `json:"rows"`
	RevisionHash      string            `json:"revisionHash"`
	PriorRevisionHash string            `json:"priorRevisionHash"`
	Contested         []json.RawMessage `json:"contestedMerges"`
}

// rederive recomputes a ledger's head hash from its captured entries in chain order: the prior head, each
// row, then each refused merge.
func (l capturedLedger) rederive(t *testing.T) string {
	t.Helper()
	head := l.PriorRevisionHash
	for _, entry := range append(append([]json.RawMessage(nil), l.Rows...), l.Contested...) {
		var v any
		if err := json.Unmarshal(entry, &v); err != nil {
			t.Fatalf("ledger entry: %v", err)
		}
		// Each entry is hashed in its compact encoding, as the ledger appended it.
		b, err := json.Marshal(json.RawMessage(entry))
		if err != nil {
			t.Fatalf("compact entry: %v", err)
		}
		sum := sha256.Sum256(append([]byte(head), b...))
		head = hex.EncodeToString(sum[:])
	}
	return head
}

// TestDump_LedgerHashChainIsRederivableWithRefusedMerges: a dual run whose canonicalizers disagree records
// refused merges in the provisional ledger's hash chain, so both revision heads must be recomputable from the
// captured files alone.
func TestDump_LedgerHashChainIsRederivableWithRefusedMerges(t *testing.T) {
	reg := pipeline.Registry{}
	var exs []roster.Explorer
	for _, tag := range []string{"A", "B"} {
		name := "explorer-" + tag
		reg[name] = fake.New(name, tag, fake.Valid)
		exs = append(exs, roster.Explorer{Adapter: name, Model: "model-" + tag, Effort: "high"})
	}
	reg["collator"] = fake.New("collator", "C", fake.Valid)
	reg["canon-merge"] = fake.New("canon-merge", "M", fake.CanonMergeAll)
	reg["canon-exact"] = fake.New("canon-exact", "E", fake.Valid)
	plan, err := roster.Roster{
		Explorers: exs, Collator: roster.Collator{Adapter: "collator", Model: "collator-model"},
		Canonicalizers: []roster.Explorer{
			{Adapter: "canon-merge", Model: "canon-m", Effort: "high"},
			{Adapter: "canon-exact", Model: "canon-e", Effort: "high"},
		},
	}.Plan()
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	spec, _ := mode.Lookup(mode.Catalog)
	spec.Name = "example-dual"
	spec.Canonicalization = mode.CanonicalizationPolicy{Dual: true, Confirm: true}
	res, err := pipeline.RunSpec(context.Background(), reg, plan,
		schema.RawTask{Purpose: "explore X", Criteria: []string{"c1"}}, spec, pipeline.Options{}, nil)
	if err != nil {
		t.Fatalf("dual run: %v", err)
	}
	if res.Provisional == nil || len(res.Provisional.Ledger.Contested()) == 0 {
		t.Fatal("the dual run must refuse at least one merge")
	}
	rn, err := audit.NewRun(t.TempDir(), "", time.Now())
	if err != nil {
		t.Fatalf("new run: %v", err)
	}
	if err := Dump(Input{Run: rn, Plan: plan, Result: res, Status: "complete"}); err != nil {
		t.Fatalf("dump: %v", err)
	}
	read := func(name string) capturedLedger {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(rn.Dir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		var l capturedLedger
		if err := json.Unmarshal(b, &l); err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		return l
	}
	prov, conf := read("merge-ledger-provisional.json"), read("merge-ledger.json")
	if len(prov.Contested) == 0 {
		t.Error("the provisional ledger file must carry the refused merges")
	}
	if got := prov.rederive(t); got != prov.RevisionHash || got != res.Provisional.PartitionRevisionHash {
		t.Errorf("provisional head re-derived as %s, recorded %s", got, prov.RevisionHash)
	}
	if conf.PriorRevisionHash != prov.RevisionHash {
		t.Errorf("the confirmed revision must chain to the provisional head: %s vs %s", conf.PriorRevisionHash, prov.RevisionHash)
	}
	if got := conf.rederive(t); got != conf.RevisionHash || got != res.Canonicalization.PartitionRevisionHash {
		t.Errorf("confirmed head re-derived as %s, recorded %s", got, conf.RevisionHash)
	}
}
