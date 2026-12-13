package mcp

import (
	"encoding/json"
	"testing"

	"github.com/Tim-Butterfield/aimesh/internal/fault"
	"github.com/Tim-Butterfield/aimesh/internal/jsonschema"
	proto "github.com/Tim-Butterfield/aimesh/internal/mcp"
	"github.com/Tim-Butterfield/aimesh/internal/review"
	"github.com/Tim-Butterfield/aimesh/internal/review/engine/authority"
	"github.com/Tim-Butterfield/aimesh/internal/review/engine/runview"
	"github.com/Tim-Butterfield/aimesh/internal/review/manager/run"
)

// These tests validate every result builder's payload, at every state it can produce, against the
// literal outputSchema its tool declares. The review schema is a strict oneOf on state so governance
// fields can be required where a result exists. mcp_test.go complements this by re-reading the
// schemas from tools/list.

func conformanceOutcome() review.RunOutcome {
	return review.RunOutcome{
		Status: "single_pass", Mode: review.ModeReport,
		RunID: "20260101T000000-0001", RunDir: "/private/tmp/artifacts/20260101T000000-0001",
		Findings: []review.Finding{{
			ID: "F1", Title: "sample returns a magic number", Kind: review.KindRisk,
			Severity: review.SeverityMedium, File: "sample.go", Source: "reviewer",
		}},
		Decisions: []review.Decision{{
			FindingID: "F1", Valid: true, State: review.StateReportedValid,
			SupportingSeats: []review.SeatRef{
				{SeatID: "reviewer", Adapter: "fake", Model: "m1", IdentityTier: review.SeatIdentityVerified},
			},
			AgreementCount: 1, DissentingSeats: []string{"reviewer-2"},
			Grounding: &review.CitationGrounding{
				File: "sample.go", Location: "1", Status: "grounded", Detail: "line 1 exists", LineCount: 3,
			},
		}},
		Panel: []review.SeatStatus{
			{SeatID: "reviewer", Index: 1, Adapter: "fake", Model: "m1", Status: "completed", Rounds: 1, Findings: 1, IdentityTier: "verified"},
			{SeatID: "reviewer-2", Index: 2, Adapter: "fake", Model: "m2", Status: "halted", Rounds: 0, Findings: 0, ReasonCode: "adapter_exited_nonzero"},
		},
		IdentityCaveats: []review.IdentityCaveat{{
			Role: "reviewer-2", Adapter: "fake", RequestedModel: "m2", Status: review.VerifSelfReported,
		}},
		Withheld: []review.WithheldFile{{Path: "vendor/x.go", Reason: "workspace_hardlink_denied", Stage: "copy"}},
		Authority: []review.AuthorityInclusion{{
			Name: "spec.md", Source: review.AuthoritySourcePath, FullHash: "sha256:aa", EmbeddedHash: "sha256:aa",
			BytesEmbedded: 10, BytesTotal: 10, Complete: true,
		}},
		ShownFiles: []string{"sample.go"},
	}
}

func conformanceView(err error) runview.View {
	return runview.Build(runview.Input{
		Outcome: conformanceOutcome(), RequestedMode: review.ModeReport, Err: err,
		ExitCode: int(fault.CodeOf(err)), ReasonCode: fault.ReasonOf(err), Signal: fault.SignalOf(err),
	})
}

func conformancePick() panelPick {
	return panelPick{
		source:    "adhoc",
		reviewers: []review.SeatSpec{{Adapter: "fake", Model: "m1"}, {Adapter: "fake", Model: "m2", Effort: "deep"}},
		roles: map[review.Role]review.SeatSpec{
			review.RoleAuthorRemediator: {Adapter: "fake", Model: "m1"},
		},
	}
}

func conformanceRecord(tool, mode string) *record {
	return &record{ID: "run-deadbeef", Tool: tool, Mode: mode, done: make(chan struct{}), state: StateRunning}
}

