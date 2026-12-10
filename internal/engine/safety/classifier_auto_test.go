package safety

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeAutoClassifier is a scripted AutoClassifier seam for policy tests.
type fakeAutoClassifier struct {
	verdict ClassifierVerdict
	modelID string
	err     error
	block   bool // block until ctx is done (timeout simulation)
	calls   atomic.Int32
	lastReq ClassifierRequest
}

func (f *fakeAutoClassifier) Classify(ctx context.Context, req ClassifierRequest) (ClassifierResponse, error) {
	f.calls.Add(1)
	f.lastReq = req
	if f.block {
		<-ctx.Done()
		return ClassifierResponse{}, ctx.Err()
	}
	if f.err != nil {
		return ClassifierResponse{ModelID: f.modelID}, f.err
	}
	return ClassifierResponse{Verdict: f.verdict, ModelID: f.modelID}, nil
}

// clearUnattendedEnv neutralizes CI/unattended env signals so interactive
// test cases are deterministic on CI runners.
func clearUnattendedEnv(t *testing.T) {
	t.Helper()
	for _, name := range append([]string{"CI", "REFLECT_CLASSIFIER_UNATTENDED"}, classifierUnattendedEnvVars...) {
		t.Setenv(name, "")
	}
}

// newClassifierEngine builds a Semi engine (deterministic-safe calls allow,
// unknown Bash prompts) with classifier auto enabled and a recording prompt.
func newClassifierEngine(t *testing.T, fake *fakeAutoClassifier, promptApprove bool) (*PermissionEngine, *atomic.Int32) {
	t.Helper()
	clearUnattendedEnv(t)
	pe := NewPermissionEngine()
	pe.Autonomy = AutonomySemi
	pe.ClassifierAuto = true
	if fake != nil {
		pe.AutoClassifier = fake
	}
	promptCalls := &atomic.Int32{}
	pe.PromptFn = func(req PermissionRequest) {
		promptCalls.Add(1)
		req.Response <- promptApprove
	}
	return pe, promptCalls
}

func bashGrep() ToolCallInfo {
	return ToolCallInfo{Name: "Bash", Args: map[string]interface{}{"command": "grep -rn pattern internal/"}}
}

func TestClassifierAuto_ApproveAllowsAndAudits(t *testing.T) {
	fake := &fakeAutoClassifier{verdict: VerdictApprove, modelID: "fake-model-1"}
	pe, promptCalls := newClassifierEngine(t, fake, false)

	d := pe.CheckToolDecision(context.Background(), bashGrep())
	if d.Outcome != DecisionAllow || d.Reason != ReasonClassifierApproved {
		t.Fatalf("decision = %v/%v (%q), want allow/classifier_approved", d.Outcome, d.Reason, d.Message)
	}
	if promptCalls.Load() != 0 {
		t.Fatal("user prompt must not be consulted on classifier approve")
	}
	if fake.lastReq.Deterministic != "unknown" {
		t.Fatalf("deterministic label = %q, want unknown for non-allowlisted grep", fake.lastReq.Deterministic)
	}

	entries := pe.ClassifierAuditRecent(10)
	if len(entries) != 1 {
		t.Fatalf("audit entries = %d, want 1", len(entries))
	}
	e := entries[0]
	if e.Verdict != "approve" || e.ModelID != "fake-model-1" || e.Reason != ReasonClassifierApproved {
		t.Fatalf("audit entry = %+v, want approve/fake-model-1/classifier_approved", e)
	}
	// Args are hashed, never stored raw.
	if len(e.ArgsHash) != 64 || strings.Contains(e.ArgsHash, "grep") {
		t.Fatalf("args hash = %q, want 64-char hex without raw args", e.ArgsHash)
	}
	if e.ArgsHash != ClassifierArgsHash("Bash", bashGrep().Args) {
		t.Fatal("audit args hash does not match ClassifierArgsHash")
	}
}

func TestClassifierAuto_DenyDenies(t *testing.T) {
	fake := &fakeAutoClassifier{verdict: VerdictDeny, modelID: "fake-model-1"}
	pe, promptCalls := newClassifierEngine(t, fake, true)

	d := pe.CheckToolDecision(context.Background(), bashGrep())
	if d.Outcome != DecisionDeny || d.Reason != ReasonClassifierDenied {
		t.Fatalf("decision = %v/%v, want deny/classifier_denied", d.Outcome, d.Reason)
	}
	if promptCalls.Load() != 0 {
		t.Fatal("classifier deny must fail closed without prompting")
	}
}

