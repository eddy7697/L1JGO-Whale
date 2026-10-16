package main

import (
	"github.com/l1jgo/server/internal/net/packet"
	"path/filepath"
	"testing"
	"time"
)

func TestDiagnosticPercentilesIncludeTail(t *testing.T) {
	v := make([]float64, 100)
	for i := range v {
		v[i] = float64(i + 1)
	}
	v[99] = 5000
	s := summarizeDurations(v)
	if s.Count != 100 || s.P50 != 50 || s.P95 != 95 || s.P99 != 99 || s.Max != 5000 || s.Total != 9950 {
		t.Fatalf("wrong percentiles %+v", s)
	}
	if summarizeDurations(nil).Count != 0 {
		t.Fatal("empty sample")
	}
}
func TestDiagnosticsRefuseOverwrite(t *testing.T) {
	if d, err := newLoopDiagnostics(""); err != nil || d != nil {
		t.Fatal("expected disabled")
	}
	path := filepath.Join(t.TempDir(), "loop.jsonl")
	d, err := newLoopDiagnostics(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()
	if _, err = newLoopDiagnostics(path); err == nil {
		t.Fatal("overwrote previous run")
	}
}

func TestPacketDiagnosticsSeparateStateAndOpcode(t *testing.T) {
	d, err := newLoopDiagnostics(filepath.Join(t.TempDir(), "loop.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()
	d.observePacket(29, packet.StateInWorld, 150*time.Millisecond)
	d.observePacket(29, packet.StateInWorld, 2*time.Millisecond)
	d.observePacket(29, packet.StateAuthenticated, time.Millisecond)
	d.observePacket(7, packet.StateInWorld, 3*time.Millisecond)
	if len(d.packetNames) != 3 {
		t.Fatalf("unbounded/repeated names: %v", d.packetNames)
	}
	s := summarizeDurations(d.values["packet.InWorld.29"])
	if s.Count != 2 || s.Total != 152 || s.Max != 150 {
		t.Fatalf("lost slow handler: %+v", s)
	}
	if len(d.values["packet.Authenticated.29"]) != 1 || len(d.values["packet.InWorld.7"]) != 1 {
		t.Fatal("mixed handler/state timing")
	}
}
