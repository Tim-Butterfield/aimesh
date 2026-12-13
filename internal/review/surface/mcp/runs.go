package mcp

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/Tim-Butterfield/aimesh/internal/fault"
	proto "github.com/Tim-Butterfield/aimesh/internal/mcp"
	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/manager/run"
	"github.com/Tim-Butterfield/aimesh/internal/workspace"
)

// This file implements the run registry, shared in shape with exploremesh's. An entry also holds the
// decision set a later review_remediate {fromRun} applies: the accepted findings, the files reviewers
// were shown, and base hashes of targeted files, captured once when the report completes.
//
// The registry is the fast path. It is in-memory and bounded, so the same set is also stored in the
// run's directory and remediateFromDisk reads it there. The source-run guard, which returns the
// original receipt to a retry, lives only here; after a restart the stored base-hash pins refuse a
// second write instead.
//
// Idempotency matters for the write tool: a retried remediation applied twice would be an unrequested
// write.

// Run states, as they appear on the wire.
const (
	StateRunning   = "running"
	StateComplete  = "complete"
	StateHalted    = "halted"
	StateCancelled = "cancelled"
)

// The registry bounds only retention, which is about this process's memory. There is no admission
// limit: how many CLIs a machine can run at once depends on its hardware and the caller's provider rate
// limits, so callers state it per run with maxParallel.
const (
	retainFinished = 50
	finishedTTL    = time.Hour
)

// decisionSet is a completed report run's adjudicated output, which a fromRun remediation applies.
type decisionSet struct {
	// Workspace is the directory the findings were judged against; "" for an inline workspace, which is
	// not remediable.
	Workspace string
	// WorkspaceIdentity is that directory's canonical identity (device and inode plus resolved path) when
	// the review ran. A re-pointed symlink or swapped checkout would keep the path valid but change the
	// tree, so the remediation re-verifies it.
	WorkspaceIdentity run.WorkspaceIdentity
	Inline            bool
	Profile           string
	Panel             []review.SeatSpec
	Overrides         map[review.Role]review.SeatSpec
	Findings          []review.Finding
	Decisions         []review.Decision
	Shown             map[string]bool
	// BaseHashes maps path to digest as reviewed; re-verifying them makes a stale decision set halt.
	BaseHashes map[string]string
	// Accepted is the number of findings in the accepted set.
	Accepted int
	// Exclusions are the workspace overrides the run reviewed under. This server reads no
	// configuration, so they are the call's own, normalized.
	Exclusions workspace.Overrides
}

// record is one run's lifetime state.
type record struct {
	ID   string
	Tool string
	Mode string
	Key  string // caller idempotency key ("" when none)
	// Digest identifies the run-forming arguments the key was first used with (see argsDigest).
	Digest string
	Start  time.Time
	End    time.Time

	// SourceRunID, on a remediation record, is the report run whose set it applied. It prevents applying a
	// decision set twice without an idempotency key.
	SourceRunID string

	done   chan struct{}
	cancel func()

	mu         sync.Mutex
	state      string
	structured map[string]any
	text       string
	isError    bool
	set        *decisionSet
	// pick is the panel this run requested, captured at admission so status and result calls can report
	// it while the run is in flight.
	pick panelPick
	// links are the extra content blocks a terminal result carries, such as a patch's resource_link. They
	// live on the record so a later review_run_result returns them too.
	links []proto.Content
}

func (r *record) snapshot() (state string, structured map[string]any, text string, isError bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state, r.structured, r.text, r.isError
}

// timestamps returns Start and End under the lock, since finish writes End concurrently with readers
// such as tasks/get.
func (r *record) timestamps() (start, end time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.Start, r.End
}

func (r *record) finish(state string, structured map[string]any, text string, isError bool) {
	r.mu.Lock()
	r.state, r.structured, r.text, r.isError = state, structured, text, isError
	r.End = time.Now()
	r.mu.Unlock()
	close(r.done)
}

// attachPick records the requested panel at admission; pickSnapshot reads it back. Both lock, because
// status and result calls read concurrently.
func (r *record) attachPick(p panelPick) {
	r.mu.Lock()
	r.pick = p
	r.mu.Unlock()
}

func (r *record) pickSnapshot() panelPick {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pick
}

// attachLinks records the resource links a terminal result carries; linksSnapshot reads them back.
func (r *record) attachLinks(cs []proto.Content) {
	r.mu.Lock()
	r.links = cs
	r.mu.Unlock()
}

func (r *record) linksSnapshot() []proto.Content {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]proto.Content(nil), r.links...)
}

// attach records the decision set of a completed report run.
func (r *record) attach(set *decisionSet) {
	r.mu.Lock()
	r.set = set
	r.mu.Unlock()
}

func (r *record) decisions() *decisionSet {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.set
}

