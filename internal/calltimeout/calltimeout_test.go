package calltimeout

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Tim-Butterfield/modelcall"
)

func TestCheck(t *testing.T) {
	for _, ok := range []time.Duration{time.Second, Default, Max} {
		if err := Check(ok); err != nil {
			t.Errorf("%v refused: %v", ok, err)
		}
	}
	for _, bad := range []time.Duration{0, -time.Minute, 500 * time.Millisecond, Max + time.Second, 90*time.Second + time.Millisecond} {
		if err := Check(bad); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

func TestCheckSeconds(t *testing.T) {
	n := func(v int) *int { return &v }
	if d, err := CheckSeconds(nil, time.Minute, "f"); err != nil || d != 0 {
		t.Errorf("absent: %v %v, want the default (0)", d, err)
	}
	if d, err := CheckSeconds(n(60), time.Hour, "f"); err != nil || d != time.Minute {
		t.Errorf("60: %v %v", d, err)
	}
	for _, bad := range []int{0, -1, int(Max/time.Second) + 1, math.MaxInt} {
		if _, err := CheckSeconds(n(bad), 10*Max, "callTimeoutSeconds"); err == nil || !strings.Contains(err.Error(), "callTimeoutSeconds must be between 1 and 7200") {
			t.Errorf("%d: %v", bad, err)
		}
	}
	_, err := CheckSeconds(n(1200), 10*time.Minute, "callTimeoutSeconds")
	if err == nil || !strings.Contains(err.Error(), "--turn-timeout") {
		t.Errorf("a limit above the turn budget must be refused naming --turn-timeout: %v", err)
	}
	if _, err := CheckSeconds(n(600), 10*time.Minute, "f"); err != nil {
		t.Errorf("a limit equal to the turn budget is allowed: %v", err)
	}
}

func TestEffective(t *testing.T) {
	if got := Effective(0); got != Default {
		t.Errorf("Effective(0) = %v, want %v", got, Default)
	}
	if got := Effective(time.Hour); got != time.Hour {
		t.Errorf("Effective(1h) = %v", got)
	}
}

func TestHit_IgnoresTheCallersDeadline(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := modelcall.Result{ExitCode: modelcall.ExitCodeTimeout}
	if Hit(ctx, context.DeadlineExceeded, r, time.Hour, time.Minute) {
		t.Error("a run whose own context ended is not a per-call timeout")
	}
	if Hit(context.Background(), errors.New("boom"), r, time.Hour, time.Minute) {
		t.Error("a non-deadline error is not a per-call timeout")
	}
	if Hit(context.Background(), context.DeadlineExceeded, r, time.Second, time.Minute) {
		t.Error("a deadline before the whole limit is an adapter's own shorter deadline, not the per-call limit")
	}
	if !Hit(context.Background(), context.DeadlineExceeded, r, time.Minute, time.Minute) {
		t.Error("a deadline after the whole limit is a per-call timeout")
	}
}
