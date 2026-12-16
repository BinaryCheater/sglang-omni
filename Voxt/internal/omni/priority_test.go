package omni

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sgl-project/sglang-omni/Voxt/internal/asr"
	"github.com/sgl-project/sglang-omni/Voxt/internal/omni/omnitest"
)

// waitRecord waits until the fake server recorded event.
func (f *fake) waitRecord(t *testing.T, event string) {
	t.Helper()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for timeout := time.After(10 * time.Second); len(f.records(event)) == 0; {
		select {
		case <-tick.C:
		case <-timeout:
			t.Fatalf("no %s", event)
		}
	}
}

// TestYieldingRefused: another app's use does not start while the user
// has one, also one without a model yet, and does not switch the model.
func TestYieldingRefused(t *testing.T) {
	prio := &asr.Priority{}
	f := newFake(t, omnitest.Opts{}, func(c *Config) { c.Priority = prio })
	app, cancel := asr.Yielding(t.Context())
	defer cancel()
	other := f.asr(t, ASRAccurate)

	recording := prio.StartUser()
	if _, err := other.Transcribe(app, asr.FileRequest{Audio: tone(time.Second, 0.3)}); !errors.Is(err, asr.ErrBusy) {
		t.Fatalf("while the user records: %v", err)
	}
	if n := len(f.records("launch")); n != 0 {
		t.Fatalf("%d servers started", n)
	}
	recording()

	release, err := f.asr(t, ASRFast).Hold(t.Context()) // a meeting
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Open(app, asr.StreamRequest{}); !errors.Is(err, asr.ErrBusy) {
		t.Fatalf("during a meeting: %v", err)
	}
	if r := f.rt.Running(); len(r) != 1 || r[0] != ASRFast {
		t.Fatalf("running %v", r)
	}
	release()
	if _, err := other.Transcribe(app, asr.FileRequest{Audio: tone(time.Second, 0.3)}); err != nil {
		t.Fatalf("after the meeting: %v", err)
	}
}

// TestUserPreempts: the user's use cancels another app's at once, held
// model and long Final alike, and gets its own model.
func TestUserPreempts(t *testing.T) {
	f := newFake(t, omnitest.Opts{Delay: time.Minute}, nil)
	app, cancel := asr.Yielding(t.Context())
	defer cancel()
	other := f.asr(t, ASRAccurate)
	release, err := other.Hold(app)
	if err != nil {
		t.Fatal(err)
	}
	context.AfterFunc(app, release)
	done := make(chan error, 1)
	go func() {
		_, err := other.Transcribe(app, asr.FileRequest{Audio: tone(time.Second, 0.3)})
		done <- err
	}()
	f.waitRecord(t, "final")
	started := time.Now()
	mine, err := f.asr(t, ASRFast).Hold(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer mine()
	if err := <-done; err == nil {
		t.Fatal("the other app's Final went on")
	}
	if cause := context.Cause(app); !errors.Is(cause, asr.ErrBusy) {
		t.Fatalf("cause %v", cause)
	}
	if d := time.Since(started); d > 30*time.Second {
		t.Fatalf("the user waited %v", d)
	}
	if r := f.rt.Running(); len(r) != 1 || r[0] != ASRFast {
		t.Fatalf("running %v", r)
	}
}

// TestUserPreemptsLoading: the user does not wait for another app's model
// to finish loading.
func TestUserPreemptsLoading(t *testing.T) {
	f := newFake(t, omnitest.Opts{Load: 2 * time.Second}, nil)
	app, cancel := asr.Yielding(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := f.asr(t, ASRAccurate).Hold(app)
		done <- err
	}()
	f.waitRecord(t, "launch")
	started := time.Now()
	mine, err := f.asr(t, ASRFast).Hold(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer mine()
	if err := <-done; !errors.Is(err, asr.ErrBusy) {
		t.Fatalf("the other app got %v", err)
	}
	if d := time.Since(started); d > 3500*time.Millisecond { // one load, not two
		t.Fatalf("the user waited %v", d)
	}
}