// registry holds this process's runs, bounded by retention. started is reported telemetry, not a limit.
type registry struct {
	mu       sync.Mutex
	byID     map[string]*record
	byKey    map[string]string
	bySource map[string]string // report runId → the remediation record that applied it
	order    []string
	active   int
	started  int
	// onEvict is called with the id of every evicted record, so a run's published resources do not
	// outlive it.
	onEvict func(runID string)
	// wg tracks every run goroutine (see spawn and drain).
	wg sync.WaitGroup
}

func newRegistry() *registry {
	return &registry{
		byID: map[string]*record{}, byKey: map[string]string{}, bySource: map[string]string{},
	}
}

// ReasonSourceRunBusy refuses a remediation while another remediation of the same source run, in a
// different output mode, is still running.
const ReasonSourceRunBusy = "source_run_remediation_in_flight"

// existing returns the run registered under an idempotency key. A duplicate key never starts a second
// run or, for a remediation, a second write. A key reused by a different tool or with different
// run-forming arguments is refused rather than answered with another call's result.
func (rg *registry) existing(key, tool, digest string) (*record, error) {
	if key == "" {
		return nil, nil
	}
	rg.mu.Lock()
	defer rg.mu.Unlock()
	return rg.byKeyLocked(key, tool, digest)
}

func (rg *registry) byKeyLocked(key, tool, digest string) (*record, error) {
	id, ok := rg.byKey[key]
	if !ok {
		return nil, nil
	}
	p := rg.byID[id]
	if p == nil {
		return nil, nil
	}
	if p.Tool != tool || p.Digest != digest {
		return nil, proto.InvalidParams(
			"invalid params: idempotencyKey %q already names run %s, started by %s with different arguments. A key identifies ONE request: re-send that request unchanged to get its result, or use a new key for a different request.",
			key, p.ID, p.Tool)
	}
	return p, nil
}

// existingForSource returns the remediation that holds sourceRunID for a request in mode (see
// sourceHolderLocked). It catches retries without a key or with a new one, which an idempotency key
// cannot.
func (rg *registry) existingForSource(sourceRunID, mode string) (*record, error) {
	if sourceRunID == "" {
		return nil, nil
	}
	rg.mu.Lock()
	defer rg.mu.Unlock()
	return rg.sourceHolderLocked(sourceRunID, mode)
}

// sourceHolderLocked decides whether an earlier remediation of sourceRunID answers a request in mode.
// A running one of the same mode, a completed one of the same mode, or one that committed a write
// does: the caller gets its receipt. A running one of another mode refuses the request. A halted or
// cancelled remediation that committed nothing, or a finished one of another mode, holds nothing, so
// a patch can be followed by an apply and a halted remediation can be retried; the base-hash pins
// still refuse any second write to changed files.
func (rg *registry) sourceHolderLocked(sourceRunID, mode string) (*record, error) {
	id, ok := rg.bySource[sourceRunID]
	if !ok {
		return nil, nil
	}
	p := rg.byID[id]
	if p == nil {
		return nil, nil
	}
	state, _, _, _ := p.snapshot()
	switch {
	case state == StateRunning && p.Mode == mode:
		return p, nil
	case state == StateRunning:
		return nil, fault.New(fault.Policy, fmt.Sprintf(
			"a %s remediation of run %q (run %s) is still running; poll review_run_status until it finishes, then send this %s request again",
			p.Mode, sourceRunID, p.ID, mode)).WithReason(ReasonSourceRunBusy)
	case p.Mode == mode && (state == StateComplete || p.committed()):
		return p, nil
	case p.Mode == string(review.ModeApply) && p.committed():
		return p, nil
	}
	return nil, nil
}

