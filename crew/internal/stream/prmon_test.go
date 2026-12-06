package stream

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/prmon"
)

func prmonLane(t *testing.T, state string, run func(context.Context, prmon.Options)) *lane {
	t.Helper()
	p := fixture(t)
	p.State = state
	return startLane(t, p, entryStub(t, map[string]string{"watch": parkedWatch("0")}), Request{}, laneOpts{prmon: prmonHooks{run: run}})
}

func TestPRMonitorGetsCrewPathsAndStopsWithLane(t *testing.T) {
	state := t.TempDir()
	got := make(chan prmon.Options, 1)
	ctxs := make(chan context.Context, 1)
	returned := make(chan struct{})
	l := prmonLane(t, state, func(ctx context.Context, o prmon.Options) {
		got <- o
		ctxs <- ctx
		<-ctx.Done()
		close(returned)
	})
	var o prmon.Options
	select {
	case o = <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("the monitor was not started")
	}
	ctx := <-ctxs
	if o.Crew != "c1" || o.Log != l.paths.Log || o.StateRoot != state || o.FallbackCommon != l.paths.Common {
		t.Errorf("options = %+v", o)
	}
	if want := filepath.Join(l.paths.CrewDir("c1"), "prmon.json"); o.StateFile != want {
		t.Errorf("StateFile = %q, want %q", o.StateFile, want)
	}
	if ctx.Err() != nil {
		t.Fatal("ctx cancelled while the lane runs")
	}
	l.stop()
	select {
	case <-returned:
	default:
		t.Error("the lane stopped without the monitor returning")
	}
	if l.rc != 0 {
		t.Errorf("rc = %d", l.rc)
	}
}

func TestPRMonitorReportsDedupeOnCause(t *testing.T) {
	reported := make(chan struct{})
	l := prmonLane(t, t.TempDir(), func(ctx context.Context, o prmon.Options) {
		o.Report("read", "pr monitor: HTTP 502 for PR 12")
		o.Report("read", "pr monitor: HTTP 503 for PR 34")
		close(reported)
		<-ctx.Done()
	})
	<-reported
	l.waitKind("error", 1)
	l.stop()
	errs := l.ofKind("error")
	if len(errs) != 1 || errs[0]["rc"] != float64(1) || errs[0]["crew"] != "c1" {
		t.Fatalf("error lines = %v", errs)
	}
}

func TestPRMonitorReportsOneLinePerCause(t *testing.T) {
	reported := make(chan struct{})
	l := prmonLane(t, t.TempDir(), func(ctx context.Context, o prmon.Options) {
		o.Report("read", "a")
		o.Report("state", "b")
		o.Report("read", "c")
		o.Report("state", "d")
		close(reported)
		<-ctx.Done()
	})
	<-reported
	l.waitKind("error", 2)
	l.stop()
	if errs := l.ofKind("error"); len(errs) != 2 {
		t.Fatalf("error lines = %v, want 2", errs)
	}
}

func TestPRMonitorNotStartedWithoutStateRoot(t *testing.T) {
	called := make(chan struct{}, 1)
	l := prmonLane(t, "", func(context.Context, prmon.Options) { called <- struct{}{} })
	l.stop()
	select {
	case <-called:
		t.Error("the monitor ran with no state root")
	default:
	}
}

func TestPRMonitorTargetReportsKeyOnDetail(t *testing.T) {
	reported := make(chan struct{})
	l := prmonLane(t, t.TempDir(), func(ctx context.Context, o prmon.Options) {
		o.Report("target", "skipped w1")
		o.Report("target", "skipped w1")
		o.Report("target", "skipped w2")
		close(reported)
		<-ctx.Done()
	})
	<-reported
	l.waitKind("error", 2)
	l.stop()
	if errs := l.ofKind("error"); len(errs) != 2 {
		t.Fatalf("error lines = %v, want 2", errs)
	}
}