func conformanceReceipt(status string, committed bool) run.RemediateOutcome {
	return run.RemediateOutcome{
		RunID: "20260101T000000-0002", SourceRunID: "run-source", Mode: review.ModeApply,
		Cancelled: status == "cancelled",
		Receipt: run.Receipt{
			SchemaVersion: 1, RunID: "20260101T000000-0002", SourceRunID: "run-source",
			Mode: string(review.ModeApply), Status: status, BaseHashesVerified: 1,
			Intended: []run.IntendedHunk{{FindingID: "F1", File: "sample.go", Bytes: 12, Origin: "marker"}},
			Applied:  []run.AppliedFinding{{FindingID: "F1", File: "sample.go", State: "applied"}},
			Files:    []string{"sample.go"}, Committed: committed,
			PatchArtifact: "patches/changes.patch", PatchSHA256: "sha256:deadbeef",
		},
		Withheld: []review.WithheldFile{{Path: "vendor/x.go", Reason: "workspace_hardlink_denied", Stage: "copy"}},
	}
}

// conformancePartialRefusal returns a committed write that refused one finding for a protected path:
// isError true on a state "complete" payload.
func conformancePartialRefusal() run.RemediateOutcome {
	out := conformanceReceipt("complete", true)
	out.Refusals = []review.ApplyRefusal{{
		Fingerprint: "sha1:c0ffee", File: ".env",
		Reason: review.ApplyRefusalProtectedPath, FindingID: "F2",
	}}
	out.Receipt.NotApplied = []run.AppliedFinding{{
		FindingID: "F2", File: ".env", State: string(review.StateReportedValid),
		Reason: review.ApplyRefusalProtectedPath,
	}}
	return out
}

