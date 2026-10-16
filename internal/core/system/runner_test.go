package system

import (
	"testing"
	"time"
)

type observedSystem struct {
	phase Phase
	calls []time.Duration
}

func (s *observedSystem) Phase() Phase            { return s.phase }
func (s *observedSystem) Update(dt time.Duration) { s.calls = append(s.calls, dt) }

func TestDiagnosticsPreservePhaseAndDelta(t *testing.T) {
	r := NewRunner()
	input := &observedSystem{phase: PhaseInput}
	update := &observedSystem{phase: PhaseUpdate}
	r.Register(update)
	r.Register(input)
	var seen []System
	r.Observe = func(s System, elapsed time.Duration) {
		if elapsed < 0 {
			t.Fatal("negative elapsed")
		}
		seen = append(seen, s)
	}
	r.TickPhase(PhaseInput, 0)
	r.Tick(200 * time.Millisecond)
	if len(seen) != 3 || seen[0] != input || seen[1] != input || seen[2] != update {
		t.Fatal("diagnostics changed phase execution", seen)
	}
	if len(input.calls) != 2 || input.calls[0] != 0 || input.calls[1] != 200*time.Millisecond || len(update.calls) != 1 || update.calls[0] != 200*time.Millisecond {
		t.Fatal("diagnostics changed dt")
	}
	r.Observe = nil
	r.TickPhase(PhaseInput, 0)
	if len(seen) != 3 || len(input.calls) != 3 {
		t.Fatal("disabled observer still executed")
	}
}

type queuedSystem struct {
	observedSystem
	pending  int
	executed int
}

func (s *queuedSystem) ProcessPending()         { s.executed += s.pending; s.pending = 0 }
func (s *queuedSystem) Update(dt time.Duration) { s.observedSystem.Update(dt); s.ProcessPending() }

func TestPollExecutesPendingWithoutAdvancingPeriodicTime(t *testing.T) {
	r := NewRunner()
	input := &observedSystem{phase: PhaseInput}
	output := &observedSystem{phase: PhaseOutput}
	action := &queuedSystem{observedSystem: observedSystem{phase: PhaseUpdate}, pending: 1}
	ai := &observedSystem{phase: PhaseUpdate}
	r.Register(input)
	r.Register(action)
	r.Register(ai)
	r.Register(output)
	r.PollInput()
	if action.executed != 1 || action.pending != 0 || len(output.calls) != 1 {
		t.Fatal("pending request not completed and flushed within poll")
	}
	for i := 0; i < 99; i++ {
		r.PollInput()
	}
	if action.executed != 1 || len(ai.calls) != 0 || len(action.calls) != 0 {
		t.Fatal("poll repeated action or advanced periodic time")
	}
	r.Tick(200 * time.Millisecond)
	if action.executed != 1 || len(ai.calls) != 1 || ai.calls[0] != 200*time.Millisecond || len(action.calls) != 1 || action.calls[0] != 200*time.Millisecond {
		t.Fatal("world cadence changed")
	}
}
