package buswatch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type stubWatcher struct{ ch chan struct{} }

func (s *stubWatcher) Events() <-chan struct{} { return s.ch }
func (s *stubWatcher) Close() error            { return nil }

func wakerWith(w Watcher) *Waker {
	return newWaker("unused", func(string) (Watcher, error) { return w, nil })
}

func waitDone(t *testing.T, ctx context.Context, d time.Duration) bool {
	t.Helper()
	select {
	case <-ctx.Done():
		return true
	case <-time.After(d):
		return false
	}
}

func TestWakerAppendWakes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	writeFile(t, path, "{}\n")
	w := NewWaker(path)
	defer func() { _ = w.Close() }()

	ctx, stop := w.WakeCtx(context.Background())
	defer stop()
	go func() {
		time.Sleep(50 * time.Millisecond)
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return
		}
		_, _ = f.WriteString("{}\n")
		_ = f.Close()
	}()
	if !waitDone(t, ctx, 5*time.Second) {
		t.Fatal("append did not wake")
	}
}

func TestWakerSilentWatcherNeverWakes(t *testing.T) {
	w := wakerWith(&stubWatcher{ch: make(chan struct{})})
	ctx, stop := w.WakeCtx(context.Background())
	defer stop()
	if waitDone(t, ctx, 200*time.Millisecond) {
		t.Fatal("silent watcher woke")
	}
}

func TestWakerRenameOverWakes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "events.jsonl")
	writeFile(t, path, "{}\n")
	w := NewWaker(path)
	defer func() { _ = w.Close() }()

	ctx, stop := w.WakeCtx(context.Background())
	defer stop()
	tmp := filepath.Join(dir, "events.tmp")
	writeFile(t, tmp, "{}\n{}\n")
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
	if !waitDone(t, ctx, 5*time.Second) {
		t.Fatal("rename-over did not wake")
	}
}

func TestWakerClosedEventsNeverWakes(t *testing.T) {
	ch := make(chan struct{})
	close(ch)
	w := wakerWith(&stubWatcher{ch: ch})
	ctx, stop := w.WakeCtx(context.Background())
	defer stop()
	if waitDone(t, ctx, 200*time.Millisecond) {
		t.Fatal("closed events woke")
	}
}

func TestWakerFailingCtorNeverWakes(t *testing.T) {
	w := newWaker("unused", func(string) (Watcher, error) { return nil, errors.New("refused") })
	defer func() { _ = w.Close() }()
	ctx, stop := w.WakeCtx(context.Background())
	defer stop()
	if waitDone(t, ctx, 200*time.Millisecond) {
		t.Fatal("refused watch woke")
	}
}

func TestWakerParentCancelEndsCtx(t *testing.T) {
	w := wakerWith(&stubWatcher{ch: make(chan struct{})})
	parent, cancel := context.WithCancel(context.Background())
	ctx, stop := w.WakeCtx(parent)
	defer stop()
	cancel()
	if !waitDone(t, ctx, time.Second) {
		t.Fatal("parent cancel did not end ctx")
	}
}

func TestWakerBurstYieldsOneWakePerGap(t *testing.T) {
	ch := make(chan struct{}, 8)
	w := wakerWith(&stubWatcher{ch: ch})
	w.minGap = 150 * time.Millisecond
	var fired []time.Time
	for range 3 {
		ctx, stop := w.WakeCtx(context.Background())
		ch <- struct{}{}
		if !waitDone(t, ctx, 2*time.Second) {
			t.Fatal("no wake")
		}
		fired = append(fired, time.Now())
		stop()
	}
	for i := 1; i < len(fired); i++ {
		if gap := fired[i].Sub(fired[i-1]); gap < 140*time.Millisecond {
			t.Errorf("wakes %d and %d only %v apart", i-1, i, gap)
		}
	}
}