// Every emitted payload validates against its tool's declared outputSchema.
func TestEmittedPayloadsSatisfyTheirDeclaredOutputSchema(t *testing.T) {
	schemas := map[string]*jsonschema.Schema{}
	for tool, literal := range map[string]string{
		toolReport:    reportResultSchema,
		toolRemediate: remediateResultSchema,
		toolRunResult: runResultSchema,
		toolRunStatus: runStatusSchema,
	} {
		s, err := jsonschema.Compile([]byte(literal))
		if err != nil {
			t.Fatalf("%s: its declared outputSchema does not compile: %v", tool, err)
		}
		schemas[tool] = s
	}

	halt := fault.New(fault.Model, "adapter reported a different model").WithHalt("E").WithReason("model_identity_mismatch")
	cancelErr := fault.Wrap(fault.Policy, "remediation cancelled before apply", fault.New(fault.Policy, "cancelled")).
		WithHalt("F").WithReason("remediate_cancelled")

	// A finished review record, so payloadFor returns the stored payload, as run_result does.
	reportRec := conformanceRecord(toolReport, string(review.ModeReport))
	remediateRec := conformanceRecord(toolRemediate, string(review.ModeApply))

	completePayload, _ := completeResult(reportRec, conformancePick(), conformanceView(nil), false, 1, true)
	inlinePayload, _ := completeResult(reportRec, conformancePick(), conformanceView(nil), true, 1, false)
	if _, ok := completePayload["findings"].([]map[string]any)[0]["grounding"]; !ok {
		t.Fatal("the fixture's finding carries grounding, but the payload does not, so the schema below never sees it")
	}
	haltPayload, _ := haltResult(reportRec, conformancePick(), conformanceView(halt), halt, false)
	haltCancelledPayload, _ := haltResult(reportRec, conformancePick(), conformanceView(halt), halt, true)
	// A refusal with no run id, as for an authority document refused before the run exists.
	refusal, _ := refusalResult("", fault.New(fault.Policy, "authority document cannot be resolved").
		WithHalt("policy").WithReason("authority_unreadable"))
	unknown, _ := refusalResult("run-nope", fault.New(fault.Usage, "unknown or expired runId").
		WithHalt("usage").WithReason("unknown_run_id"))

	reportRunning, _ := runningResult(reportRec, conformancePick(), 25)
	reportCancelled, _ := cancelledResult(reportRec, conformancePick(), 25)

	remediateRunning, _ := runningResult(remediateRec, panelPick{}, 25)
	remediateCancelledInline, _ := cancelledResult(remediateRec, panelPick{}, 25)

	verified := conformanceReceipt("complete", true)
	verified.Verification = &review.VerificationReport{
		Root: "/private/tmp/copy", Commands: []string{"go test ./..."},
		Before: []review.VerificationResult{{Command: "go test ./...", OK: true}},
		After:  []review.VerificationResult{{Command: "go test ./...", OK: false, ExitCode: 1, Output: "FAIL"}},
		Delta:  "broken", Note: "a record, not a verdict",
	}
	receiptComplete, _, _ := remediateResult(remediateRec, verified, nil, nil)
	if _, ok := receiptComplete["verification"]; !ok {
		t.Fatal("a fromRun receipt drops the verification record")
	}
	receiptRefused, _, refusedIsErr := remediateResult(remediateRec, conformancePartialRefusal(), nil, nil)
	if !refusedIsErr {
		t.Fatal("a partial refusal must ride isError; the payload below would then be declaring a clean success")
	}
	// run_status's projection of the same run, built by the handler from a registry record that finished
	// with that receipt.
	statusSrv := &Server{runs: newRegistry()}
	statusRec, aerr := statusSrv.runs.admit(remediateRec.ID, toolRemediate, remediateRec.Mode, "", "", "run-source", func() {})
	if aerr != nil {
		t.Fatal(aerr)
	}
	statusRec.finish(StateComplete, receiptRefused, "refused", true)
	statusRes, serr := statusSrv.runStatusHandler(t.Context(), &proto.Call{Arguments: json.RawMessage(`{"runId":"` + remediateRec.ID + `"}`)})
	if serr != nil {
		t.Fatal(serr)
	}
	refusedStatus := structuredOf(t, statusRes)
	if refusedStatus["refusedCount"] != 1 {
		t.Fatalf("run_status refusedCount = %v, want 1", refusedStatus["refusedCount"])
	}
	receiptPatch, _, _ := remediateResult(remediateRec, conformanceReceipt("complete", false), nil, nil)
	receiptHalted, _, _ := remediateResult(remediateRec, conformanceReceipt("halted", false), halt, nil)
	receiptCancelled, _, _ := remediateResult(remediateRec, conformanceReceipt("cancelled", false), cancelErr, nil)
	// The patch receipt with its resource link, so the schema must allow receipt.patchResource.
	receiptLinked, _, _ := remediateResult(remediateRec, conformanceReceipt("complete", false), nil,
		&proto.Resource{URI: proto.ResourceURI(remediateRec.ID, patchArtifactName), Name: remediateRec.ID + "/" + patchArtifactName, MimeType: "text/x-diff"})

	// The payload payloadFor builds for an unfinished run must include the panel echo the running branch
	// requires.
	srv := &Server{}
	reportRec.attachPick(conformancePick())
	runningFromRegistry := structuredOf(t, srv.payloadFor(reportRec))
	remediateRunningFromRegistry := structuredOf(t, srv.payloadFor(remediateRec))

	cases := []struct {
		name    string
		tools   []string
		payload map[string]any
	}{
		{"review complete", []string{toolReport, toolRunResult}, completePayload},
		{"review complete (inline workspace)", []string{toolReport, toolRunResult}, inlinePayload},
		{"review halted", []string{toolReport, toolRunResult}, haltPayload},
		{"review cancelled after the spend", []string{toolReport, toolRunResult}, haltCancelledPayload},
		{"pre-spend refusal (admission)", []string{toolReport, toolRemediate, toolRunResult}, refusal},
		{"unknown runId", []string{toolRunResult, toolRunStatus, toolRemediate}, unknown},
		{"review still running", []string{toolReport, toolRunResult}, reportRunning},
		{"review cancelled during the inline wait", []string{toolReport, toolRunResult}, reportCancelled},
		{"review still running, fetched from the registry", []string{toolRunResult}, runningFromRegistry},
		{"remediation still running", []string{toolRemediate, toolRunResult}, remediateRunning},
		{"remediation cancelled during the inline wait", []string{toolRemediate, toolRunResult}, remediateCancelledInline},
		{"remediation still running, fetched from the registry", []string{toolRunResult}, remediateRunningFromRegistry},
		{"remediation receipt (apply, committed)", []string{toolRemediate, toolRunResult}, receiptComplete},
		{"remediation receipt (apply, partial refusal)", []string{toolRemediate, toolRunResult}, receiptRefused},
		{"run_status for a partially-refused remediation", []string{toolRunStatus}, refusedStatus},
		{"remediation receipt (patch, nothing committed)", []string{toolRemediate, toolRunResult}, receiptPatch},
		{"remediation receipt (patch, with a resource link)", []string{toolRemediate, toolRunResult}, receiptLinked},
		{"remediation halted", []string{toolRemediate, toolRunResult}, receiptHalted},
		{"remediation cancelled in the write window", []string{toolRemediate, toolRunResult}, receiptCancelled},
	}
	for _, tc := range cases {
		for _, tool := range tc.tools {
			t.Run(tc.name+" → "+tool, func(t *testing.T) {
				if err := schemas[tool].ValidateGo(tc.payload); err != nil {
					t.Fatalf("this payload does not satisfy the outputSchema %s declares: %v", tool, err)
				}
			})
		}
	}
}

