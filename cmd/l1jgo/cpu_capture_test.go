package main

import (
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCPUProfileDisabledAndRefusesOverwrite(t *testing.T) {
	t.Setenv("L1JGO_CPU_PROFILE", "")
	t.Setenv("L1JGO_CPU_PROFILE_DURATION", "not-a-duration")
	if capture, err := newCPUCaptureFromEnv(); capture != nil || err != nil {
		t.Fatalf("disabled: %v %v", capture, err)
	}
	path := filepath.Join(t.TempDir(), "capture.pprof")
	if err := os.WriteFile(path, []byte("previous evidence"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := newCPUCapture(path, 0, time.Second); err == nil {
		t.Fatal("replaced existing evidence")
	}
	content, err := os.ReadFile(path)
	if err != nil || string(content) != "previous evidence" {
		t.Fatalf("evidence changed: %q %v", content, err)
	}
	for _, duration := range []time.Duration{0, -time.Second} {
		if _, err := newCPUCapture(filepath.Join(t.TempDir(), "invalid.pprof"), 0, duration); err == nil {
			t.Fatal("accepted invalid duration")
		}
	}
}

func TestCPUProfileDelayedCaptureFinalizesBeforeProcessExit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "capture.pprof")
	capture, err := newCPUCapture(path, time.Second, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer capture.close()
	now := time.Now()
	capture.arm(now)
	if done, err := capture.update(now); done || err != nil || capture.started {
		t.Fatalf("capture started before delay: %v %v", done, err)
	}
	if done, err := capture.update(now.Add(time.Second)); done || err != nil || !capture.started {
		t.Fatalf("capture did not start: %v %v", done, err)
	}
	if done, err := capture.update(now.Add(2 * time.Second)); !done || err != nil {
		t.Fatalf("capture did not finish: %v %v", done, err)
	}
	if err := capture.close(); err != nil {
		t.Fatal(err)
	}
	// The harness may terminate its isolated process after the bounded capture.
	// Verify the on-disk gzip stream is already complete, not only on shutdown.
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	reader, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	payload, err := io.ReadAll(reader)
	if err != nil || len(payload) == 0 {
		t.Fatalf("unfinished profile: len=%d err=%v", len(payload), err)
	}
}