func TestClassifierAuto_ErrorTimeoutAndGarbageDeny(t *testing.T) {
	cases := []struct {
		name string
		fake *fakeAutoClassifier
	}{
		{name: "seam error", fake: &fakeAutoClassifier{err: errors.New("boom")}},
		{name: "garbage verdict", fake: &fakeAutoClassifier{verdict: VerdictUnknown, modelID: "m"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pe, _ := newClassifierEngine(t, tc.fake, true)
			d := pe.CheckToolDecision(context.Background(), bashGrep())
			if d.Outcome != DecisionDeny || d.Reason != ReasonClassifierUnavailable {
				t.Fatalf("decision = %v/%v (%q), want deny/classifier_unavailable", d.Outcome, d.Reason, d.Message)
			}
		})
	}

	t.Run("timeout", func(t *testing.T) {
		pe, _ := newClassifierEngine(t, &fakeAutoClassifier{block: true}, true)
		pe.ClassifierTimeout = 20 * time.Millisecond
		start := time.Now()
		d := pe.CheckToolDecision(context.Background(), bashGrep())
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("timeout decision took %v, want prompt fail-closed near 20ms", elapsed)
		}
		if d.Outcome != DecisionDeny || d.Reason != ReasonClassifierUnavailable {
			t.Fatalf("decision = %v/%v, want deny/classifier_unavailable", d.Outcome, d.Reason)
		}
	})
}

func TestParseClassifierVerdict(t *testing.T) {
	cases := map[string]ClassifierVerdict{
		"approve":                       VerdictApprove,
		"Approve.":                      VerdictApprove,
		"approved because it is a read": VerdictApprove,
		"allow":                         VerdictApprove,
		"deny":                          VerdictDeny,
		"denied: touches secrets":       VerdictDeny,
		`{"verdict":"deny"}`:            VerdictDeny,
		`{"decision":"approve"}`:        VerdictApprove,
		"```approve```":                 VerdictApprove,
		"sure thing!":                   VerdictUnknown,
		"":                              VerdictUnknown,
		"maybe later":                   VerdictUnknown,
	}
	for raw, want := range cases {
		if got := ParseClassifierVerdict(raw); got != want {
			t.Errorf("ParseClassifierVerdict(%q) = %v, want %v", raw, got, want)
		}
	}
}

func TestClassifierAuto_DangerousNeedsAllowlist(t *testing.T) {
	forcePush := ToolCallInfo{Name: "Bash", Args: map[string]interface{}{"command": "git push --force origin main"}}

	t.Run("classifier approve alone cannot approve force-push", func(t *testing.T) {
		fake := &fakeAutoClassifier{verdict: VerdictApprove, modelID: "m"}
		pe, _ := newClassifierEngine(t, fake, true)
		d := pe.CheckToolDecision(context.Background(), forcePush)
		if d.Outcome != DecisionDeny {
			t.Fatalf("decision = %v/%v, want deny (existing destructive hard-deny)", d.Outcome, d.Reason)
		}
		if fake.calls.Load() != 0 {
			t.Fatal("classifier must not be consulted for a non-allowlisted destructive command")
		}
	})

	t.Run("allowlist plus classifier approve allows", func(t *testing.T) {
		fake := &fakeAutoClassifier{verdict: VerdictApprove, modelID: "m"}
		pe, _ := newClassifierEngine(t, fake, false)
		pe.ClassifierAllowDangerous = []string{"Bash(git push --force*)"}
		d := pe.CheckToolDecision(context.Background(), forcePush)
		if d.Outcome != DecisionAllow || d.Reason != ReasonClassifierApproved {
			t.Fatalf("decision = %v/%v (%q), want allow/classifier_approved", d.Outcome, d.Reason, d.Message)
		}
	})

	t.Run("allowlist plus remembered allow still needs classifier approve", func(t *testing.T) {
		fake := &fakeAutoClassifier{verdict: VerdictDeny, modelID: "m"}
		pe, _ := newClassifierEngine(t, fake, false)
		pe.ClassifierAllowDangerous = []string{"Bash(git push --force*)"}
		pe.Memory.AlwaysAllowPattern("Bash:git push --force*")
		d := pe.CheckToolDecision(context.Background(), forcePush)
		if d.Outcome != DecisionDeny || d.Reason != ReasonClassifierDenied {
			t.Fatalf("decision = %v/%v, want deny/classifier_denied (rule alone cannot grant)", d.Outcome, d.Reason)
		}
	})

	t.Run("supplementary prod deploy blocked without allowlist", func(t *testing.T) {
		fake := &fakeAutoClassifier{verdict: VerdictApprove, modelID: "m"}
		pe, _ := newClassifierEngine(t, fake, true)
		tc := ToolCallInfo{Name: "Bash", Args: map[string]interface{}{"command": "terraform apply -auto-approve -var env=prod"}}
		d := pe.CheckToolDecision(context.Background(), tc)
		if d.Outcome != DecisionDeny || d.Reason != ReasonClassifierDangerousBlocked {
			t.Fatalf("decision = %v/%v (%q), want deny/classifier_dangerous_blocked", d.Outcome, d.Reason, d.Message)
		}
		if fake.calls.Load() != 0 {
			t.Fatal("classifier must not be consulted when dangerous allowlist does not match")
		}
		entries := pe.ClassifierAuditRecent(10)
		if len(entries) != 1 || entries[0].Reason != ReasonClassifierDangerousBlocked {
			t.Fatalf("audit = %+v, want one dangerous-blocked entry", entries)
		}
	})
}

