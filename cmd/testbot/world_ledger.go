package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"sync"
	"time"
)

// assetEvent 是一次背包數量變動（含 warmup 與正式期、所有物品）。
// 以 NDJSON 串流寫入檔案供最終 DB 核對；記憶體只保留彙總。
type assetEvent struct {
	At       time.Time `json:"-"`
	AtRFC    string    `json:"at"`
	Phase    string    `json:"phase"`
	Actor    int       `json:"actor"`
	Role     string    `json:"role"`
	Op       string    `json:"op"`
	ItemID   int32     `json:"item_id"`
	ObjectID int32     `json:"object_id"`
	Delta    int64     `json:"delta"`
	Count    int64     `json:"count"`
}

// assetAggKey 彙總鍵：操作 × 物品。
type assetAggKey struct {
	Op     string
	ItemID int32
}

type assetAgg struct {
	Op      string `json:"op"`
	ItemID  int32  `json:"item_id"`
	Events  int64  `json:"events"`
	Plus    int64  `json:"plus"`
	Minus   int64  `json:"minus"`
	Net     int64  `json:"net"`
	Warmup  int64  `json:"warmup_net"`
	Measure int64  `json:"measured_net"`
}

// assetLedgerWorld 收集全部資產事件並維護彙總。
type assetLedgerWorld struct {
	mu       sync.Mutex
	file     *os.File
	w        *bufio.Writer
	path     string
	count    int64
	writeErr error
	agg      map[assetAggKey]*assetAgg
	perActor map[int]map[int32]int64 // actor → item → net delta
	measure  func(time.Time) bool

	lootByOp         map[assetAggKey]int64
	unexplained      []unexplainedGain
	unexplainedCount int64
	evidence         []lootEvidence
	evidenceCount    int64
}

func newAssetLedgerWorld(path string, measured func(time.Time) bool) (*assetLedgerWorld, error) {
	l := &assetLedgerWorld{agg: map[assetAggKey]*assetAgg{}, perActor: map[int]map[int32]int64{}, measure: measured, path: path}
	if path != "" {
		f, err := os.Create(path)
		if err != nil {
			return nil, fmt.Errorf("建立資產事件檔失敗: %w", err)
		}
		l.file = f
		l.w = bufio.NewWriterSize(f, 1<<20)
	}
	return l, nil
}

func (l *assetLedgerWorld) record(ev assetEvent) {
	ev.AtRFC = ev.At.Format(time.RFC3339Nano)
	ev.Phase = "warmup"
	measured := l.measure != nil && l.measure(ev.At)
	if measured {
		ev.Phase = "measured"
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.count++
	k := assetAggKey{Op: ev.Op, ItemID: ev.ItemID}
	a := l.agg[k]
	if a == nil {
		a = &assetAgg{Op: ev.Op, ItemID: ev.ItemID}
		l.agg[k] = a
	}
	a.Events++
	a.Net += ev.Delta
	if ev.Delta > 0 {
		a.Plus += ev.Delta
	} else {
		a.Minus += -ev.Delta
	}
	if measured {
		a.Measure += ev.Delta
	} else {
		a.Warmup += ev.Delta
	}
	pa := l.perActor[ev.Actor]
	if pa == nil {
		pa = map[int32]int64{}
		l.perActor[ev.Actor] = pa
	}
	pa[ev.ItemID] += ev.Delta
	if l.w != nil && l.writeErr == nil {
		data, err := json.Marshal(ev)
		if err == nil {
			_, err = l.w.Write(append(data, '\n'))
		}
		if err != nil {
			l.writeErr = err
		}
	}
}

func (l *assetLedgerWorld) close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.w != nil {
		if err := l.w.Flush(); err != nil && l.writeErr == nil {
			l.writeErr = err
		}
	}
	if l.file != nil {
		if err := l.file.Close(); err != nil && l.writeErr == nil {
			l.writeErr = err
		}
		l.file = nil
	}
	return l.writeErr
}

func (l *assetLedgerWorld) netFor(op string, itemID int32) int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	if a := l.agg[assetAggKey{Op: op, ItemID: itemID}]; a != nil {
		return a.Net
	}
	return 0
}

// recordLootMatch 累計「有掉落證據」的正向變動（依操作與物品），供購買期間的並行掉落核對。
func (l *assetLedgerWorld) recordLootMatch(op string, itemID int32, qty int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.lootByOp == nil {
		l.lootByOp = map[assetAggKey]int64{}
	}
	l.lootByOp[assetAggKey{Op: op, ItemID: itemID}] += qty
}

func (l *assetLedgerWorld) lootFor(op string, itemID int32) int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lootByOp[assetAggKey{Op: op, ItemID: itemID}]
}