// argsDigest identifies a call's run-forming arguments, so an idempotency key is bound to one request.
// The caller clears the fields that do not form the run (the key itself and the inline wait) first.
// encoding/json sorts map keys, so equal arguments digest equally.
func argsDigest(args any) string {
	b, err := json.Marshal(args)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// committed reports whether a finished remediation's receipt says it committed a write.
func (r *record) committed() bool {
	_, structured, _, _ := r.snapshot()
	receipt, _ := structured["receipt"].(map[string]any)
	c, _ := receipt["committed"].(bool)
	return c
}

// reserve atomically checks for an existing run and admits a new one. Separate existing and admit
// calls would let two calls for the same source run both proceed and apply the set twice.
//
// The first caller is admitted; later callers with the same key or a holding source run receive the
// winner's record as prior. rec and prior are never both non-nil.
func (rg *registry) reserve(id, tool, mode, key, digest, sourceRunID string, cancel func()) (rec, prior *record, err error) {
	rg.mu.Lock()
	defer rg.mu.Unlock()
	if key != "" {
		p, kerr := rg.byKeyLocked(key, tool, digest)
		if kerr != nil {
			return nil, nil, kerr
		}
		if p != nil {
			return nil, p, nil
		}
	}
	if sourceRunID != "" {
		p, serr := rg.sourceHolderLocked(sourceRunID, mode)
		if serr != nil {
			return nil, nil, serr
		}
		if p != nil {
			return nil, p, nil
		}
	}
	r, aerr := rg.admitLocked(id, tool, mode, key, digest, sourceRunID, cancel)
	if aerr != nil {
		return nil, nil, aerr
	}
	return r, nil, nil
}

// admit registers a new run. There is no admission limit, so it does not currently fail.
func (rg *registry) admit(id, tool, mode, key, digest, sourceRunID string, cancel func()) (*record, error) {
	rg.mu.Lock()
	defer rg.mu.Unlock()
	return rg.admitLocked(id, tool, mode, key, digest, sourceRunID, cancel)
}

func (rg *registry) admitLocked(id, tool, mode, key, digest, sourceRunID string, cancel func()) (*record, error) {
	rec := &record{
		ID: id, Tool: tool, Mode: mode, Key: key, Digest: digest, SourceRunID: sourceRunID,
		Start: time.Now(), done: make(chan struct{}), cancel: cancel, state: StateRunning,
	}
	rg.byID[id] = rec
	rg.order = append(rg.order, id)
	if key != "" {
		rg.byKey[key] = id
	}
	if sourceRunID != "" {
		rg.bySource[sourceRunID] = id
	}
	rg.active++
	rg.started++
	return rec, nil
}

// release marks a run finished and evicts stale finished runs.
func (rg *registry) release(id string) {
	rg.mu.Lock()
	defer rg.mu.Unlock()
	rg.active--
	if rg.active < 0 {
		rg.active = 0
	}
	rg.evictLocked()
}

// evictLocked drops finished runs past the TTL, then past the retention count, oldest first. A running
// run is never evicted, since that would leave nothing able to cancel it.
func (rg *registry) evictLocked() {
	now := time.Now()
	keep := rg.order[:0]
	for _, id := range rg.order {
		rec := rg.byID[id]
		if rec == nil {
			continue
		}
		state, _, _, _ := rec.snapshot()
		if state != StateRunning && now.Sub(rec.End) > finishedTTL {
			rg.dropLocked(rec)
			continue
		}
		keep = append(keep, id)
	}
	rg.order = keep
	finished := 0
	for _, id := range rg.order {
		if rec := rg.byID[id]; rec != nil {
			if state, _, _, _ := rec.snapshot(); state != StateRunning {
				finished++
			}
		}
	}
	for i := 0; i < len(rg.order) && finished > retainFinished; i++ {
		rec := rg.byID[rg.order[i]]
		if rec == nil {
			continue
		}
		if state, _, _, _ := rec.snapshot(); state == StateRunning {
			continue
		}
		rg.dropLocked(rec)
		rg.order = append(rg.order[:i], rg.order[i+1:]...)
		i--
		finished--
	}
}

func (rg *registry) dropLocked(rec *record) {
	if rg.onEvict != nil {
		rg.onEvict(rec.ID)
	}
	delete(rg.byID, rec.ID)
	if rec.Key != "" && rg.byKey[rec.Key] == rec.ID {
		delete(rg.byKey, rec.Key)
	}
	if rec.SourceRunID != "" && rg.bySource[rec.SourceRunID] == rec.ID {
		delete(rg.bySource, rec.SourceRunID)
	}
}

func (rg *registry) get(id string) *record {
	rg.mu.Lock()
	defer rg.mu.Unlock()
	return rg.byID[id]
}

// spawn runs one admitted run's body on its own goroutine, tracked so drain can wait for it.
func (rg *registry) spawn(body func()) {
	rg.wg.Go(body)
}

// drain cancels every in-flight run and waits for each to finish its teardown: subprocesses reaped,
// receipts persisted, and any write window already entered closed. A disconnect therefore leaves no
// model CLI running and no run half-recorded.
func (rg *registry) drain() {
	rg.cancelAll()
	rg.wg.Wait()
}

// cancelAll cancels every in-flight run, so a disconnect leaves no model CLIs running.
func (rg *registry) cancelAll() {
	rg.mu.Lock()
	recs := make([]*record, 0, len(rg.byID))
	for _, rec := range rg.byID {
		recs = append(recs, rec)
	}
	rg.mu.Unlock()
	for _, rec := range recs {
		if state, _, _, _ := rec.snapshot(); state == StateRunning && rec.cancel != nil {
			rec.cancel()
		}
	}
}

// counts returns the in-flight and lifetime run counts.
func (rg *registry) counts() (active, started int) {
	rg.mu.Lock()
	defer rg.mu.Unlock()
	return rg.active, rg.started
}