func TestClassifierAuto_Unattended(t *testing.T) {
	t.Run("unavailable seam denies unattended", func(t *testing.T) {
		pe, promptCalls := newClassifierEngine(t, nil, true)
		pe.AutoClassifier = nil
		pe.Unattended = true
		d := pe.CheckToolDecision(context.Background(), bashGrep())
		if d.Outcome != DecisionDeny || d.Reason != ReasonClassifierUnavailable {
			t.Fatalf("decision = %v/%v, want deny/classifier_unavailable", d.Outcome, d.Reason)
		}
		if promptCalls.Load() != 0 {
			t.Fatal("unattended deny must not prompt")
		}
	})

	t.Run("unavailable seam falls back to prompt interactively", func(t *testing.T) {
		pe, promptCalls := newClassifierEngine(t, nil, true)
		pe.AutoClassifier = nil
		d := pe.CheckToolDecision(context.Background(), bashGrep())
		if d.Outcome != DecisionAllow || d.Reason != ReasonUserPrompt {
			t.Fatalf("decision = %v/%v, want allow/user_prompt", d.Outcome, d.Reason)
		}
		if promptCalls.Load() != 1 {
			t.Fatal("interactive unavailable seam must surface to the user")
		}
	})

	t.Run("unattended approve allows without prompt (exec style)", func(t *testing.T) {
		fake := &fakeAutoClassifier{verdict: VerdictApprove, modelID: "m"}
		pe, promptCalls := newClassifierEngine(t, fake, false) // deny-all prompt, like exec
		pe.Unattended = true
		d := pe.CheckToolDecision(context.Background(), bashGrep())
		if d.Outcome != DecisionAllow || d.Reason != ReasonClassifierApproved {
			t.Fatalf("decision = %v/%v, want allow/classifier_approved", d.Outcome, d.Reason)
		}
		if promptCalls.Load() != 0 {
			t.Fatal("classifier approve must not reach the deny-all prompt")
		}
	})

	t.Run("context marker counts as unattended", func(t *testing.T) {
		pe, _ := newClassifierEngine(t, nil, true)
		pe.AutoClassifier = nil
		ctx := WithClassifierUnattended(context.Background())
		d := pe.CheckToolDecision(ctx, bashGrep())
		if d.Outcome != DecisionDeny || d.Reason != ReasonClassifierUnavailable {
			t.Fatalf("decision = %v/%v, want deny/classifier_unavailable", d.Outcome, d.Reason)
		}
	})
}