// lootEvidence 已配對的掉落證據：背包增額與原始 msg 143／813，供報告逐筆追溯。
type lootEvidence struct {
	Actor  int    `json:"actor"`
	Op     string `json:"op"`
	ItemID int32  `json:"item_id"`
	Qty    int64  `json:"qty"`
	GainAt string `json:"gain_at"`
	MsgAt  string `json:"msg_at"`
	MsgID  uint16 `json:"msg_id"`
	Raw    string `json:"raw"` // npcName|itemView[|playerName]
}

const lootEvidenceKeep = 2000

func (l *assetLedgerWorld) recordLootEvidence(e lootEvidence) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.evidenceCount++
	if len(l.evidence) < lootEvidenceKeep {
		l.evidence = append(l.evidence, e)
	}
	if l.w != nil && l.writeErr == nil {
		// 同一 NDJSON 串流保留全部證據（kind=loot_evidence），不受記憶體保留上限影響
		data, err := json.Marshal(struct {
			Kind string `json:"kind"`
			lootEvidence
		}{"loot_evidence", e})
		if err == nil {
			_, err = l.w.Write(append(data, '\n'))
		}
		if err != nil {
			l.writeErr = err
		}
	}
}

func (l *assetLedgerWorld) lootEvidenceSnapshot() (int64, []lootEvidence) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.evidenceCount, append([]lootEvidence(nil), l.evidence...)
}

// unexplainedGain 無掉落證據的正向變動（最終核對必 fail）。
type unexplainedGain struct {
	Actor  int    `json:"actor"`
	Op     string `json:"op"`
	ItemID int32  `json:"item_id"`
	Delta  int64  `json:"delta"`
	At     string `json:"at"`
}

func (l *assetLedgerWorld) recordUnexplainedGain(actor int, g gainRecord) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.unexplained) < 200 {
		l.unexplained = append(l.unexplained, unexplainedGain{Actor: actor, Op: g.Op, ItemID: g.ItemID, Delta: g.Delta, At: g.At.Format(time.RFC3339Nano)})
	}
	l.unexplainedCount++
}

func (l *assetLedgerWorld) unexplainedGains() (int64, []unexplainedGain) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.unexplainedCount, append([]unexplainedGain(nil), l.unexplained...)
}

// minusFor / plusFor 分別回傳該操作期間的減少／增加總量。付款類檢查用 minus、取得類用 plus，
// 操作期間同時入帳的擊殺掉落（例如補給時的金幣 45）不會混進付款核對，但仍完整保留在事件與彙總中。
func (l *assetLedgerWorld) minusFor(op string, itemID int32) int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	if a := l.agg[assetAggKey{Op: op, ItemID: itemID}]; a != nil {
		return a.Minus
	}
	return 0
}

func (l *assetLedgerWorld) plusFor(op string, itemID int32) int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	if a := l.agg[assetAggKey{Op: op, ItemID: itemID}]; a != nil {
		return a.Plus
	}
	return 0
}

func (l *assetLedgerWorld) aggregates() []assetAgg {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]assetAgg, 0, len(l.agg))
	for _, a := range l.agg {
		out = append(out, *a)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Op != out[j].Op {
			return out[i].Op < out[j].Op
		}
		return out[i].ItemID < out[j].ItemID
	})
	return out
}

func (l *assetLedgerWorld) eventCount() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.count
}

// assetCheck 一條守恆規則的結果。
type assetCheck struct {
	Name     string `json:"name"`
	ItemID   int32  `json:"item_id"`
	Expected int64  `json:"expected"`
	Actual   int64  `json:"actual"`
	OK       bool   `json:"ok"`
	Note     string `json:"note,omitempty"`
}

// actorHoldings 每位 actor 結束時的持有（背包 + 倉庫），供 DB 逐列核對。
type actorHoldings struct {
	Actor     int              `json:"actor"`
	Account   string           `json:"account"`
	CharName  string           `json:"char_name"`
	CharID    int32            `json:"char_id"`
	Role      string           `json:"role"`
	Inventory map[string]int64 `json:"inventory"` // item_id → count
	Warehouse map[string]int64 `json:"warehouse,omitempty"`
	StartInv  map[string]int64 `json:"start_inventory"`
	StartWh   map[string]int64 `json:"start_warehouse,omitempty"`
	NetEvents map[string]int64 `json:"net_events"` // item_id → Σ delta（應等於 inventory - start_inventory）
	// Objects：結束時每個背包物件的封包欄位與候選 item_id。Inventory 的鍵為最小候選 ID 分組；
	// AmbiguousGroups 列出哪些分組無法由協定唯一辨識（未鑑定的同名祝福／詛咒版本），DB 核對需合併候選 ID。
	Objects         []objectHolding    `json:"objects"`
	AmbiguousGroups map[string][]int32 `json:"ambiguous_groups,omitempty"`
}
