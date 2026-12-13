package run

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Tim-Butterfield/aimesh/internal/calltimeout"
	"github.com/Tim-Butterfield/aimesh/internal/fake"
	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/access/config"
	"github.com/Tim-Butterfield/modelcall"
	"github.com/Tim-Butterfield/modelcall/shell"
)

// slowBin writes an executable /bin/sh that outlives any limit a test sets, so only the per-call limit
// the registry was built with can end the call.
func slowBin(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("stub POSIX binary; the real adapter path is verify-on-windows")
	}
	p := filepath.Join(t.TempDir(), "ollama")
	if err := os.WriteFile(p, []byte("#!/bin/sh\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// slowManager wires the named roles to a real ollama shell recipe whose binary is slowBin, every other
// role to the fake, and a BuildAdapters that builds that registry at a run's per-call limit, as the app
// does. Adapters is the registry at the default limit.
func slowManager(t *testing.T, ollamaRoles ...string) *Manager {
	t.Helper()
	bin := slowBin(t)
	cfg := config.WithOllamaModel(config.WithExampleProfiles(config.Default()), "stub:tag")
	lanes := map[string]config.Lane{
		"reviewer":          {Execution: "adapter", Adapter: "fake", Model: "fake-model"},
		"author_remediator": {Execution: "host", Adapter: "fake", Model: "fake-model"},
	}
	for _, role := range ollamaRoles {
		l := lanes[role]
		l.Adapter, l.Model = "ollama", "ollama-local"
		lanes[role] = l
	}
	cfg.Profiles["slow"] = config.Profile{Lanes: lanes}
	build := func(limit time.Duration) map[string]modelcall.Adapter {
		return map[string]modelcall.Adapter{
			"fake":   fake.New(fake.Valid),
			"ollama": shell.New(shell.Recipes()["ollama"], bin, limit),
		}
	}
	return &Manager{
		Cfg: cfg, Adapters: build(calltimeout.Default), BuildAdapters: build,
		ArtifactDir: t.TempDir(), TempBase: t.TempDir(),
	}
}

// A reviewer seat whose call runs out a requested 1s limit, through a real shell recipe adapter, is lost
// to the panel with a detail naming the limit, the options that raise it and the seat's effort; as the
// only seat, its loss leaves no seat that answered, so the run halts and the halt carries that detail;
// the run records the limit it ran under; and the shared registry is left at the default.
func TestRun_CallTimeout_LostSeatNamesTheLimit(t *testing.T) {
	m := slowManager(t, "reviewer")
	ws, _ := makeWorkspace(t)
	began := time.Now()
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "slow", CallTimeout: time.Second})
	if took := time.Since(began); took > 20*time.Second {
		t.Fatalf("the run took %s: the per-call limit was not applied", took)
	}
	if fault.ReasonOf(err) != ReasonPanelNoSeatAnswered {
		t.Fatalf("a panel whose only seat ran out its call limit halts as %s, got %v", ReasonPanelNoSeatAnswered, err)
	}
	if !strings.Contains(err.Error(), "per-call limit 1s") {
		t.Errorf("the halt must carry the lost seat's limit advice: %v", err)
	}
	p, ok := out.PartialPanel.(*PartialPanel)
	if !ok || len(p.Lost) != 1 {
		t.Fatalf("want one lost seat, got %#v", out.PartialPanel)
	}
	lost := p.Lost[0]
	if lost.Signal != string(modelcall.SignalTimeout) {
		t.Errorf("signal = %q, want timeout", lost.Signal)
	}
	for _, want := range []string{"per-call limit 1s", "--call-timeout", "callTimeoutSeconds", `effort, currently "`} {
		if !strings.Contains(lost.Detail, want) {
			t.Errorf("lost seat detail missing %q: %s", want, lost.Detail)
		}
	}
	if out.CallTimeoutSeconds != 1 {
		t.Errorf("outcome CallTimeoutSeconds = %d, want 1", out.CallTimeoutSeconds)
	}
	var st struct {
		CallTimeoutSeconds int `json:"callTimeoutSeconds"`
	}
	raw, rerr := os.ReadFile(filepath.Join(out.RunDir, "run-state.json"))
	if rerr != nil || json.Unmarshal(raw, &st) != nil || st.CallTimeoutSeconds != 1 {
		t.Errorf("run-state.json callTimeoutSeconds = %d (%v), want 1", st.CallTimeoutSeconds, rerr)
	}
	if sa, ok := m.Adapters["ollama"].(*shell.Adapter); !ok || sa.Timeout != calltimeout.Default {
		t.Errorf("the shared registry was mutated: %#v", m.Adapters["ollama"])
	}
}

