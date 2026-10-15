package main

import (
	"encoding/json"
	"math"
	"math/rand"
	"os"
	"sort"
	"sync"
	"time"
)

// opMetrics 累計單一操作類型的結果。warmup 期間的操作只記次數，不留延遲樣本。
type opMetrics struct {
	mu        sync.Mutex
	attempts  int64
	success   int64
	errors    int64
	timeouts  int64
	warmup    opCounts
	samples   []float64 // 量測期成功延遲（毫秒），有限度保留
	seen      int64     // 量測期成功延遲總數（含未保留的）
	maxMS     float64
	sumMS     float64
	maxSample int
	rng       *rand.Rand
	firstAt   time.Time
	lastAt    time.Time
}

type opCounts struct {
	Attempts int64 `json:"attempts"`
	Success  int64 `json:"success"`
	Errors   int64 `json:"errors"`
	Timeouts int64 `json:"timeouts"`
}

func newOpMetrics(maxSamples int, seed int64) *opMetrics {
	if maxSamples <= 0 {
		maxSamples = 20000
	}
	return &opMetrics{maxSample: maxSamples, rng: rand.New(rand.NewSource(seed))}
}

type opOutcome int

const (
	outcomeSuccess opOutcome = iota
	outcomeError
	outcomeTimeout
)

// record 登記一次操作結果。measured=false 表示 warmup，只計次數。
func (m *opMetrics) record(outcome opOutcome, latency time.Duration, measured bool, at time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	counts := &opCounts{}
	if !measured {
		counts = &m.warmup
	}
	if measured {
		m.attempts++
	} else {
		counts.Attempts++
	}
	switch outcome {
	case outcomeSuccess:
		if !measured {
			counts.Success++
			return
		}
		m.success++
		ms := float64(latency) / float64(time.Millisecond)
		m.seen++
		m.sumMS += ms
		if ms > m.maxMS {
			m.maxMS = ms
		}
		if m.firstAt.IsZero() || at.Before(m.firstAt) {
			m.firstAt = at
		}
		if at.After(m.lastAt) {
			m.lastAt = at
		}
		// 水塘抽樣：樣本數有限，仍保持均勻代表性。
		if len(m.samples) < m.maxSample {
			m.samples = append(m.samples, ms)
		} else if idx := m.rng.Int63n(m.seen); int(idx) < m.maxSample {
			m.samples[idx] = ms
		}
	case outcomeError:
		if !measured {
			counts.Errors++
			return
		}
		m.errors++
	case outcomeTimeout:
		if !measured {
			counts.Timeouts++
			return
		}
		m.timeouts++
	}
}

// latencyReport 延遲統計（毫秒）。
type latencyReport struct {
	P50     float64 `json:"p50_ms"`
	P95     float64 `json:"p95_ms"`
	P99     float64 `json:"p99_ms"`
	Max     float64 `json:"max_ms"`
	Mean    float64 `json:"mean_ms"`
	Samples int     `json:"samples_kept"`
	Total   int64   `json:"samples_total"`
}

type opReport struct {
	opCounts
	Latency    latencyReport `json:"latency"`
	ElapsedS   float64       `json:"elapsed_s"`
	Throughput float64       `json:"throughput_per_s"`
	Warmup     opCounts      `json:"warmup"`
}

func (m *opMetrics) report(measuredWindow time.Duration) opReport {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := opReport{
		opCounts: opCounts{Attempts: m.attempts, Success: m.success, Errors: m.errors, Timeouts: m.timeouts},
		Warmup:   m.warmup,
	}
	r.Latency = summarizeLatency(m.samples, m.seen, m.maxMS, m.sumMS)
	elapsed := measuredWindow.Seconds()
	if elapsed <= 0 && !m.firstAt.IsZero() {
		elapsed = m.lastAt.Sub(m.firstAt).Seconds()
	}
	r.ElapsedS = elapsed
	if elapsed > 0 {
		r.Throughput = float64(m.success) / elapsed
	}
	return r
}

// summarizeLatency 以最近鄰法計算百分位；max 與 mean 用完整計數而非樣本。
func summarizeLatency(samples []float64, total int64, maxMS, sumMS float64) latencyReport {
	r := latencyReport{Samples: len(samples), Total: total, Max: maxMS}
	if total > 0 {
		r.Mean = sumMS / float64(total)
	}
	if len(samples) == 0 {
		return r
	}
	sorted := append([]float64(nil), samples...)
	sort.Float64s(sorted)
	r.P50 = percentile(sorted, 0.50)
	r.P95 = percentile(sorted, 0.95)
	r.P99 = percentile(sorted, 0.99)
	return r
}

// percentile 取排序後樣本的 p 百分位（最近鄰，p 介於 0~1）。
func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	if p <= 0 {
		return sorted[0]
	}
	if p >= 1 {
		return sorted[len(sorted)-1]
	}
	idx := int(math.Ceil(p*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

// eventLog 有限度保留事件（錯誤／逾時），超過上限只計數。
type eventLog struct {
	mu      sync.Mutex
	max     int
	events  []loadEvent
	dropped int64
}

type loadEvent struct {
	At     string `json:"at"`
	Client string `json:"client"`
	Op     string `json:"op"`
	Phase  string `json:"phase"`
	Kind   string `json:"kind"`
	Detail string `json:"detail"`
}

func newEventLog(max int) *eventLog {
	if max <= 0 {
		max = 200
	}
	return &eventLog{max: max}
}

func (l *eventLog) add(ev loadEvent) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.events) >= l.max {
		l.dropped++
		return
	}
	l.events = append(l.events, ev)
}

func (l *eventLog) snapshot() ([]loadEvent, int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]loadEvent(nil), l.events...), l.dropped
}

// assetReport 資產守恆核對（含 warmup）。
type assetReport struct {
	Start    int64 `json:"start"`
	End      int64 `json:"end"`
	Expected int64 `json:"expected"`
	OK       bool  `json:"ok"`
}

type loadReport struct {
	Scenario              string                 `json:"scenario"`
	ServerAddr            string                 `json:"server_addr"`
	Clients               int                    `json:"clients"`
	StartedAt             string                 `json:"started_at"`
	WorkloadStartedAt     string                 `json:"workload_started_at"` // 登入完成、warmup 開始（RFC3339Nano）
	MeasuredStartedAt     string                 `json:"measured_started_at"` // 量測窗口開始（RFC3339Nano）
	FinishedAt            string                 `json:"finished_at"`
	MoveIntervalMS        float64                `json:"move_interval_ms"`
	WarmupS               float64                `json:"warmup_s"`
	DurationS             float64                `json:"duration_s"`
	MeasuredS             float64                `json:"measured_s"`
	Login                 opCounts               `json:"login"`
	Ops                   map[string]opReport    `json:"ops"`
	Totals                loadTotals             `json:"totals"`
	Assets                map[string]assetReport `json:"assets"`
	Events                []loadEvent            `json:"events"`
	EventsDropped         int64                  `json:"events_dropped"`
	Disconnects           int64                  `json:"disconnects"`
	PacketBufferOverflows int64                  `json:"packet_buffer_overflows"`
	OK                    bool                   `json:"ok"`
	Failure               string                 `json:"failure,omitempty"`
}

func writeJSONReport(path string, r *loadReport) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}
