package run

// A capacity failure (quota, rate limit or wall-clock timeout) means one provider ran out; it says
// nothing about the seats that answered. Unlike an integrity failure (identity mismatch, containment
// refusal, wrong workspace), it does not halt the run: the seat is recorded as lost and the panel
// continues with a smaller denominator. Nothing is retried or substituted, and one answering seat is
// enough; a cycle in which no seat answered halts (ReasonPanelNoSeatAnswered), since it reviewed
// nothing. A seat lost after it completed at least one round has answered: it keeps the findings from
// its completed rounds and counts in the denominator, like a seat the round budget stopped, and is
// still disclosed as lost with the rounds it completed.

import (
	"fmt"
	"strings"

	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/modelcall"
)

// ReasonPanelDegraded is the reason code recorded on a seat the run continued without.
const ReasonPanelDegraded = "seat_capacity_exhausted"

// ReasonPanelNoSeatAnswered is the halt reason for a cycle in which every seat was lost to capacity
// before it answered.
const ReasonPanelNoSeatAnswered = "panel_no_seat_answered"

// noSeatAnswered builds the halt for a cycle no seat answered. lost is that cycle's lost seats; the
// message names each with its cause. The exit code, halt class and signal come from the lowest-index
// lost seat (first), as a panel halt takes them from the lowest-index failing seat.
func noSeatAnswered(cycle int, lost []LostSeat, first seatOutput) error {
	var who []string
	for _, l := range lost {
		who = append(who, fmt.Sprintf("%s (%s/%s, %s: %s)", l.SeatID, l.Adapter, l.Model, l.Signal, l.Detail))
	}
	msg := fmt.Sprintf("no reviewer seat answered cycle %d — every seat ran out of capacity (quota, rate limit or the per-call time limit) before completing a round, so nothing was reviewed; re-run when capacity returns. Seats: %s",
		cycle, strings.Join(who, "; "))
	f := fault.New(fault.CodeOf(first.err), msg).WithReason(ReasonPanelNoSeatAnswered)
	if first.failure != nil {
		f = f.WithHalt(first.failure.HaltClass).WithSignal(first.failure.Signal)
	}
	return f
}

// PartialPanelNote is the fixed sentence carried on the partial-panel disclosure.
const PartialPanelNote = "This review ran with FEWER SEATS than were configured in at least one cycle: one or more providers ran out of capacity (quota, rate limit, or a wall-clock timeout) and the run continued rather than discarding the seats that had already answered. Each lost seat names the `cycle` that lost it; a seat lost in an earlier cycle was missing from the panel whose findings that cycle reported or applied, even when a later cycle ran in full. Nothing about the surviving findings changed — they came from the seats that ran, over a smaller denominator. `answered` counts the seats that answered the latest cycle: read that cycle's agreement counts against it, not against the panel you configured, and re-run when capacity returns if the full panel matters. A lost seat with `roundsCompleted` above zero had answered its cycle before capacity ran out: its findings from those rounds are kept and it counted as answered in that cycle."

// capacitySignals are the clihint signals that count as capacity failures. The set is explicit, so a
// new signal halts the run until it is added here.
var capacitySignals = map[modelcall.Signal]bool{
	modelcall.SignalQuotaExhausted: true,
	modelcall.SignalTimeout:        true,
}

// IsCapacityFailure reports whether a seat failed for capacity. It reads the signal laneFailure already
// classified, so the decision matches the audit record. An identity mismatch (halt class E) is an
// integrity failure and never capacity, whatever signal its output carried.
func IsCapacityFailure(f *review.LaneFailure) bool {
	if f == nil || isIdentityHalt(f) {
		return false
	}
	return capacitySignals[modelcall.Signal(strings.TrimSpace(f.Signal))]
}

// isIdentityHalt reports a Class E failure: a proven identity mismatch.
func isIdentityHalt(f *review.LaneFailure) bool {
	return f != nil && strings.TrimSpace(f.HaltClass) == "E"
}

// PartialPanel discloses that a seat was lost to capacity in any cycle of the run. It is present only
// then, and it stays present once a cycle lost a seat, even if a later cycle ran in full.
type PartialPanel struct {
	// Configured is the panel's seat count. Answered is how many seats answered the latest cycle, the
	// denominator of that cycle's agreement counts; it includes a seat lost in that cycle after it
	// completed a round.
	Configured int `json:"configured"`
	Answered   int `json:"answered"`
	// Lost names each seat capacity took out, in every cycle, with the signal that took it out and
	// the cycle it was lost in. A seat lost in more than one cycle appears once per cycle.
	Lost []LostSeat `json:"lost"`
	// Note is PartialPanelNote.
	Note string `json:"note"`
}

// LostSeat is one seat a capacity failure removed from the panel.
type LostSeat struct {
	SeatID  string `json:"seatId"`
	Adapter string `json:"adapter"`
	Model   string `json:"model"`
	// Signal is the clihint classification (quota_exhausted | timeout).
	Signal string `json:"signal"`
	// Detail is the seat's own cause.
	Detail string `json:"detail,omitempty"`
	// RoundsCompleted is how many rounds the seat completed before capacity ran out. Above zero, the
	// seat answered: its findings from those rounds are kept and it counts in Answered.
	RoundsCompleted int `json:"roundsCompleted,omitempty"`
	// Cycle is the 1-based outer review cycle that lost the seat.
	Cycle int `json:"cycle"`
}

// Summary renders the disclosure as one line.
func (p *PartialPanel) Summary() string {
	if p == nil {
		return ""
	}
	var who []string
	for _, l := range p.Lost {
		cause := l.Signal
		if l.Cycle > 0 {
			cause = "cycle " + itoa(l.Cycle) + ": " + cause
		}
		if l.RoundsCompleted > 0 {
			cause += ", after " + itoa(l.RoundsCompleted) + " round(s); findings kept"
		}
		who = append(who, l.SeatID+" ("+cause+")")
	}
	return "partial panel: " + itoa(p.Answered) + " of " + itoa(p.Configured) +
		" seat(s) answered the latest cycle; lost " + strings.Join(who, ", ")
}