// A host lane whose call runs out the limit halts the run, and the halt names the limit.
func TestRun_CallTimeout_HostHaltNamesTheLimit(t *testing.T) {
	m := slowManager(t, "author_remediator")
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", Profile: "slow", CallTimeout: time.Second})
	if err == nil {
		t.Fatal("a host lane that ran out its call limit must halt the run")
	}
	for _, want := range []string{"per-call limit 1s", "--call-timeout", "callTimeoutSeconds"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("halt message missing %q: %v", want, err)
		}
	}
	if out.Failure == nil || out.Failure.Signal != string(modelcall.SignalTimeout) {
		t.Errorf("failure = %#v, want the timeout signal", out.Failure)
	}
	records, _ := filepath.Glob(filepath.Join(out.RunDir, "calls", "*", "halt-record.json"))
	if len(records) != 1 {
		t.Fatalf("want the halting call's halt-record.json, got %v", records)
	}
	raw, _ := os.ReadFile(records[0])
	if !strings.Contains(string(raw), "per-call limit 1s") {
		t.Errorf("halt-record.json does not carry the advice: %s", raw)
	}
}

// Omitted, a run uses the shared registry at the default limit and records it.
func TestRun_CallTimeout_DefaultKeepsTheSharedRegistry(t *testing.T) {
	m := newManager(t, fake.Valid)
	built := 0
	m.BuildAdapters = func(time.Duration) map[string]modelcall.Adapter { built++; return m.Adapters }
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli"})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if built != 0 {
		t.Errorf("the default limit rebuilt the registry %d time(s); it must use the shared one", built)
	}
	if out.CallTimeoutSeconds != int(calltimeout.Default/time.Second) {
		t.Errorf("CallTimeoutSeconds = %d, want the default", out.CallTimeoutSeconds)
	}
}

// A limit out of bounds is refused before anything runs, never clamped.
func TestRun_CallTimeout_OutOfRangeIsRefused(t *testing.T) {
	m := newManager(t, fake.Valid)
	ws, _ := makeWorkspace(t)
	for _, d := range []time.Duration{-time.Second, 500 * time.Millisecond, calltimeout.Max + time.Second} {
		out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", CallTimeout: d})
		if fault.CodeOf(err) != fault.Usage || fault.ReasonOf(err) != ReasonCallTimeoutInvalid || out.RunDir != "" {
			t.Errorf("%v: err %v (code %d), runDir %q; want a usage refusal before any run directory", d, err, fault.CodeOf(err), out.RunDir)
		}
		if _, rerr := m.Remediate(t.Context(), RemediateRequest{Mode: review.ModePatch, CallTimeout: d}); fault.ReasonOf(rerr) != ReasonCallTimeoutInvalid {
			t.Errorf("remediate %v: %v, want %s", d, rerr, ReasonCallTimeoutInvalid)
		}
	}
}

// A dry run discloses the limit each call would run under.
func TestShape_CarriesTheCallTimeout(t *testing.T) {
	m := newManager(t, fake.Valid)
	ws, _ := makeWorkspace(t)
	out, err := m.Run(Request{Workspace: ws, Mode: review.ModeReport, Surface: "cli", DryRun: true, CallTimeout: 45 * time.Minute})
	if err != nil || out.Shape == nil {
		t.Fatalf("dry run: %v", err)
	}
	if out.Shape.CallTimeoutSeconds != 45*60 {
		t.Errorf("shape callTimeoutSeconds = %d, want %d", out.Shape.CallTimeoutSeconds, 45*60)
	}
}

func TestCallLimitAdvice_NamesDefaultEffort(t *testing.T) {
	got := callLimitAdvice(calltimeout.Default, "")
	for _, want := range []string{"per-call limit 10m0s", calltimeout.Hint, `currently "default"`} {
		if !strings.Contains(got, want) {
			t.Errorf("advice %q missing %q", got, want)
		}
	}
}