// The declared schemas reject three malformed payloads, so the table above is not passing because the
// schemas accept anything.
func TestTheDriftTheSchemaNowCatches(t *testing.T) {
	report, err := jsonschema.Compile([]byte(reportResultSchema))
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	rec := conformanceRecord(toolReport, string(review.ModeReport))

	// (1) A cancelled call built as the running shape with state overwritten matches no branch.
	oldCancelled, _ := runningResult(rec, conformancePick(), 25)
	oldCancelled["state"] = StateCancelled
	if err := report.Validate(mustRoundTrip(t, oldCancelled)); err == nil {
		t.Fatal("the old cancelled payload (running shape, state overwritten) validates — the schema has no teeth")
	}

	// (2) run_result on a running review without the panel echo, judged against review_report's schema
	// and against review_run_result's, whose remediation arm must not admit a review payload.
	runResult, err := jsonschema.Compile([]byte(runResultSchema))
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	noPanel := map[string]any{"runId": rec.ID, "state": StateRunning, "tool": rec.Tool, "mode": rec.Mode}
	if err := report.Validate(mustRoundTrip(t, noPanel)); err == nil {
		t.Fatal("a running payload with no panel echo validates — the governance field is not actually required")
	}
	if err := runResult.Validate(mustRoundTrip(t, noPanel)); err == nil {
		t.Fatal("review_run_result accepts a running review with no panel echo — it routes through the remediation arm")
	}

	// (3) A remediation receipt judged against the report schema.
	receipt, _, _ := remediateResult(conformanceRecord(toolRemediate, string(review.ModeApply)),
		conformanceReceipt("complete", true), nil, nil)
	if err := report.Validate(mustRoundTrip(t, receipt)); err == nil {
		t.Fatal("a remediation receipt validates against the REVIEW schema — the two shapes are not actually distinguished")
	}
}

func mustRoundTrip(t *testing.T, v map[string]any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return out
}

// structuredOf pulls the structuredContent off a CallToolResult.
func structuredOf(t *testing.T, res *proto.CallToolResult) map[string]any {
	t.Helper()
	m, ok := res.StructuredContent.(map[string]any)
	if !ok {
		t.Fatalf("structuredContent is %T, want map[string]any", res.StructuredContent)
	}
	return m
}

// authorityMaxItemsFromSchema reads maxItems from review_report's declared input schema, so the test
// covers the emitted JSON rather than the Go constant.
func authorityMaxItemsFromSchema(t *testing.T) int {
	t.Helper()
	var doc struct {
		OneOf []struct {
			Properties struct {
				Authority struct {
					MaxItems *int `json:"maxItems"`
				} `json:"authority"`
			} `json:"properties"`
		} `json:"oneOf"`
	}
	if err := json.Unmarshal([]byte(reportInputSchema), &doc); err != nil {
		t.Fatalf("review_report's declared input schema does not parse: %v", err)
	}
	if len(doc.OneOf) == 0 || doc.OneOf[0].Properties.Authority.MaxItems == nil {
		t.Fatalf("review_report's input schema declares no `authority.maxItems` — the bound a caller learns from the declaration has gone missing")
	}
	return *doc.OneOf[0].Properties.Authority.MaxItems
}

// The authority maxItems in the emitted schema equals authority.MaxDocs.
func TestAuthoritySchemaBoundMatchesEngineCap(t *testing.T) {
	if MaxAuthorityDocs != authority.MaxDocs {
		t.Fatalf("MaxAuthorityDocs = %d, but the engine enforces %d", MaxAuthorityDocs, authority.MaxDocs)
	}
	got := authorityMaxItemsFromSchema(t)
	if got != authority.MaxDocs {
		t.Fatalf("the `authority` input schema advertises maxItems %d, but the engine enforces %d — a caller who trusts the declaration meets a refusal it promised would not come", got, authority.MaxDocs)
	}
}
