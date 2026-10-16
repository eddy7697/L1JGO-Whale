package system

import (
	"sort"
	"time"
)

// Runner executes systems in phase order each tick.
type Runner struct {
	systems []System
	sorted  bool
	// Observe is optional, synchronous and owned by the game-loop goroutine.
	// Production has no timing calls when diagnostics are disabled.
	Observe func(System, time.Duration)
}

func NewRunner() *Runner {
	return &Runner{
		systems: make([]System, 0, 16),
	}
}

func (r *Runner) Register(s System) {
	r.systems = append(r.systems, s)
	r.sorted = false
}

func (r *Runner) Tick(dt time.Duration) {
	r.ensureSorted()
	for _, s := range r.systems {
		r.update(s, dt)
	}
}

// TickPhase 只執行指定 Phase 的 System。
// 用於高頻輸入輪詢：在系統 tick 之間只跑 Phase 0，
// 讓封包處理延遲從 0~200ms 降至 0~2ms，同時保持架構合規。
func (r *Runner) TickPhase(phase Phase, dt time.Duration) {
	r.ensureSorted()
	for _, s := range r.systems {
		if s.Phase() == phase {
			r.update(s, dt)
		}
	}
}

// PollInput keeps authoritative actions on the same game-loop goroutine while
// avoiding the wait for the next periodic world tick. Registration/phase order
// is preserved and outgoing action packets are flushed in the same poll.
func (r *Runner) PollInput() {
	r.TickPhase(PhaseInput, 0)
	for _, s := range r.systems {
		pending, ok := s.(PendingSystem)
		if !ok {
			continue
		}
		if r.Observe == nil {
			pending.ProcessPending()
			continue
		}
		start := time.Now()
		pending.ProcessPending()
		r.Observe(s, time.Since(start))
	}
	r.TickPhase(PhaseOutput, 0)
}

func (r *Runner) update(s System, dt time.Duration) {
	if r.Observe == nil {
		s.Update(dt)
		return
	}
	start := time.Now()
	s.Update(dt)
	r.Observe(s, time.Since(start))
}

func (r *Runner) ensureSorted() {
	if !r.sorted {
		sort.Slice(r.systems, func(i, j int) bool {
			return r.systems[i].Phase() < r.systems[j].Phase()
		})
		r.sorted = true
	}
}
