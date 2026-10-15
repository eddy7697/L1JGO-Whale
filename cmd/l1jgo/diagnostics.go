package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"runtime"
	"sort"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	coresys "github.com/l1jgo/server/internal/core/system"
	"github.com/l1jgo/server/internal/net/packet"
)

// Explicit opt-in, local JSONL only. No HTTP listener or credentials are emitted.
// All mutable state belongs to the game-loop goroutine. Samples reset per second
// and thus memory does not grow with a long soak. OS process metrics are collected
// out of process by the harness to avoid repeated runtime.ReadMemStats pauses.
type loopDiagnostics struct {
	file        *os.File
	encoder     *json.Encoder
	next        time.Time
	values      map[string][]float64
	names       map[coresys.System]string
	packetNames map[packetTimingKey]string
}

func newLoopDiagnostics(path string) (*loopDiagnostics, error) {
	if path == "" {
		return nil, nil
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	return &loopDiagnostics{file: f, encoder: json.NewEncoder(f), next: time.Now().Add(time.Second), values: map[string][]float64{}, names: map[coresys.System]string{}, packetNames: map[packetTimingKey]string{}}, nil
}
func (d *loopDiagnostics) close() {
	if d != nil {
		d.file.Close()
	}
}
func (d *loopDiagnostics) record(name string, dt time.Duration) {
	if d == nil {
		return
	}
	d.values[name] = append(d.values[name], float64(dt)/float64(time.Millisecond))
}
func (d *loopDiagnostics) observe(s coresys.System, dt time.Duration) {
	name := d.names[s]
	if name == "" {
		name = fmt.Sprintf("%T", s)
		d.names[s] = name
	}
	d.record(name, dt)
}

type packetTimingKey struct {
	opcode byte
	state  packet.SessionState
}

func (d *loopDiagnostics) observePacket(opcode byte, state packet.SessionState, elapsed time.Duration) {
	key := packetTimingKey{opcode, state}
	name := d.packetNames[key]
	if name == "" {
		name = fmt.Sprintf("packet.%s.%d", state, opcode)
		d.packetNames[key] = name
	}
	d.record(name, elapsed)
}

type durationSummary struct {
	Count int     `json:"count"`
	Total float64 `json:"total_ms"`
	P50   float64 `json:"p50_ms"`
	P95   float64 `json:"p95_ms"`
	P99   float64 `json:"p99_ms"`
	Max   float64 `json:"max_ms"`
}

func summarizeDurations(v []float64) durationSummary {
	if len(v) == 0 {
		return durationSummary{}
	}
	sort.Float64s(v)
	sum := 0.0
	for _, x := range v {
		sum += x
	}
	p := func(q float64) float64 { return v[int(math.Ceil(q*float64(len(v))))-1] }
	return durationSummary{len(v), sum, p(.5), p(.95), p(.99), v[len(v)-1]}
}
func (d *loopDiagnostics) flush(now time.Time, pool *pgxpool.Pool, players, npcs int) error {
	if d == nil || now.Before(d.next) {
		return nil
	}
	measurements := make(map[string]durationSummary, len(d.values))
	for name, v := range d.values {
		measurements[name] = summarizeDurations(v)
		d.values[name] = v[:0]
	}
	s := pool.Stat()
	err := d.encoder.Encode(map[string]any{"utc": now.UTC(), "players": players, "npcs": npcs, "goroutines": runtime.NumGoroutine(), "measurements": measurements, "db": map[string]any{"acquired": s.AcquiredConns(), "total": s.TotalConns(), "acquire_count": s.AcquireCount(), "acquire_duration_ms": float64(s.AcquireDuration()) / float64(time.Millisecond), "empty_acquire_count": s.EmptyAcquireCount()}})
	d.next = now.Add(time.Second)
	return err
}