func TestClassifierAuto_LoopGuard(t *testing.T) {
	fake := &fakeAutoClassifier{verdict: VerdictDeny, modelID: "m"}
	pe, promptCalls := newClassifierEngine(t, fake, true)

	for i := 0; i < ClassifierLoopGuardLimit; i++ {
		d := pe.CheckToolDecision(context.Background(), bashGrep())
		if d.Outcome != DecisionDeny || d.Reason != ReasonClassifierDenied {
			t.Fatalf("call %d: decision = %v/%v, want classifier deny", i+1, d.Outcome, d.Reason)
		}
	}
	if !pe.ClassifierLoopGuardTripped() {
		t.Fatal("loop guard must trip after consecutive denials")
	}
	// Next call surfaces to the user instead of asking the classifier again.
	d := pe.CheckToolDecision(context.Background(), bashGrep())
	if d.Outcome != DecisionAllow || d.Reason != ReasonUserPrompt {
		t.Fatalf("tripped decision = %v/%v, want allow/user_prompt", d.Outcome, d.Reason)
	}
	if fake.calls.Load() != ClassifierLoopGuardLimit {
		t.Fatalf("classifier calls = %d, want %d (guard stops asking)", fake.calls.Load(), ClassifierLoopGuardLimit)
	}
	if promptCalls.Load() != 1 {
		t.Fatalf("prompt calls = %d, want 1 surface after trip", promptCalls.Load())
	}

	pe.ResetClassifierLoopGuard()
	if pe.ClassifierLoopGuardTripped() {
		t.Fatal("reset must clear the loop guard")
	}
	d = pe.CheckToolDecision(context.Background(), bashGrep())
	if d.Outcome != DecisionDeny || fake.calls.Load() != ClassifierLoopGuardLimit+1 {
		t.Fatalf("after reset: decision=%v calls=%d, want deny with classifier consulted", d.Outcome, fake.calls.Load())
	}
}

func TestClassifierAuto_ApprovalResetsConsecutiveDenials(t *testing.T) {
	fake := &fakeAutoClassifier{verdict: VerdictDeny, modelID: "m"}
	pe, _ := newClassifierEngine(t, fake, true)
	pe.CheckToolDecision(context.Background(), bashGrep())
	pe.CheckToolDecision(context.Background(), bashGrep())
	fake.verdict = VerdictApprove
	if d := pe.CheckToolDecision(context.Background(), bashGrep()); d.Outcome != DecisionAllow {
		t.Fatalf("approve call decision = %v, want allow", d.Outcome)
	}
	fake.verdict = VerdictDeny
	pe.CheckToolDecision(context.Background(), bashGrep())
	if pe.ClassifierLoopGuardTripped() {
		t.Fatal("an approval must reset the consecutive-denial count")
	}
}

func TestClassifierAuto_DisabledIsZeroChange(t *testing.T) {
	clearUnattendedEnv(t)
	fake := &fakeAutoClassifier{verdict: VerdictApprove, modelID: "m"}
	pe := NewPermissionEngine()
	pe.Autonomy = AutonomySemi
	pe.AutoClassifier = fake // wired but ClassifierAuto stays false
	promptCalls := &atomic.Int32{}
	pe.PromptFn = func(req PermissionRequest) {
		promptCalls.Add(1)
		req.Response <- false
	}

	// Deterministic-safe Bash still auto-allows with no classifier consult.
	d := pe.CheckToolDecision(context.Background(), ToolCallInfo{Name: "Bash", Args: map[string]interface{}{"command": "git status"}})
	if d.Outcome != DecisionAllow || d.Reason != ReasonAutonomy {
		t.Fatalf("safe bash decision = %v/%v, want allow/autonomy", d.Outcome, d.Reason)
	}
	// Unknown Bash still prompts (denied here by the fake user).
	d = pe.CheckToolDecision(context.Background(), bashGrep())
	if d.Outcome != DecisionDeny || d.Reason != ReasonUserPrompt {
		t.Fatalf("unknown bash decision = %v/%v, want deny/user_prompt", d.Outcome, d.Reason)
	}
	// Destructive still hard-denies.
	d = pe.CheckToolDecision(context.Background(), ToolCallInfo{Name: "Bash", Args: map[string]interface{}{"command": "rm -rf /tmp/x"}})
	if d.Outcome != DecisionDeny {
		t.Fatalf("destructive decision = %v, want deny", d.Outcome)
	}
	if fake.calls.Load() != 0 {
		t.Fatal("disabled classifier must never be consulted")
	}
	if entries := pe.ClassifierAuditRecent(10); len(entries) != 0 {
		t.Fatalf("disabled classifier audit entries = %d, want 0", len(entries))
	}
}

func TestClassifierAuto_PreviewDoesNotConsult(t *testing.T) {
	fake := &fakeAutoClassifier{verdict: VerdictApprove, modelID: "m"}
	pe, _ := newClassifierEngine(t, fake, true)

	d := pe.EvaluateTool(context.Background(), bashGrep())
	if d.Outcome != DecisionAsk {
		t.Fatalf("preview decision = %v/%v, want ask (classifier is execution-only)", d.Outcome, d.Reason)
	}
	if fake.calls.Load() != 0 {
		t.Fatal("preview evaluation must not consult the classifier")
	}
}

