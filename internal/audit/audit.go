// Package audit is the AuditAccess layer: it creates the per-run directory and
// writes the run artifacts (run-state, resolved-plan, summary, per-call records,
// patch summary, and the events log). It never writes secrets.
package audit

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/Tim-Butterfield/aimesh/internal/localstate"
)

// Run owns one run directory.
type Run struct {
	ID  string
	Dir string
	// OnEvent, if set, is called with every event as it is logged, as an in-process progress sink.
	// It must not block or panic.
	OnEvent func(EventLine)
}

// NewRun creates baseDir/<run-id>/ (and calls/). If id is empty, one is generated from now, and a
// directory created by another run in the same instant is never shared: the generated id gains a
// numeric suffix until it names a new directory. A given id must be a single path component. A baseDir
// under the shared temp fallback is created only beneath a base private to the user (see
// localstate.SecureTempBase). The new run is marked active until Finish.
func NewRun(baseDir, id string, now time.Time) (*Run, error) {
	if err := localstate.SecureTempBase(baseDir); err != nil {
		return nil, fmt.Errorf("create run dir: %w", err)
	}
	if id != "" {
		if !singleComponent(id) {
			return nil, fmt.Errorf("create run dir: run id %q is not a single path component", id)
		}
		dir := filepath.Join(baseDir, id)
		if err := os.MkdirAll(filepath.Join(dir, "calls"), 0o755); err != nil {
			return nil, fmt.Errorf("create run dir: %w", err)
		}
		return markActive(&Run{ID: id, Dir: dir}, now)
	}
	if err := os.MkdirAll(baseDir, 0o755); err != nil {
		return nil, fmt.Errorf("create run dir: %w", err)
	}
	base := now.UTC().Format("20060102T150405") + fmt.Sprintf("-%04d", now.Nanosecond()/1e5)
	for n := 1; n <= maxIDAttempts; n++ {
		id = base
		if n > 1 {
			id = fmt.Sprintf("%s-%d", base, n)
		}
		dir := filepath.Join(baseDir, id)
		err := os.Mkdir(dir, 0o755)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("create run dir: %w", err)
		}
		if err := os.Mkdir(filepath.Join(dir, "calls"), 0o755); err != nil {
			return nil, fmt.Errorf("create run dir: %w", err)
		}
		return markActive(&Run{ID: id, Dir: dir}, now)
	}
	return nil, fmt.Errorf("create run dir: no unused run id near %s", base)
}

// markActive writes the run's active marker (localstate.ActiveRunMarker), which spares the run from
// `aimesh clean` while it waits on a model call. Finish removes it.
func markActive(r *Run, now time.Time) (*Run, error) {
	p := filepath.Join(r.Dir, localstate.ActiveRunMarker)
	if err := os.WriteFile(p, []byte(now.UTC().Format(time.RFC3339Nano)+"\n"), 0o644); err != nil {
		return nil, fmt.Errorf("create run dir: mark the run active: %w", err)
	}
	return r, nil
}

// Finish removes the run's active marker. Every run exit path calls it once the run writes nothing
// more; it is idempotent and safe on a nil Run. A marker it cannot remove stops protecting the run once
// localstate.ActiveRunGrace passes without a write.
func (r *Run) Finish() {
	if r == nil {
		return
	}
	_ = os.Remove(filepath.Join(r.Dir, localstate.ActiveRunMarker))
}

// maxIDAttempts bounds the search for an unused generated run id.
const maxIDAttempts = 1000

// singleComponent reports whether s names one entry directly inside a directory.
func singleComponent(s string) bool {
	return filepath.IsLocal(s) && filepath.Base(s) == s
}

// WriteJSON writes v as indented JSON to a run-relative path.
func (r *Run) WriteJSON(rel string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return r.WriteText(rel, string(b)+"\n")
}

// WriteText writes text to a run-relative path (creating parent dirs). A path that is absolute or
// leaves the run directory is refused.
func (r *Run) WriteText(rel, content string) error {
	if !filepath.IsLocal(rel) {
		return fmt.Errorf("write run artifact: %q is not a path inside the run directory", rel)
	}
	p := filepath.Join(r.Dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(content), 0o644)
}

// CallDir ensures and returns the run-relative directory for a call.
func (r *Run) CallDir(callID string) string { return filepath.Join("calls", callID) }

// EventLine is one line of events.jsonl (docs/schema/event-log-line.schema.json).
type EventLine struct {
	SchemaVersion int            `json:"schemaVersion"`
	Timestamp     string         `json:"timestamp"`
	Level         string         `json:"level"`
	EventType     string         `json:"eventType"`
	RunID         string         `json:"runId"`
	CallID        string         `json:"callId,omitempty"`
	Role          string         `json:"role,omitempty"`
	Phase         string         `json:"phase,omitempty"`
	Adapter       string         `json:"adapter,omitempty"`
	Model         string         `json:"model,omitempty"`
	Message       string         `json:"message"`
	Data          map[string]any `json:"data,omitempty"`
	HaltClass     string         `json:"haltClass,omitempty"`
	ReasonCode    string         `json:"reasonCode,omitempty"`
}

// Event appends one event to logs/events.jsonl.
func (r *Run) Event(now time.Time, level, eventType, message string, data map[string]any) error {
	ev := EventLine{
		SchemaVersion: 1,
		Timestamp:     now.UTC().Format(time.RFC3339Nano),
		Level:         level,
		EventType:     eventType,
		RunID:         r.ID,
		Message:       message,
		Data:          data,
	}
	// Best-effort in-process progress sink (independent of disk write).
	if r.OnEvent != nil {
		r.OnEvent(ev)
	}
	b, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	p := filepath.Join(r.Dir, "logs", "events.jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(b, '\n'))
	return err
}
