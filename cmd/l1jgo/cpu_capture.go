package main

import (
	"fmt"
	"os"
	"runtime/pprof"
	"time"
)

// A bounded, explicitly requested local capture. All lifecycle calls belong to
// the game loop; there is no listener and profiling is disabled by default.
// Profiled runs are diagnostic runs, not latency acceptance measurements.
type cpuCapture struct {
	file            *os.File
	delay, duration time.Duration
	startAt, stopAt time.Time
	started         bool
}

func newCPUCaptureFromEnv() (*cpuCapture, error) {
	path := os.Getenv("L1JGO_CPU_PROFILE")
	if path == "" {
		return nil, nil
	}
	delay, duration := time.Duration(0), time.Minute
	for _, setting := range []struct {
		name  string
		value *time.Duration
	}{
		{"L1JGO_CPU_PROFILE_DELAY", &delay}, {"L1JGO_CPU_PROFILE_DURATION", &duration},
	} {
		if raw := os.Getenv(setting.name); raw != "" {
			parsed, err := time.ParseDuration(raw)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", setting.name, err)
			}
			*setting.value = parsed
		}
	}
	return newCPUCapture(path, delay, duration)
}

func newCPUCapture(path string, delay, duration time.Duration) (*cpuCapture, error) {
	if delay < 0 || duration <= 0 {
		return nil, fmt.Errorf("CPU capture requires nonnegative delay and positive duration")
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	return &cpuCapture{file: f, delay: delay, duration: duration}, nil
}

func (c *cpuCapture) arm(now time.Time) {
	if c != nil {
		c.startAt = now.Add(c.delay)
	}
}

// update returns done after the file is finalized, so the normal loop no
// longer performs profile checks. StopCPUProfile may pause briefly; this is
// another reason to keep profiled runs separate from acceptance runs.
func (c *cpuCapture) update(now time.Time) (done bool, err error) {
	if c.file == nil {
		return true, nil
	}
	if !c.started {
		if c.startAt.IsZero() || now.Before(c.startAt) {
			return false, nil
		}
		if err := pprof.StartCPUProfile(c.file); err != nil {
			_ = c.close()
			return true, err
		}
		c.started = true
		c.stopAt = now.Add(c.duration)
	}
	if !now.Before(c.stopAt) {
		return true, c.close()
	}
	return false, nil
}

func (c *cpuCapture) close() error {
	if c == nil || c.file == nil {
		return nil
	}
	if c.started {
		pprof.StopCPUProfile()
		c.started = false
	}
	err := c.file.Close()
	c.file = nil
	return err
}