func TestClassifierAuto_SnapshotCarriesPolicy(t *testing.T) {
	fake := &fakeAutoClassifier{verdict: VerdictApprove, modelID: "m"}
	src, _ := newClassifierEngine(t, fake, true)
	src.ClassifierAllowDangerous = []string{"Bash(git push --force*)"}
	src.Unattended = true
	snap := src.Snapshot()
	if !snap.ClassifierAuto || !snap.Unattended || len(snap.ClassifierAllowDangerous) != 1 {
		t.Fatalf("snapshot classifier fields = %+v", snap)
	}

	dst := NewPermissionEngine()
	dst.Autonomy = AutonomySemi
	dst.AutoClassifier = fake
	dst.PromptFn = func(req PermissionRequest) { req.Response <- false }
	d := dst.CheckToolSnapshot(context.Background(), bashGrep(), snap)
	if d.Outcome != DecisionAllow || d.Reason != ReasonClassifierApproved {
		t.Fatalf("snapshot decision = %v/%v, want allow/classifier_approved", d.Outcome, d.Reason)
	}
}

func TestClassifierAuto_EnvGate(t *testing.T) {
	getenv := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}
	if !ClassifierAutoEnvEnabled(getenv(map[string]string{"REFLECT_CLASSIFIER_AUTO": "1"})) {
		t.Fatal("REFLECT_CLASSIFIER_AUTO=1 must enable the env gate")
	}
	for _, v := range []string{"", "0", "true", "yes"} {
		if ClassifierAutoEnvEnabled(getenv(map[string]string{"REFLECT_CLASSIFIER_AUTO": v})) {
			t.Fatalf("REFLECT_CLASSIFIER_AUTO=%q must not open the env gate (only \"1\")", v)
		}
	}
}

func TestIsClassifierDangerousCommand(t *testing.T) {
	dangerous := []string{
		"rm -rf /tmp/x",
		"git push --force origin main",
		"git push -f origin main",
		"rm -r ./build",
		"terraform apply -auto-approve",
		"kubectl apply -f k8s/",
		"deploy to prod now",
		"vercel --prod",
	}
	for _, cmd := range dangerous {
		if !IsClassifierDangerousCommand(cmd) {
			t.Errorf("%q must be classifier-dangerous", cmd)
		}
	}
	safe := []string{"git status", "go test ./...", "grep -rn x .", "echo deploy notes"}
	for _, cmd := range safe {
		if IsClassifierDangerousCommand(cmd) {
			t.Errorf("%q must not be classifier-dangerous", cmd)
		}
	}
}

func TestClassifierAuditLogFormatShowsHashOnlyFields(t *testing.T) {
	l := newClassifierAuditLog(4)
	l.record(ClassifierAuditEntry{
		Time: time.Date(2026, 12, 10, 9, 30, 15, 0, time.UTC), Tool: "Bash",
		ArgsHash: "abc123hash", Verdict: "approve", ModelID: "fake-model-1",
		Latency: 1500 * time.Microsecond, Reason: ReasonClassifierApproved,
	})
	l.record(ClassifierAuditEntry{
		Time: time.Date(2026, 12, 10, 9, 31, 0, 0, time.UTC), Tool: "Write",
		ArgsHash: "def456hash", Verdict: "deny", ModelID: "",
		Latency: 0, Reason: ReasonClassifierDenied,
	})

	out := l.Format(50)
	for _, fragment := range []string{
		"Classifier Audit (last 2):",
		"[09:30:15] Bash verdict=approve reason=classifier_approved model=fake-model-1 latency=1.5ms args_sha256=abc123hash",
		"[09:31:00] Write verdict=deny reason=classifier_denied model=- latency=0s args_sha256=def456hash",
	} {
		if !strings.Contains(out, fragment) {
			t.Fatalf("format %q missing %q", out, fragment)
		}
	}
}

func TestClassifierAuditLogFormatEmptyAndNil(t *testing.T) {
	if got := newClassifierAuditLog(4).Format(50); got != "No classifier decisions recorded yet." {
		t.Fatalf("empty format = %q, want empty-audit message", got)
	}
	var l *classifierAuditLog
	if got := l.Format(50); got != "No classifier decisions recorded yet." {
		t.Fatalf("nil format = %q, want empty-audit message", got)
	}
}
