package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/l1jgo/server/internal/data"
)

// worldRun 執行 world 情境：依 manifest 登入全部 actor，各自以獨立理想時間軸排程操作，
// 所有操作以伺服器封包為成功證據，結束時輸出延遲／排程落後／資產守恆／持有明細。
type worldRun struct {
	cfg   *loadConfig
	m     *worldManifest
	names *itemNameIndex
	items *worldItemIndex

	clients []*worldClient
	ledger  *assetLedgerWorld
	events  *eventLog

	metricsMu sync.Mutex
	metrics   map[string]*opMetrics // op → 延遲
	lag       map[string]*opMetrics // op → 排程落後
	group     map[string]*opMetrics // "hotspot|op" / "spread|op"

	start, measure, stopAt time.Time
	loginCounts            opCounts
	loginMetrics           *opMetrics

	schedMu        sync.Mutex
	sched          map[string]*schedStats // role → 量測期統計
	schedWarmup    map[string]*schedStats // role → 暖機期統計（不計入容量門檻）
	actorAchieved  map[int]int64          // actor → 實際執行次數（每人活躍核對）
	deathAttackers map[int]int64          // 死亡時攻擊者數 → 次數

	deaths, restarts, lowMana  atomic.Int64
	withdrawals, buys, sells   atomic.Int64
	potions, dropPickups       atomic.Int64
	teleports, kills           atomic.Int64
	hits, zeroDamage           atomic.Int64 // 近戰有效命中 / 無傷（MISS 或空揮）
	destroyed, lowResource     atomic.Int64
	interrupted                atomic.Int64 // 操作期間死亡被忽略的請求
	overweight                 atomic.Int64 // 超重被 msg 110／316 拒絕
	rejected                   atomic.Int64 // 受理後被系統訊息明確拒絕（msg 280 LOS 等）
	unmatchedLootMessages      int64        // 有掉落訊息但無對應背包變動（資訊，不影響判定）
	slowMu                     sync.Mutex
	slowEvents                 []slowEvent
	slowCount                  int64
	recentMu                   sync.Mutex
	recentTimeoutRing          []string // 最近 3 筆逾時（進度列用）
	neutralMu                  sync.Mutex
	neutralByOp                map[string]*neutralCounts // op → 量測期不計成敗的結果分類
	neutralWarmupByOp          map[string]*neutralCounts // op → 暖機期（只供對照）
	rejectedLag                map[string]*opMetrics     // op → 拒絕耗時
	restocks, restockQty       atomic.Int64              // 補給購買次數／瓶數
	restockPaid                atomic.Int64              // 補給實際扣款（含稅）
	detail                     *detailStats              // 每 actor／每分鐘統計
	targetLost                 atomic.Int64              // 施法／攻擊受理後目標被他人擊殺或移出視野
	observerLost               atomic.Int64              // 等待移動廣播期間旁觀者死亡／換圖／離開範圍（有狀態證據）
	observerFallbacks          atomic.Int64              // observer 不在視野而改用自身證據的次數（施法／朝向）
	alternateObservers         atomic.Int64              // 固定 observer 不可用、改由其他同圖 bot 收到廣播確認的次數
	selfConfirmedHeals         atomic.Int64              // 無旁觀者、以 MP 扣除＋自身特效＋HP 上升／滿血三項權威證據確認的治療
	healObserverConfirmed      atomic.Int64              // 三項自身證據之外，旁觀者也收到施法動作的治療
	healBroadcastMissing       atomic.Int64              // 自身證據齊全但起始在視野的 observer 未收到廣播（漏廣播診斷，非失敗）
	healBroadcastSuperseded    atomic.Int64              // 旁觀者觀察未完成即被同 actor 下一次施法取代（censored，不計 confirmed／missing）
	diagWG                     sync.WaitGroup            // 背景診斷（旁觀者覆蓋追蹤）收尾，報告前等待
	terrain                    *worldTerrain             // -world-map-root 地形（nil＝無預檢）
	losBlocked                 atomic.Int64              // 量測期：施法前 LOS 預檢擋下的施法（不送、不計 attempt）
	losBlockedWarmup           atomic.Int64              // 暖機期同上
	stepBlocked                atomic.Int64              // 量測期：沒有合法追怪步（地形／回彈遮罩／observer 範圍）而 idle 的槽
	stepBlockedWarmup          atomic.Int64              // 暖機期同上
	noReachableTarget          atomic.Int64              // 量測期：有活怪可見但全部超出 observer 追怪範圍而 idle 的槽（不避開、不計 stale）
	noReachableTargetWarmup    atomic.Int64              // 暖機期同上
	npcStale                   atomic.Int64              // 量測期：補給前驗證到快取 NPC objID 失效而重新解析的次數（未送封包）
	npcStaleWarmup             atomic.Int64              // 暖機期同上
	socialBlocked              atomic.Int64              // 量測期：social 送出前合法檢查不成立（無旁觀者／partner 不可用）而 pre-send idle 的槽
	socialBlockedWarmup        atomic.Int64              // 暖機期同上
	preflightEvents            atomic.Int64              // 量測期預檢診斷額度
	preflightEventsWarmup      atomic.Int64              // 暖機期預檢診斷額度
	rejectedDetailEvents       atomic.Int64              // 量測期拒絕座標診斷額度，獨立於預檢
	rejectedDetailEventsWarmup atomic.Int64              // 暖機期拒絕座標診斷額度
	homeReturns                atomic.Int64              // 死亡重生後以卷軸回家次數
	shopPaid                   atomic.Int64              // 購買累計實際扣款
	shopEarned                 atomic.Int64
	disconnects                atomic.Int64

	startInv map[int]map[int32]int64 // actor → item → 起始背包
	startWh  map[int]map[int32]int64
	endWh    map[int]map[int32]int64
}

type schedStats struct {
	Offered   int64 `json:"offered"`   // 理想時間軸上應執行的槽位數
	Attempted int64 `json:"attempted"` // 實際執行的操作數（含失敗）
	Completed int64 `json:"completed"` // 成功完成的操作數
	Missed    int64 `json:"missed"`    // 因前一操作尚未完成（服務延遲）而略過（不追趕）
	Idle      int64 `json:"idle"`      // 執行時沒有可做的事（PvE 無目標、等待回魔）
	// CooldownBlocked：槽位內為遵守合法遊戲冷卻（施法／近戰／喝水／步距）而等待的槽位數與總毫秒。
	// 這是排程尊重的已知規則，不算服務延遲，不計入 Missed；原始數值保留供核對。
	CooldownBlocked   int64 `json:"cooldown_blocked"`
	CooldownBlockedMS int64 `json:"cooldown_blocked_ms"`
	// OfferedRaw / MissedRaw：未扣除合法冷卻的原始理想時間軸（原本的計法），保留供核對哪些槽位是冷卻阻擋、哪些是服務落後。
	OfferedRaw int64 `json:"offered_raw"`
	MissedRaw  int64 `json:"missed_raw"`
}

// worldLoadConfig 由旗標填入的 world 專屬設定。
type worldLoadConfig struct {
	ManifestPath string
	EventsPath   string // 資產事件 NDJSON；空字串時與 -json 同名加 .events.ndjson
	MapRoot      string // 伺服器 runtime 根目錄（含 data/yaml/map_list.yaml 與 map/）；空字串表示無地形預檢
}

func (run *worldRun) measured(at time.Time) bool { return !at.Before(run.measure) }

func (run *worldRun) metric(table map[string]*opMetrics, name string) *opMetrics {
	run.metricsMu.Lock()
	defer run.metricsMu.Unlock()
	m := table[name]
	if m == nil {
		m = newOpMetrics(run.cfg.MaxSamples, int64(len(table)+7))
		table[name] = m
	}
	return m
}

// finishOp 登記一次操作結果（延遲、分群、事件）。
func (run *worldRun) finishOp(c *worldClient, op string, startedAt time.Time, err error) {
	latency := time.Since(startedAt)
	measured := run.measured(startedAt)
	outcome := outcomeSuccess
	kind := ""
	switch {
	case err == nil:
	case errors.Is(err, errInterrupted):
		// 角色在操作期間死亡，伺服器依規則忽略請求：不計成功／失敗，另計 interrupted 並留事件
		run.interrupted.Add(1)
		run.addNeutral(op, measured, func(n *neutralCounts) { n.Interrupted++ })
		run.events.add(loadEvent{At: startedAt.Format(time.RFC3339Nano), Client: c.label, Op: op, Phase: run.phase(startedAt), Kind: "interrupted", Detail: err.Error()})
		return
	case errors.Is(err, errObserverLost):
		// 旁觀者在等待中失去見證能力（死亡／換圖／離開範圍／斷線，有實際狀態證據）：不計成功／失敗，
		// 另計 observer_lost 並與死亡中斷同受 1% 門檻；座標由呼叫端標為不可信並回家同步。
		run.observerLost.Add(1)
		run.addNeutral(op, measured, func(n *neutralCounts) { n.ObserverLost++ })
		run.events.add(loadEvent{At: startedAt.Format(time.RFC3339Nano), Client: c.label, Op: op, Phase: run.phase(startedAt), Kind: "observer_lost", Detail: err.Error()})
		return
	case errors.Is(err, errTargetLost):
		// 目標被同伴先殺死：不計成功／失敗，另計 target_lost，下一槽立刻換目標
		run.targetLost.Add(1)
		run.addNeutral(op, measured, func(n *neutralCounts) { n.TargetLost++ })
		run.events.add(loadEvent{At: startedAt.Format(time.RFC3339Nano), Client: c.label, Op: op, Phase: run.phase(startedAt), Kind: "target_lost", Detail: err.Error()})
		return
	case errors.Is(err, errRejected):
		// 伺服器明確拒絕（msg 280 等）：不是成功也不是逾時，另計 rejected 並留事件（含訊息號與耗時）
		run.rejected.Add(1)
		run.addNeutral(op, measured, func(n *neutralCounts) { n.Rejected++ })
		run.events.add(loadEvent{At: startedAt.Format(time.RFC3339Nano), Client: c.label, Op: op, Phase: run.phase(startedAt), Kind: "rejected", Detail: err.Error()})
		run.metric(run.rejectedLag, op).record(outcomeSuccess, latency, measured, startedAt)
		return
	case errors.Is(err, errOverweight):
		// 伺服器以 msg 110／316 拒絕：角色超重，立刻分類並在下一槽清理戰利品，不等 5 秒逾時
		run.overweight.Add(1)
		run.addNeutral(op, measured, func(n *neutralCounts) { n.Overweight++ })
		run.events.add(loadEvent{At: startedAt.Format(time.RFC3339Nano), Client: c.label, Op: op, Phase: run.phase(startedAt), Kind: "overweight", Detail: err.Error()})
		return
	case errors.Is(err, errTimeout):
		outcome, kind = outcomeTimeout, "timeout"
		run.noteTimeout(c, op, startedAt, err.Error())
	case errors.Is(err, errSkipped):
		outcome, kind = outcomeError, "skipped"
	default:
		outcome, kind = outcomeError, "error"
		if errors.Is(err, errClientClosed) {
			run.disconnects.Add(1)
		}
	}
	run.metric(run.metrics, op).record(outcome, latency, measured, startedAt)
	if measured {
		run.detail.recordOp(c, op, outcome, latency, startedAt, run.measure)
		if err == nil {
			run.noteSlowSuccess(c, op, startedAt, latency)
		}
	}
	groupKey := "spread|" + op
	if c.actor.Hotspot {
		groupKey = "hotspot|" + op
	}
	run.metric(run.group, groupKey).record(outcome, latency, measured, startedAt)
	if kind != "" {
		run.events.add(loadEvent{At: startedAt.Format(time.RFC3339Nano), Client: c.label, Op: op, Phase: run.phase(startedAt), Kind: kind, Detail: err.Error()})
	}
}

// neutralCounts 單一操作中不計成功／失敗的結果；報告逐操作列出，容量門檻逐操作計算拒絕比例。
type neutralCounts struct {
	Rejected    int64 `json:"rejected"`
	Interrupted int64 `json:"interrupted"`
	TargetLost  int64 `json:"target_lost"`
	Overweight  int64 `json:"overweight"`
	// ObserverLost：等待移動廣播期間旁觀者失去見證能力（有狀態證據），與 Interrupted 合併受 1% 門檻。
	ObserverLost int64 `json:"observer_lost"`
}

// addNeutral 依操作開始時間分期（量測／暖機）累計中性結果，容量門檻只用量測期、分子分母同窗。
func (run *worldRun) addNeutral(op string, measured bool, f func(*neutralCounts)) {
	run.neutralMu.Lock()
	defer run.neutralMu.Unlock()
	table := run.neutralByOp
	if !measured {
		table = run.neutralWarmupByOp
	}
	n := table[op]
	if n == nil {
		n = &neutralCounts{}
		table[op] = n
	}
	f(n)
}

func (run *worldRun) neutralSnapshot() (measured, warmup map[string]neutralCounts) {
	run.neutralMu.Lock()
	defer run.neutralMu.Unlock()
	measured = make(map[string]neutralCounts, len(run.neutralByOp))
	for op, n := range run.neutralByOp {
		measured[op] = *n
	}
	warmup = make(map[string]neutralCounts, len(run.neutralWarmupByOp))
	for op, n := range run.neutralWarmupByOp {
		warmup[op] = *n
	}
	return measured, warmup
}

// acquisitionSet 列出不需掉落證據的正向變動：購買／補給得商品、撿回藥水、倉庫領出、賣出得金幣、交易（對稱）。
// 其餘任何正向變動都必須對應 msg 143／813 的掉落證據，否則列為 unexplained。
func (run *worldRun) acquisitionSet() map[acqKey]bool {
	it := run.m.Items
	set := map[acqKey]bool{
		{"shop_buy", it.ShopBuy}: true, {"restock", it.ShopBuy}: true, {"restock", it.HealPotion}: true,
		{"pickup", it.HealPotion}: true, {"drop", it.HealPotion}: true,
		{"warehouse_withdraw", it.WhItem}: true, {"warehouse_cycle", it.WhItem}: true,
		{"shop_sell", it.Gold}: true,
		{"trade", it.Gold}:     true, {"trade", it.TradeItem}: true, {"trade_confirm", it.Gold}: true, {"trade_confirm", it.TradeItem}: true,
	}
	return set
}

// startProgress 每 period 在 stdout 印一行簡短進度（只讀計數，不序列化報告），供長測監看。
func (run *worldRun) startProgress(period time.Duration) (stop func()) {
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		t := time.NewTicker(period)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				fmt.Println(run.progressLine())
			}
		}
	}()
	return func() {
		close(done)
		<-finished
	}
}

// progressLine 彙總目前計數：已量測秒數、量測期成功／錯誤／逾時、死亡、資源與拒絕事件。
func (run *worldRun) progressLine() string {
	var success, errs, timeouts int64
	run.metricsMu.Lock()
	for _, m := range run.metrics {
		m.mu.Lock()
		success += m.success
		errs += m.errors
		timeouts += m.timeouts
		m.mu.Unlock()
	}
	run.metricsMu.Unlock()
	measured := time.Since(run.measure).Seconds()
	phase := "measured"
	if measured < 0 {
		phase = "warmup"
		measured = 0
	}
	line := fmt.Sprintf("[progress %s] measured=%.0fs ok=%d err=%d timeout=%d deaths=%d resource=%d rejected=%d lowMana=%d restocks=%d sent=%d",
		phase, measured, success, errs, timeouts, run.restarts.Load(), run.lowResource.Load(), run.rejected.Load(), run.lowMana.Load(), run.restocks.Load(), run.sentPackets())
	if perOp := run.timeoutsByOp(); perOp != "" {
		line += " timeouts{" + perOp + "}"
	}
	if recent := run.recentTimeouts(); recent != "" {
		line += " last_timeouts[" + recent + "]"
	}
	return line
}

// timeoutsByOp 列出有逾時的操作與次數（含 warmup），依名稱排序。
func (run *worldRun) timeoutsByOp() string {
	run.metricsMu.Lock()
	defer run.metricsMu.Unlock()
	names := make([]string, 0, len(run.metrics))
	for name := range run.metrics {
		names = append(names, name)
	}
	sort.Strings(names)
	var parts []string
	for _, name := range names {
		m := run.metrics[name]
		m.mu.Lock()
		n := m.timeouts + m.warmup.Timeouts
		m.mu.Unlock()
		if n > 0 {
			parts = append(parts, fmt.Sprintf("%s=%d", name, n))
		}
	}
	return strings.Join(parts, ",")
}

// noteTimeout 把逾時寫入 3 格環形緩衝（與事件表上限無關），供進度列顯示最近幾筆。
func (run *worldRun) noteTimeout(c *worldClient, op string, at time.Time, detail string) {
	run.recentMu.Lock()
	defer run.recentMu.Unlock()
	entry := fmt.Sprintf("%s %s %s: %s", at.Format("15:04:05"), c.label, op, truncate(detail, 60))
	if len(run.recentTimeoutRing) < 3 {
		run.recentTimeoutRing = append(run.recentTimeoutRing, entry)
		return
	}
	run.recentTimeoutRing = append(run.recentTimeoutRing[1:], entry)
}

func (run *worldRun) recentTimeouts() string {
	run.recentMu.Lock()
	defer run.recentMu.Unlock()
	return strings.Join(run.recentTimeoutRing, " | ")
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func (run *worldRun) sentPackets() int64 {
	var n int64
	for _, c := range run.clients {
		if c != nil {
			n += c.sentTotal.Load()
		}
	}
	return n
}

// slowEvent：量測期成功但延遲超過該操作 p99 目標的單筆記錄，附本地節流時間，供與伺服器 loop 對時。
type slowEvent struct {
	At         string  `json:"at"`
	EndAt      string  `json:"end_at"`
	Client     string  `json:"client"`
	Actor      int     `json:"actor"`
	Op         string  `json:"op"`
	ElapsedMS  float64 `json:"elapsed_ms"`
	TargetMS   float64 `json:"p99_target_ms"`
	ThrottleMS float64 `json:"local_throttle_ms"` // sendPkt 因每秒封包上限的睡眠，屬本地等待
}

const slowEventsKeep = 500

// noteSlowSuccess 只在成功且超過 p99 目標時記錄（有上限），不影響統計與判定。
func (run *worldRun) noteSlowSuccess(c *worldClient, op string, startedAt time.Time, latency time.Duration) {
	target, ok := run.m.SLO[op]
	if !ok {
		return
	}
	ms := float64(latency) / float64(time.Millisecond)
	if ms <= target[1] {
		return
	}
	throttle := c.throttledSince(c.opThrottleMark.Load())
	run.slowMu.Lock()
	defer run.slowMu.Unlock()
	run.slowCount++
	if len(run.slowEvents) >= slowEventsKeep {
		return
	}
	run.slowEvents = append(run.slowEvents, slowEvent{
		At: startedAt.Format(time.RFC3339Nano), EndAt: startedAt.Add(latency).Format(time.RFC3339Nano),
		Client: c.label, Actor: c.actor.Index, Op: op, ElapsedMS: ms, TargetMS: target[1],
		ThrottleMS: float64(throttle) / float64(time.Millisecond),
	})
}

// mirrorOp 把配對操作的結果也記到另一位參與者的每 actor 統計（整體 ops 只記一次，避免重複計數）。
func (run *worldRun) mirrorOp(c *worldClient, op string, startedAt time.Time, err error) {
	if !run.measured(startedAt) {
		return
	}
	outcome := outcomeSuccess
	switch {
	case err == nil:
	case errors.Is(err, errInterrupted), errors.Is(err, errTargetLost), errors.Is(err, errOverweight), errors.Is(err, errRejected), errors.Is(err, errObserverLost):
		return
	case errors.Is(err, errTimeout):
		outcome = outcomeTimeout
	default:
		outcome = outcomeError
	}
	run.detail.recordOp(c, op, outcome, time.Since(startedAt), startedAt, run.measure)
}

func (run *worldRun) phase(at time.Time) string {
	if run.measured(at) {
		return "measured"
	}
	return "warmup"
}

func (run *worldRun) note(c *worldClient, op, kind, detail string) {
	run.noteAt(c, op, kind, time.Now(), detail)
}

// noteAt 以指定時間（例如原操作送出時間）決定事件的 At 與分期，供背景診斷不跨暖機分界。
func (run *worldRun) noteAt(c *worldClient, op, kind string, at time.Time, detail string) {
	run.events.add(loadEvent{At: at.Format(time.RFC3339Nano), Client: c.label, Op: op, Phase: run.phase(at), Kind: kind, Detail: detail})
}

// stats 回傳量測期的排程統計；statsAt 依槽位時間分到量測期或暖機（schedule 只含正式期）。
func (run *worldRun) stats(role string) *schedStats { return run.statsAt(role, run.measure) }

func (run *worldRun) statsAt(role string, at time.Time) *schedStats {
	run.schedMu.Lock()
	defer run.schedMu.Unlock()
	table := run.sched
	if !run.measure.IsZero() && at.Before(run.measure) {
		table = run.schedWarmup
	}
	s := table[role]
	if s == nil {
		s = &schedStats{}
		table[role] = s
	}
	return s
}

// ---------------------------------------------------------------
// 入口
// ---------------------------------------------------------------

func runWorld(cfg *loadConfig, wcfg worldLoadConfig) (*worldReport, error) {
	m, err := loadWorldManifest(wcfg.ManifestPath)
	if err != nil {
		return nil, err
	}
	if cfg.Duration <= 0 || cfg.Warmup < 0 || cfg.OpTimeout <= 0 {
		return nil, errors.New("-duration / -warmup / -op-timeout 無效")
	}
	if cfg.Password == "" && m.PasswordEnv == "" {
		return nil, errors.New("需要 -password、環境變數 L1JGO_BOT_PASSWORD 或 manifest password_env")
	}
	if m.PasswordEnv != "" {
		if v := lookupEnv(m.PasswordEnv); v != "" {
			cfg.Password = v
		}
	}
	if !cfg.AllowRemote {
		if err := validateLoopback(cfg.Addr); err != nil {
			return nil, err
		}
	}
	names, itemIdx, err := loadWorldItemNames(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	terrain, err := loadWorldTerrain(wcfg.MapRoot, m)
	if err != nil {
		return nil, err
	}
	eventsPath := wcfg.EventsPath
	if eventsPath == "" && cfg.JSONPath != "" {
		eventsPath = strings.TrimSuffix(cfg.JSONPath, ".json") + ".events.ndjson"
	}

	run := &worldRun{
		cfg: cfg, m: m, names: names, items: itemIdx,
		events:  newEventLog(cfg.MaxEvents),
		metrics: map[string]*opMetrics{}, lag: map[string]*opMetrics{}, group: map[string]*opMetrics{}, rejectedLag: map[string]*opMetrics{},
		neutralByOp: map[string]*neutralCounts{}, neutralWarmupByOp: map[string]*neutralCounts{},
		sched: map[string]*schedStats{}, schedWarmup: map[string]*schedStats{}, actorAchieved: map[int]int64{}, detail: newDetailStats(),
		startInv: map[int]map[int32]int64{}, startWh: map[int]map[int32]int64{}, endWh: map[int]map[int32]int64{},
		terrain: terrain,
	}
	run.loginMetrics = newOpMetrics(cfg.MaxSamples, 3)
	run.ledger, err = newAssetLedgerWorld(eventsPath, func(at time.Time) bool {
		return !run.measure.IsZero() && run.measured(at)
	})
	if err != nil {
		return nil, err
	}

	report := newWorldReport(cfg, m, wcfg.ManifestPath, eventsPath)
	report.MapRoot, report.TerrainLoaded = wcfg.MapRoot, terrain != nil
	report.StartedAt = time.Now().Format(time.RFC3339)

	// 1. 登入（記錄登入延遲）
	if err := run.loginAll(); err != nil {
		report.Login = run.loginCounts
		report.Failure = err.Error()
		run.closeAll()
		_ = run.ledger.close()
		return report, err
	}
	report.Login = run.loginCounts
	defer run.closeAll()

	// 2. 起始資產（背包 + 倉庫角色的倉庫持有）
	if err := run.snapshotStart(); err != nil {
		report.Failure = err.Error()
		_ = run.ledger.close()
		return report, err
	}

	// 3. 執行
	run.start = time.Now()
	run.measure = run.start.Add(cfg.Warmup)
	run.stopAt = run.measure.Add(cfg.Duration)
	stopProgress := run.startProgress(60 * time.Second)
	run.runActors()
	stopProgress()
	finishedAt := time.Now()
	measuredWindow := finishedAt.Sub(run.measure)
	if measuredWindow < 0 {
		measuredWindow = 0
	}

	// 背景診斷（旁觀者覆蓋追蹤）以原操作時間窗為限，報告前收尾
	run.diagWG.Wait()

	// 4. 結束持有（倉庫）
	holdingsErr := run.collectEndWarehouse()
	if holdingsErr != nil {
		run.events.add(loadEvent{At: time.Now().Format(time.RFC3339Nano), Op: "assets", Kind: "error", Detail: holdingsErr.Error()})
	}
	ledgerErr := run.ledger.close()

	// 5. 報告
	run.fillReport(report, measuredWindow, finishedAt, holdingsErr, ledgerErr)
	if !report.OK {
		return report, errors.New(report.Failure)
	}
	return report, nil
}

func validateLoopback(addr string) error {
	host, _, err := splitHostPort(addr)
	if err != nil {
		return fmt.Errorf("-addr 格式錯誤: %w", err)
	}
	if !isLoopbackHost(host) {
		return fmt.Errorf("負載模式預設只允許 loopback（%s）；確定要對遠端施壓請加 -allow-remote", host)
	}
	return nil
}

// loadWorldItemNames 載入完整物品表：名稱索引（同名取最小 ID 分組）與完整辨識索引（名稱／gfx／desc／bless）。
func loadWorldItemNames(dataDir string) (*itemNameIndex, *worldItemIndex, error) {
	table, err := data.LoadItemTable(dataDir+"/weapon_list.yaml", dataDir+"/armor_list.yaml", dataDir+"/etcitem_list.yaml")
	if err != nil {
		return nil, nil, fmt.Errorf("載入物品表失敗（-data-dir=%s）: %w", dataDir, err)
	}
	idx := newItemNameIndex()
	// ItemTable 沒有公開列舉；物品 ID 範圍有限（<= 300000），逐一查表成本可忽略。
	for id := int32(1); id <= 300000; id++ {
		if info := table.Get(id); info != nil && info.Name != "" {
			idx.add(id, info.Name)
		}
	}
	if idx.lookup("金幣") == 0 {
		return nil, nil, fmt.Errorf("物品表缺少金幣（-data-dir=%s）", dataDir)
	}
	return idx, buildWorldItemIndex(table), nil
}

// ---------------------------------------------------------------
// 登入
// ---------------------------------------------------------------

func (run *worldRun) loginAll() error {
	cfg, m := run.cfg, run.m
	run.clients = make([]*worldClient, len(m.Actors))
	errs := make([]error, len(m.Actors))
	sem := make(chan struct{}, maxInt(1, cfg.LoginParallel))
	var wg sync.WaitGroup
	for i := range m.Actors {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			actor := &m.Actors[i]
			account := fmt.Sprintf("%s%03d", m.AccountPrefix, m.AccountStart+i)
			started := time.Now()
			b, err := dialBot(cfg.Addr, account, i, run.names, cfg.Verbose)
			if err != nil {
				errs[i] = fmt.Errorf("%s: %w", account, err)
				return
			}
			// world client 先建立、再登入：登入期 backlog（上限 512）被熱點廣播擠爆時，
			// 被淘汰的最舊封包（S_WORLD／S_OwnCharStatus／0x42 裝備欄）先經 trackLoginState 保住狀態。
			c := newWorldClient(b, actor, m.Pace.MaxPacketsPerSec, run.ledger)
			c.acquisitions = run.acquisitionSet()
			b.onEvict = c.trackLoginState
			if err := b.loginBot(account, cfg.Password, cfg.LoginTimeout); err != nil {
				b.close()
				errs[i] = fmt.Errorf("%s: %w", account, err)
				run.loginMetrics.record(outcomeError, time.Since(started), true, started)
				return
			}
			run.loginMetrics.record(outcomeSuccess, time.Since(started), true, started)
			c.startDispatcher()
			run.clients[i] = c
		}(i)
		time.Sleep(10 * time.Millisecond)
	}
	wg.Wait()
	var failed []string
	for i, err := range errs {
		run.loginCounts.Attempts++
		if err != nil {
			run.loginCounts.Errors++
			failed = append(failed, err.Error())
			run.events.add(loadEvent{At: time.Now().Format(time.RFC3339Nano), Client: fmt.Sprintf("#%d", i), Op: "login", Kind: "error", Detail: err.Error()})
			continue
		}
		run.loginCounts.Success++
	}
	if len(failed) > 0 {
		if len(failed) > 5 {
			failed = append(failed[:5], fmt.Sprintf("...共 %d 個失敗", len(failed)))
		}
		return fmt.Errorf("登入失敗: %s", strings.Join(failed, "; "))
	}
	// 出生點核對：伺服器座標須與 manifest 一致，否則 observer／NPC 距離假設不成立。
	var mismatch []string
	for _, c := range run.clients {
		x, y, _ := c.position()
		if x != c.actor.X || y != c.actor.Y {
			mismatch = append(mismatch, fmt.Sprintf("%s 在 (%d,%d) 而非 manifest (%d,%d)", c.label, x, y, c.actor.X, c.actor.Y))
		}
	}
	if len(mismatch) > 0 {
		if len(mismatch) > 5 {
			mismatch = append(mismatch[:5], fmt.Sprintf("...共 %d 個", len(mismatch)))
		}
		return fmt.Errorf("出生點不符: %s", strings.Join(mismatch, "; "))
	}
	return nil
}

func (run *worldRun) closeAll() {
	for _, c := range run.clients {
		if c != nil {
			c.close()
		}
	}
}

// ---------------------------------------------------------------
// 資產快照
// ---------------------------------------------------------------

func inventoryCounts(c *worldClient) map[int32]int64 {
	out := map[int32]int64{}
	for _, st := range c.inventorySnapshot() {
		if st.ItemID != 0 {
			out[st.ItemID] += int64(st.Count)
		}
	}
	return out
}

func (run *worldRun) warehouseCounts(c *worldClient, st *shopState) (map[int32]int64, error) {
	rows, err := run.openWarehouseW(c, st)
	if err != nil {
		return nil, err
	}
	out := map[int32]int64{}
	for _, row := range rows {
		if id := run.names.lookup(row.Name); id != 0 {
			out[id] += int64(row.Count)
		}
	}
	return out, nil
}

var warehouseShopStates sync.Map // actor index → *shopState

func (run *worldRun) warehouseState(c *worldClient) (*shopState, error) {
	v, ok := warehouseShopStates.Load(c.actor.Index)
	if ok {
		return v.(*shopState), nil
	}
	npc := run.m.Npcs[c.actor.WarehouseNpc]
	id, err := run.resolveNpc(c, npc)
	if err != nil {
		return nil, err
	}
	st := &shopState{npcObjID: id}
	warehouseShopStates.Store(c.actor.Index, st)
	return st, nil
}

func (run *worldRun) snapshotStart() error {
	for _, c := range run.clients {
		run.startInv[c.actor.Index] = inventoryCounts(c)
		if c.actor.Role == roleWorldWarehouse {
			st, err := run.warehouseState(c)
			if err != nil {
				return err
			}
			counts, err := run.warehouseCounts(c, st)
			if err != nil {
				return fmt.Errorf("%s 讀取倉庫起始持有: %w", c.label, err)
			}
			run.startWh[c.actor.Index] = counts
		}
	}
	return nil
}

func (run *worldRun) collectEndWarehouse() error {
	var firstErr error
	for _, c := range run.clients {
		if c.actor.Role != roleWorldWarehouse {
			continue
		}
		st, err := run.warehouseState(c)
		if err == nil {
			var counts map[int32]int64
			counts, err = run.warehouseCounts(c, st)
			if err == nil {
				run.endWh[c.actor.Index] = counts
				continue
			}
		}
		if firstErr == nil {
			firstErr = fmt.Errorf("%s 結束時讀取倉庫失敗: %w", c.label, err)
		}
	}
	return firstErr
}

// ---------------------------------------------------------------
// 排程：每個 actor（或配對）一條理想時間軸
// ---------------------------------------------------------------

type actorSchedule struct {
	role         string
	rng          *rand.Rand
	think        [2]int
	next         time.Time // 尊重合法冷卻的理想時間軸（容量判定用）
	rawNext      time.Time // 原始理想時間軸（不扣冷卻，僅供核對）
	participants int64     // 每個槽位代表的 actor 數：單人 1、配對 2；略過的槽位以 actor-slot 為單位計入
}

func (run *worldRun) newSchedule(role string, seed int64) *actorSchedule {
	s := &actorSchedule{role: role, rng: rand.New(rand.NewSource(seed)), think: run.m.thinkRange(role), participants: 1}
	s.next = run.start.Add(s.interval())
	s.rawNext = s.next
	return s
}

// newPairSchedule 配對（move／trade）共用一條時間軸，每個槽位記兩位 actor。
func (run *worldRun) newPairSchedule(role string, seed int64) *actorSchedule {
	s := run.newSchedule(role, seed)
	s.participants = 2
	return s
}

func (s *actorSchedule) interval() time.Duration {
	lo, hi := s.think[0], s.think[1]
	ms := lo
	if hi > lo {
		ms += s.rng.Intn(hi - lo + 1)
	}
	return time.Duration(ms) * time.Millisecond
}

// waitSlot 等到下一個理想槽位；回傳排程時間與是否應繼續。
func (run *worldRun) waitSlot(ctx context.Context, s *actorSchedule) (time.Time, bool) {
	wait := time.Until(s.next)
	if wait > 0 {
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return s.next, false
		case <-t.C:
		}
	}
	if ctx.Err() != nil {
		return s.next, false
	}
	return s.next, true
}

// advance 推進理想時間軸；若前一操作完成時間已超過下一槽位，略過被錯過的槽位而不追趕。
// advance 推進理想時間軸；若前一操作完成時間已超過下一槽位，略過被錯過的槽位而不追趕。
// states 內累積的 cooldownWait 是槽位內為遵守合法冷卻而等待的時間：排程尊重它（從完成時間扣除後再判 missed），
// 但原始等待次數與毫秒仍記錄於 CooldownBlocked，missed 只反映真正的服務延遲。
func (run *worldRun) advance(s *actorSchedule, finished time.Time, states ...*actorState) {
	slotAt := s.next
	stats := run.statsAt(s.role, slotAt)
	var blocked time.Duration
	for _, st := range states {
		if st != nil {
			blocked += st.cooldownWait
			st.cooldownWait = 0
		}
	}
	interval := s.interval()
	weight := max(1, s.participants)
	run.schedMu.Lock()
	if blocked > 0 {
		stats.CooldownBlocked++
		stats.CooldownBlockedMS += int64(blocked / time.Millisecond)
	}
	run.schedMu.Unlock()
	// 原始時間軸：不扣冷卻，完整保留原本的 offered／missed 計法；每個略過的槽位依自身時間分期（暖機／量測）
	s.rawNext = s.rawNext.Add(interval)
	for s.rawNext.Before(finished) {
		run.countSkipped(s.role, s.rawNext, weight, true)
		s.rawNext = s.rawNext.Add(interval)
	}
	// 尊重冷卻的時間軸：合法 not-before 讓整條時間軸往後移 blocked，而不是只放過本槽，
	// 這樣下一槽不會落在過去而補跑；扣除後仍晚於下一槽的部分才是服務落後 → missed（以 actor-slot 計）。
	s.next = s.next.Add(interval + blocked)
	for s.next.Before(finished) {
		run.countSkipped(s.role, s.next, weight, false)
		s.next = s.next.Add(interval)
	}
}

// countSkipped 把一個被略過的槽位記到該槽位時間所屬的分期（暖機或量測），以 participants 為權重。
func (run *worldRun) countSkipped(role string, slotAt time.Time, weight int64, raw bool) {
	stats := run.statsAt(role, slotAt)
	run.schedMu.Lock()
	defer run.schedMu.Unlock()
	if raw {
		stats.MissedRaw += weight
		stats.OfferedRaw += weight
		return
	}
	stats.Missed += weight
	stats.Offered += weight
}

// recordSlot 登記一個槽位：Attempted=實際執行、Completed=成功、Idle=無事可做；
// 每 actor 的 attempted/completed/failed/neutral 另記於 detail（僅量測期）。
func (run *worldRun) recordSlot(c *worldClient, op string, scheduled, started time.Time, executed bool, err error) {
	if errors.Is(err, errNoAction) {
		// 生命週期／補給分支占用槽位但沒有送出任何封包：是 idle，不是 attempted／completed
		executed, err = false, nil
	}
	stats := run.statsAt(c.actor.Role, scheduled)
	run.schedMu.Lock()
	stats.Offered++
	stats.OfferedRaw++
	if executed {
		stats.Attempted++
		if err == nil {
			stats.Completed++
		}
		run.actorAchieved[c.actor.Index]++
	} else {
		stats.Idle++
	}
	run.schedMu.Unlock()
	if run.measured(scheduled) {
		run.detail.recordSlot(c, executed, err, started, run.measure)
	}
	lag := started.Sub(scheduled)
	if lag < 0 {
		lag = 0
	}
	run.metric(run.lag, op).record(outcomeSuccess, lag, run.measured(scheduled), started)
}

// paced 確保同類操作不快於最小間隔（合法遊戲速度）。
func paced(ctx context.Context, last *time.Time, min time.Duration) bool {
	ok, _ := pacedWait(ctx, last, min)
	return ok
}

// pacedWait 等到合法冷卻結束並回傳請求時算出的合法 not-before 等待長度（不含 OS 喚醒延遲）。
func pacedWait(ctx context.Context, last *time.Time, min time.Duration) (bool, time.Duration) {
	var waited time.Duration
	if !last.IsZero() {
		if wait := time.Until(last.Add(min)); wait > 0 {
			t := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				t.Stop()
				return false, wait
			case <-t.C:
			}
			waited = wait // 只扣「已知合法 not-before」長度；OS 睡過頭或喚醒延遲仍算落後
		}
	}
	*last = time.Now()
	return ctx.Err() == nil, waited
}

// castReuse 回傳技能在伺服器端的全域冷卻（manifest pace.cast_reuse_*_ms；來源見 worldPace）。
func (run *worldRun) castReuse(skillID int32) time.Duration {
	if skillID == run.m.Skills.Heal {
		return time.Duration(run.m.Pace.CastReuseHealMS) * time.Millisecond
	}
	return time.Duration(run.m.Pace.CastReuseAttackMS) * time.Millisecond
}

// paceCast 施法的合法 not-before = max(上次送出＋CastIntervalMS, 上次受理（MP 下降）＋該技能冷卻＋1ms)。
// 伺服器 SkillDelayUntil 自處理時間起算且攻擊／治療共用（handler/skill.go 與 processSkill 在冷卻內靜默丟棄，不回封包）；
// 上一次受理若因伺服器停頓晚到，只看送出間隔會撞進冷卻而真逾時。正常回覆（數十 ms）時 1.5s 送出間隔仍主導，不降速；
// 沒有 ack 記錄時只看送出間隔。等待計入 cooldownWait（合法冷卻）。
func (run *worldRun) paceCast(ctx context.Context, st *actorState, c *worldClient) bool {
	interval := time.Duration(run.m.Pace.CastIntervalMS) * time.Millisecond
	if ack, delay := c.castAck(); !ack.IsZero() {
		eff := ack.Add(delay + time.Millisecond - interval)
		if eff.After(st.lastCast) {
			st.lastCast = eff
		}
	}
	return st.pace(ctx, &st.lastCast, interval)
}

// pacePotion 喝水的合法 not-before = max(上次送出＋PotionIntervalMS, 上次成功證據＋PotionDelayMS＋1ms)。
// 伺服器對治癒藥水的使用延遲（handler/item.go hasItemDelay，etcitem 40010 delay_time 500）在 UseConsumable 前靜默 return，
// 且自伺服器處理時間起算；若上一瓶因伺服器停頓延後數秒才處理並回覆，只看送出間隔會立刻再送而撞進冷卻 → 真逾時。
// 正常回覆（數十 ms）時 1s 送出間隔仍主導，不整體降速；沒有 ack 記錄時只看送出間隔。等待計入 cooldownWait（合法冷卻）。
func (run *worldRun) pacePotion(ctx context.Context, st *actorState, c *worldClient) bool {
	interval := time.Duration(run.m.Pace.PotionIntervalMS) * time.Millisecond
	if ack := c.potionAck(); !ack.IsZero() {
		// 以「等效送出時間」表達 ack 下限：eff+interval == ack+delay+1ms
		eff := ack.Add(time.Duration(run.m.Pace.PotionDelayMS)*time.Millisecond + time.Millisecond - interval)
		if eff.After(st.lastPotion) {
			st.lastPotion = eff
		}
	}
	return st.pace(ctx, &st.lastPotion, interval)
}

// pace 與 paced 相同，但把合法冷卻等待累積到 cooldownWait，供 advance 從完成時間扣除。
func (st *actorState) pace(ctx context.Context, last *time.Time, min time.Duration) bool {
	ok, waited := pacedWait(ctx, last, min)
	st.cooldownWait += waited
	return ok
}

func (run *worldRun) runActors() {
	ctx, cancel := context.WithDeadline(context.Background(), run.stopAt)
	defer cancel()
	var wg sync.WaitGroup
	driven := map[int]bool{}
	for _, c := range run.clients {
		if driven[c.actor.Index] {
			continue
		}
		switch c.actor.Role {
		case roleWorldTrade:
			partner := run.clients[*c.actor.PartnerIndex]
			driven[c.actor.Index], driven[partner.actor.Index] = true, true
			wg.Add(1)
			go func(a, b *worldClient) { defer wg.Done(); run.tradePairLoop(ctx, a, b) }(c, partner)
		case roleWorldMove:
			obs := run.clients[c.actor.ObserverIndex]
			if run.teleportPair(c, obs) {
				driven[c.actor.Index], driven[obs.actor.Index] = true, true
				wg.Add(1)
				go func(a, b *worldClient) { defer wg.Done(); run.movePairLoop(ctx, a, b) }(c, obs)
				continue
			}
			driven[c.actor.Index] = true
			wg.Add(1)
			go func(a *worldClient) { defer wg.Done(); run.moveLoopW(ctx, a) }(c)
		default:
			driven[c.actor.Index] = true
			wg.Add(1)
			go func(a *worldClient) { defer wg.Done(); run.singleLoop(ctx, a) }(c)
		}
	}
	wg.Wait()
}

// teleportPair：兩個 move 角色互為 observer 且都有書籤 → 同一時間軸驅動並一起傳送。
func (run *worldRun) teleportPair(a, b *worldClient) bool {
	return run.m.Items.TeleportScroll != 0 && b.actor.Role == roleWorldMove && b.actor.ObserverIndex == a.actor.Index &&
		a.actor.BookmarkOut != 0 && b.actor.BookmarkOut != 0
}

// singleLoop 驅動 pve / npc / warehouse / social 單一 actor。
func (run *worldRun) singleLoop(ctx context.Context, c *worldClient) {
	s := run.newSchedule(c.actor.Role, int64(c.actor.Index)+1)
	st := run.newActorState(c)
	for {
		scheduled, ok := run.waitSlot(ctx, s)
		if !ok {
			return
		}
		started := time.Now()
		var op string
		var executed bool
		var err error
		if lop, handled, lerr := run.lifecycleStep(ctx, c, st); handled {
			op, executed, err = lop, true, lerr
		} else {
			switch c.actor.Role {
			case roleWorldPvE:
				op, executed, err = run.pveStep(ctx, c, st)
			case roleWorldNpc:
				op, executed, err = run.npcStep(ctx, c, st)
			case roleWorldWarehouse:
				op, executed, err = run.warehouseStep(ctx, c, st)
			case roleWorldSocial:
				op, executed, err = run.socialStep(ctx, c, st)
			}
		}
		if errors.Is(err, errClientClosed) {
			return
		}
		run.observePveProgress(c, st, executed, err, time.Now())
		run.recordSlot(c, op, scheduled, started, executed, err)
		run.advance(s, time.Now(), st)
	}
}

// newActorState 建立角色狀態；永不銷毀：金幣、藥水、卷軸、換裝武器、交易／倉庫／商店物，其餘物品只保留起始數量。
func (run *worldRun) newActorState(c *worldClient) *actorState {
	st := &actorState{startSlots: c.slotCount(), reserved: map[int32]bool{}}
	for _, id := range []int32{run.m.Items.Gold, run.m.Items.HealPotion, run.m.Items.TeleportScroll, run.m.Items.SwapWeaponA, run.m.Items.SwapWeaponB, run.m.Items.ShopBuy, run.m.Items.ShopSell, run.m.Items.TradeItem, run.m.Items.WhItem} {
		if id != 0 {
			st.reserved[id] = true
		}
	}
	return st
}

// healObserver：施法動作證據用的 observer；沒有可用者時回固定 observer（opCastHeal 會改用自身證據並計 fallback）。
func (run *worldRun) healObserver(c *worldClient) *worldClient {
	if obs := run.pickObserver(c); obs != nil {
		return obs
	}
	return run.clients[c.actor.ObserverIndex]
}

// recordDeathAttackers 記錄死亡時有幾隻怪在攻擊（集火分析）。
func (run *worldRun) recordDeathAttackers(n int) {
	run.schedMu.Lock()
	defer run.schedMu.Unlock()
	if run.deathAttackers == nil {
		run.deathAttackers = map[int]int64{}
	}
	run.deathAttackers[n]++
}

// pickObserver 選擇可量測移動／施法的 observer：固定 observer 存活且在視野內優先，
// 否則任一同圖、15 格內、存活且連線中的其他 bot；都沒有則回 nil（呼叫端不得送出可量測移動）。
func (run *worldRun) pickObserver(c *worldClient) *worldClient {
	fixed := run.clients[c.actor.ObserverIndex]
	if run.observerInRange(c, fixed) {
		return fixed
	}
	cx, cy, _ := c.position()
	var best *worldClient
	bestDist := int32(worldObserverMaxDist + 1)
	for _, other := range run.clients {
		if other == fixed || !run.observerInRange(c, other) {
			continue // 同一套合格定義：nil／自己／斷線／死亡／不同圖／>15 格都不合格
		}
		ox, oy, _ := other.position()
		if d := chebyshev(cx, cy, ox, oy); d < bestDist {
			best, bestDist = other, d
		}
	}
	if best != nil {
		// 替代 observer 仍以收到 S_MOVE_OBJECT 為證據，與固定 observer 相同；另計 alternate_observer，
		// 不混入 observer_fallbacks（後者是沒有旁觀者、只剩自身證據的情況）。
		run.alternateObservers.Add(1)
	}
	return best
}

// afterMoveResult：移動未被確認（逾時）時座標不可信，禁止用未確認座標丟物／施法，
// 以真實回家傳送（權威 PutObject）重新同步。回彈已由權威封包同步座標，不需要。
func (run *worldRun) afterMoveResult(c *worldClient, st *actorState, err error) {
	if err == nil || errors.Is(err, errMoveRejected) || errors.Is(err, errClientClosed) {
		return
	}
	if !st.posUnverified {
		run.note(c, "move", "resync", "移動未確認，座標不可信；以回家傳送重新同步後才恢復丟物／施法")
	}
	st.posUnverified = true
	st.needsHomeRecovery = true
	st.homeFailed = false
}

// noObserver：沒有可用 observer 時不發可量測移動；若已離開出生點則安全回家。
func (run *worldRun) noObserver(c *worldClient, st *actorState) (string, bool, error) {
	px, py, _ := c.position()
	if (px != c.actor.X || py != c.actor.Y) && !st.needsHomeRecovery {
		st.needsHomeRecovery = true
		st.homeFailed = false
		run.note(c, "move", "resync", "沒有可用 observer，離開出生點後改以回家傳送恢復")
	}
	return "move", false, errNoAction
}

// longIdleAfter／longIdleNoteCap：有可用 observer 卻連續找不到可達目標的評估間隔與每 actor 診斷上限。
// 每滿 30 秒評估一次並重設計時：(1) 已離家（地圖或座標不等於出生點）→ 排入既有回家恢復（lifecycleStep 以真實卷軸封包
// 與權威 PutObject 回家；本槽仍是 idle、不送封包），只以 30 秒間隔限速、沒有次數上限，上次回家失敗（homeFailed）
// 也在下一次滿 30 秒重新打開；(2) 診斷事件 long_idle 另受 longIdleNoteCap 上限。兩者獨立。不巡邏、不改目標選擇。
const (
	longIdleAfter   = 30 * time.Second
	longIdleNoteCap = 3
)

func (run *worldRun) noteLongIdle(c *worldClient, st *actorState, obs *worldClient, unreachable int) {
	now := time.Now()
	if st.idleSince.IsZero() {
		st.idleSince = now
		return
	}
	if now.Sub(st.idleSince) < longIdleAfter {
		return
	}
	st.idleSince = now
	px, py, _ := c.position()
	cm := c.currentMap()
	if (cm != c.actor.MapID || px != c.actor.X || py != c.actor.Y) && (!st.needsHomeRecovery || st.homeFailed) {
		st.needsHomeRecovery = true
		st.homeFailed = false
		run.noteAt(c, "pve_idle", "resync", now, fmt.Sprintf("有 observer 但連續 %s 找不到可達目標且已離家：自身 (%d,%d) map %d，出生點 (%d,%d) map %d，可見活怪不可達 %d；改以回家傳送恢復",
			longIdleAfter, px, py, cm, c.actor.X, c.actor.Y, c.actor.MapID, unreachable))
	}
	if st.longIdleNotes >= longIdleNoteCap {
		return
	}
	st.longIdleNotes++
	run.noteAt(c, "pve_idle", "long_idle", now, fmt.Sprintf("連續 %s 以上找不到可達目標（第 %d/%d 筆）：自身 (%d,%d) map %d，observer %s，可見活怪不可達 %d，避開中 %d",
		longIdleAfter, st.longIdleNotes, longIdleNoteCap, px, py, cm, obs.whereabouts(), unreachable, len(st.avoidTargets)))
}

// rejectAvoidDuration：被伺服器 LOS／距離拒絕後避開同一目標的時間。
const rejectAvoidDuration = 20 * time.Second

// chaseObserverMaxDist：追怪步後與確認移動的 observer 的最大距離（observer 證據範圍 15 留 1 格）。
// 取代原本「離出生點 4 格」的靜態限制：怪物會漂移，固定半徑讓 bot 停在邊界、所有目標永遠不可達。
// 補給商人 5 格的需求由補給流程自行以回家傳送處理；死亡／失同步恢復流程不變。
const chaseObserverMaxDist = worldObserverMaxDist - 1

func (run *worldRun) avoidTarget(st *actorState, id int32) {
	if st.avoidTargets == nil {
		st.avoidTargets = map[int32]time.Time{}
	}
	st.avoidTargets[id] = time.Now().Add(rejectAvoidDuration)
}

// afterTargetTimeout：攻擊／施法對同一目標逾時（伺服器對已失效目標靜默忽略）→ 放棄鎖定並避開，
// 逾時本身仍如實計為 timeout，不降級。
func (run *worldRun) afterTargetTimeout(c *worldClient, st *actorState, id int32, err error) {
	if !errors.Is(err, errTimeout) {
		st.attackTimeouts = 0
		return
	}
	st.attackTimeouts++
	run.avoidTarget(st, id)
	st.targetID = 0
	run.note(c, "attack", "stale_target", fmt.Sprintf("目標 %d 攻擊逾時，放棄鎖定並避開 %s", id, rejectAvoidDuration))
}

// chaseGiveUpStreak：對同一目標連續回彈／無合法步達此次數即避開該目標。
const chaseGiveUpStreak = 3

// preflightEventCap：預檢與拒絕診斷各自、各分期的輸出上限（總計數不受限）。
const preflightEventCap = 200

// castLOS：有地形時回傳靜態視線判定；無地形時視為有視線（維持原行為，由伺服器裁決）。
func (run *worldRun) castLOS(c *worldClient, px, py, tx, ty int32) bool {
	if run.terrain == nil {
		return true
	}
	return run.terrain.hasLOS(c.currentMap(), px, py, tx, ty)
}

// chaseHeading 選一步追怪：位置變了就清掉回彈遮罩（遮罩只對原位置有效）；
// 步後必須仍在確認移動的 observer（obs）目前位置 chaseObserverMaxDist 格內。
func (run *worldRun) chaseHeading(c, obs *worldClient, st *actorState, px, py, tx, ty int32) (byte, bool) {
	if st.reboundX != px || st.reboundY != py {
		st.reboundMask, st.reboundX, st.reboundY = 0, px, py
	}
	ox, oy, _ := obs.position()
	return pickStep(stepPlan{
		mapID: c.currentMap(), px: px, py: py, tx: tx, ty: ty,
		anchorX: ox, anchorY: oy, maxFromAnchor: chaseObserverMaxDist,
		avoidMask: st.reboundMask, wantLOS: true, terrain: run.terrain,
	})
}

// reachableFrom 回傳「目標是否可在規則內接戰」的判定：自身已在 reach 內可直接攻擊；
// 否則必須有可用 observer，且目標在 observer 的 chaseObserverMaxDist+reach 內（追到該處仍能被確認）。
func (run *worldRun) reachableFrom(c, obs *worldClient, px, py, reach int32) func(x, y int32) bool {
	var ox, oy int32
	if obs != nil {
		ox, oy, _ = obs.position()
	}
	return func(x, y int32) bool {
		if chebyshev(px, py, x, y) <= reach {
			return true
		}
		return obs != nil && chebyshev(ox, oy, x, y) <= chaseObserverMaxDist+reach
	}
}

// afterChaseMove：回彈（仍如實計 rejected）後記住本格該朝向，不盲目重送；
// 對同一目標連續 3 次回彈即避開該目標。成功一步則清空。
func (run *worldRun) afterChaseMove(c *worldClient, st *actorState, id int32, px, py int32, heading byte, err error) {
	switch {
	case err == nil:
		st.reboundMask, st.reboundStreak = 0, 0
	case errors.Is(err, errMoveRejected):
		if st.reboundTarget != id {
			st.reboundStreak = 0
		}
		st.reboundTarget = id
		st.reboundStreak++
		ax, ay, _ := c.position() // 回彈封包已同步的權威座標
		if ax == px && ay == py {
			st.reboundMask |= 1 << heading
		} else {
			st.reboundMask, st.reboundX, st.reboundY = 0, ax, ay
		}
		if st.reboundStreak >= chaseGiveUpStreak {
			st.reboundStreak, st.reboundMask = 0, 0
			run.avoidTarget(st, id)
			st.targetID = 0
			run.note(c, "move", "stale_target", fmt.Sprintf("追目標 %d 連續 %d 次回彈，避開 %s", id, chaseGiveUpStreak, rejectAvoidDuration))
		}
	}
}

// countPreflight 累計預檢擋下的動作（量測／暖機分開），事件輸出有上限。
func (run *worldRun) countPreflight(c *worldClient, op, kind string, measured, warmup *atomic.Int64, detail string) {
	now := time.Now()
	if !run.measure.IsZero() && run.measured(now) {
		measured.Add(1)
	} else {
		warmup.Add(1)
	}
	events := &run.preflightEvents
	if run.measure.IsZero() || !run.measured(now) {
		events = &run.preflightEventsWarmup
	}
	if events.Add(1) <= preflightEventCap {
		run.noteAt(c, op, kind, now, detail)
	}
}

// noteCastRejected 在伺服器拒絕施法時留下座標與本地 LOS 判定，供對照是地形還是其他原因（有上限）。
func (run *worldRun) noteCastRejected(c *worldClient, id int32, px, py, tx, ty int32, err error) {
	now := time.Now()
	events := &run.rejectedDetailEvents
	if run.measure.IsZero() || !run.measured(now) {
		events = &run.rejectedDetailEventsWarmup
	}
	if events.Add(1) > preflightEventCap {
		return
	}
	los := "n/a"
	if run.terrain != nil {
		los = fmt.Sprintf("%v", run.terrain.hasLOS(c.currentMap(), px, py, tx, ty))
	}
	run.noteAt(c, "cast_attack", "rejected_detail", now, fmt.Sprintf("目標 %d 被拒：自身(%d,%d) 目標(%d,%d) 距離 %d 本地LOS=%s：%v", id, px, py, tx, ty, chebyshev(px, py, tx, ty), los, err))
}

// actorState 跨槽位的角色狀態。
type actorState struct {
	lastMove, lastAttack, lastCast, lastPotion time.Time
	cooldownWait                               time.Duration // 本槽位內為合法冷卻等待的總時間（advance 消費後歸零）
	lowManaUntil                               time.Time
	startSlots                                 int
	reserved                                   map[int32]bool // 起始庫存物品 ID（不可銷毀）
	fullWarned, potionWarned, scrollWarned     bool
	homeFailed                                 bool
	restock                                    *shopState
	restockFailed, restockWarned               bool
	restockTimeouts                            int
	attackTimeouts                             int                 // 同一目標連續攻擊逾時
	reboundMask                                uint8               // 在 reboundX/Y 這格已被回彈的朝向（bit=heading），不盲目重送
	reboundX, reboundY                         int32               // reboundMask 對應的位置（位置改變即失效）
	reboundStreak                              int                 // 對同一目標連續回彈次數（3 次即避開該目標）
	reboundTarget                              int32               // reboundStreak 對應的目標
	stepBlockedStreak                          int                 // 對同一目標連續無合法步（3 次即避開該目標）
	avoidTargets                               map[int32]time.Time // 被明確拒絕的目標 → 避開到期時間
	targetID                                   int32               // 鎖定中的目標（直到死亡／消失／被拒絕）
	pendingKill                                int32               // 上一槽攻擊後尚待確認死亡的目標
	posUnverified                              bool                // 移動未確認後座標不可信，回家同步前禁止丟物／施法
	needsHomeRecovery                          bool                // 重生成功後且重生點≠出生點時設定，成功回家才清除
	needsHealRecovery                          bool                // 重生後先補到 recoverHPPercent
	needsPostHome                              bool                // 回家後恢復朝向／步數
	pveNoProgressSince                         time.Time           // successful-slot/reset or recovery-attempt window; target selection is not progress
	idleSince                                  time.Time           // 有可用 observer 但連續找不到可達目標的起點（找到目標即歸零）
	longIdleNotes                              int                 // 已留下的 long_idle 診斷筆數（每 actor 上限 longIdleNoteCap）
	recoverHeals                               int
	zeroDamage                                 int64
	cycle                                      int
	steps                                      int
	kills                                      int
	attacks                                    int
	chatSeq                                    int64
	inParty                                    bool
	shop, sell, wh                             *shopState
	swapToB                                    bool
	away                                       bool // 傳送：目前在遠端書籤
}

// ---------------------------------------------------------------
// PvE
// ---------------------------------------------------------------

func (run *worldRun) pveStep(ctx context.Context, c *worldClient, st *actorState) (string, bool, error) {
	pace := run.m.Pace
	run.settleKillCheck(c, st)

	// 負重達 45% 或格數超過起始＋slack：先以真實 C_DESTROY_ITEM 清理非保留戰利品（在補血／攻擊之前）
	if op, done, err := run.weightCleanup(c, st); done {
		return op, true, err
	}
	// 長測補給：藥水低於門檻時向商人真實購買（金額與物品變動都入帳本，op=restock）
	if op, done, err := run.restockPotions(c, st); done {
		return op, true, err
	}

	hp, maxHP, mp, _ := c.vitals()
	needHeal := maxHP > 0 && hp*100/maxHP < int32(pace.HealBelowPercent)
	manaOK := time.Now().After(st.lowManaUntil)
	if needHeal {
		if run.m.Skills.Heal != 0 && manaOK && mp >= 4 {
			if !run.paceCast(ctx, st, c) {
				return "cast_heal", false, nil
			}
			c.setOp("cast_heal")
			started := time.Now()
			err := run.opCastHeal(c, run.healObserver(c), run.m.Skills.Heal)
			c.setOp("idle")
			if errors.Is(err, errLowMana) {
				run.markLowMana(c, st, "cast_heal", mp)
				err = nil // 資源狀態，不是失敗；改喝水
			} else {
				run.finishOp(c, "cast_heal", started, err)
				return "cast_heal", true, err
			}
		}
		if !run.pacePotion(ctx, st, c) {
			return "potion", false, nil
		}
		if c.countOf(run.m.Items.HealPotion) == 0 {
			run.warnResource(c, &st.potionWarned, "potion", "治癒藥水耗盡，PvE 無法補血")
			return "potion", false, nil
		}
		c.setOp("potion")
		started := time.Now()
		err := run.opPotion(c)
		c.setOp("idle")
		run.finishOp(c, "potion", started, err)
		if err == nil {
			run.potions.Add(1)
		}
		return "potion", true, err
	}

	if st.attacks > 0 && st.attacks%10 == 0 && !st.posUnverified {
		// 每 10 次攻擊做一次自丟自撿（真實 C_DROP / C_GET 路徑；座標未確認時不做）
		st.attacks++
		c.setOp("pickup")
		err := run.opDropPickup(c)
		c.setOp("idle")
		if err == nil {
			run.dropPickups.Add(1)
		}
		return "pickup", true, err
	}

	// 座標未確認：不得丟物／施法／選怪，等生命週期回家同步
	if st.posUnverified {
		return "pve_idle", false, nil
	}
	useSpell := run.m.Skills.Attack != 0 && manaOK && mp >= 10
	// 施法可在 2 格內；近戰需靠到 1 格（2 格的近戰會被判 MISS）。
	reach := int32(1)
	if useSpell {
		reach = 2
	}
	px, py, _ := c.position()
	// 可達性以確認移動的 observer 目前位置為錨：追到目標 reach 內的落點仍須在 observer 證據範圍內。
	// 沒有可用 observer 時只能打已在 reach 內的目標（追怪需要移動證據）。
	obs := run.pickObserver(c)
	reachable := run.reachableFrom(c, obs, px, py, reach)
	// 鎖定目標：沿用現有目標直到死亡／消失／被拒絕／越出可達範圍，不每槽換怪把多隻引到同一對
	id, tx, ty, found := int32(0), int32(0), int32(0), false
	if st.targetID != 0 {
		if until, skip := st.avoidTargets[st.targetID]; skip && time.Now().Before(until) {
			st.targetID = 0
		} else if x, y, ok := c.objectPos(st.targetID); ok && reachable(x, y) {
			id, tx, ty, found = st.targetID, x, y, true
		} else {
			st.targetID = 0 // 消失或漂出可達範圍：解除鎖定，不避開（它可能再晃回來）
		}
	}
	if !found {
		var unreachable int
		id, tx, ty, found, unreachable = c.nearestReachableMob(run.m.mobGfx(), st.avoidTargets, reachable)
		if !found {
			if unreachable > 0 {
				detail := fmt.Sprintf("可見 %d 隻活怪全部超出 observer 追怪範圍（%d+%d 格）或無 observer，本槽 idle", unreachable, chaseObserverMaxDist, reach)
				if obs == nil {
					detail = fmt.Sprintf("可見 %d 隻活怪但沒有可用 observer 確認移動，只能等目標進入 %d 格", unreachable, reach)
				}
				run.countPreflight(c, "pve_idle", "no_reachable_target", &run.noReachableTarget, &run.noReachableTargetWarmup, detail)
			}
			if obs == nil {
				// 沒有可用 observer：離家的 actor 走既有回家恢復（noObserver 只在離開出生點時排入），槽位仍是 idle
				run.noObserver(c, st)
				st.idleSince = time.Time{}
			} else {
				run.noteLongIdle(c, st, obs, unreachable)
			}
			return "pve_idle", false, nil
		}
		st.targetID = id
	}
	st.idleSince = time.Time{}
	dist := chebyshev(px, py, tx, ty)
	// 目標超過伺服器攻擊接受範圍（已知目標 > 20 格會被靜默忽略）：放棄該目標，不原地重送
	if dist > 20 {
		run.avoidTarget(st, id)
		st.targetID = 0
		return "pve_idle", false, nil
	}
	// 施法距離 2 格但靜態地形無視線：伺服器 canSkillReachTarget 會回 msg 280，不送施法，改走一步靠近（相鄰永遠有視線）
	losBlocked := useSpell && dist == 2 && !run.castLOS(c, px, py, tx, ty)
	if losBlocked {
		run.countPreflight(c, "cast_attack", "los_blocked", &run.losBlocked, &run.losBlockedWarmup,
			fmt.Sprintf("目標 %d 無視線不施法：自身(%d,%d) 目標(%d,%d) 距離 %d，改走位", id, px, py, tx, ty, dist))
	}
	if dist > reach || losBlocked {
		if !st.pace(ctx, &st.lastMove, time.Duration(pace.MoveStepMS)*time.Millisecond) {
			return "move", false, nil
		}
		// 步距冷卻等待後重讀自身與目標座標再規劃：怪物在冷卻期間移動時不以過期座標踩無效步
		nx, ny, ok := c.objectPos(id)
		if !ok {
			st.targetID = 0
			return "pve_idle", false, nil
		}
		tx, ty = nx, ny
		px, py, _ = c.position()
		if chebyshev(px, py, tx, ty) <= 1 {
			// 已相鄰（怪走過來了）：本槽不走位，下一槽直接攻擊
			return "move", false, nil
		}
		// 冷卻後重選 observer（它也可能移動／死亡）；沒有就不發可量測移動
		mobs := run.pickObserver(c)
		if mobs == nil {
			return run.noObserver(c, st)
		}
		// 向目標走一步：縮短距離、步後仍在 observer 證據範圍內、避開本格已回彈的朝向；有地形時只走靜態可通行且優先有視線的格
		heading, ok := run.chaseHeading(c, mobs, st, px, py, tx, ty)
		if !ok {
			run.countPreflight(c, "move", "step_blocked", &run.stepBlocked, &run.stepBlockedWarmup,
				fmt.Sprintf("目標 %d 沒有合法步：自身(%d,%d) 目標(%d,%d) 距離 %d 回彈遮罩 %08b observer %s", id, px, py, tx, ty, dist, st.reboundMask, mobs.label))
			st.stepBlockedStreak++
			if st.stepBlockedStreak >= chaseGiveUpStreak {
				st.stepBlockedStreak = 0
				run.avoidTarget(st, id)
				st.targetID = 0
				run.note(c, "move", "stale_target", fmt.Sprintf("目標 %d 連續 %d 槽無合法步，避開 %s", id, chaseGiveUpStreak, rejectAvoidDuration))
			}
			return "move", false, errNoAction
		}
		st.stepBlockedStreak = 0
		c.setOp("move")
		started := time.Now()
		err := run.opMove(c, mobs, heading)
		c.setOp("idle")
		run.finishOp(c, "move", started, err)
		run.afterMoveResult(c, st, err)
		run.afterChaseMove(c, st, id, px, py, heading, err)
		return "move", true, err
	}

	if useSpell {
		prevCast := st.lastCast
		if !run.paceCast(ctx, st, c) {
			return "cast_attack", false, nil
		}
		// 冷卻等待後重讀自身與目標座標：目標可能已移動／消失，不以過期座標送出會被拒的施法
		nx, ny, ok := c.objectPos(id)
		px, py, _ = c.position()
		if !ok {
			st.lastCast = prevCast
			st.targetID = 0
			return "pve_idle", false, nil
		}
		if nd := chebyshev(px, py, nx, ny); nd > reach || (nd == 2 && !run.castLOS(c, px, py, nx, ny)) {
			if nd == 2 {
				run.countPreflight(c, "cast_attack", "los_blocked", &run.losBlocked, &run.losBlockedWarmup,
					fmt.Sprintf("冷卻後目標 %d 無視線不施法：自身(%d,%d) 目標(%d,%d)，下一槽走位", id, px, py, nx, ny))
			}
			st.lastCast = prevCast
			return "cast_attack", false, nil
		}
		tx, ty = nx, ny
		c.setOp("cast_attack")
		started := time.Now()
		err := run.opCastAttack(c, run.m.Skills.Attack, id, tx, ty)
		c.setOp("idle")
		if errors.Is(err, errRejected) {
			// 伺服器明確拒絕（msg 280 LOS／距離）：短暫避開該目標，並留下含座標與本地 LOS 判定的診斷
			run.avoidTarget(st, id)
			run.noteCastRejected(c, id, px, py, tx, ty, err)
		}
		if errors.Is(err, errLowMana) {
			run.markLowMana(c, st, "cast_attack", mp)
			// 當槽改近戰，不重複失敗施法
		} else {
			run.finishOp(c, "cast_attack", started, err)
			run.afterTargetTimeout(c, st, id, err)
			st.attacks++
			if err == nil {
				run.hits.Add(1)
			}
			run.checkKill(c, st, id)
			return "cast_attack", true, err
		}
	}
	if !st.pace(ctx, &st.lastAttack, time.Duration(pace.AttackIntervalMS)*time.Millisecond) {
		return "attack", false, nil
	}
	c.setOp("attack")
	started := time.Now()
	dmg, err := run.opAttack(c, id, tx, ty)
	c.setOp("idle")
	run.finishOp(c, "attack", started, err)
	run.afterTargetTimeout(c, st, id, err)
	st.attacks++
	if err == nil {
		if dmg == 0 {
			st.zeroDamage++
			run.zeroDamage.Add(1)
		} else {
			run.hits.Add(1)
		}
	}
	run.checkKill(c, st, id)
	return "attack", true, err
}

// warnResource 資源耗盡時記一次事件（報告需明記，不得視為正常 PvE）。
func (run *worldRun) warnResource(c *worldClient, flag *bool, op, detail string) {
	if *flag {
		return
	}
	*flag = true
	run.lowResource.Add(1)
	run.note(c, op, "resource", detail)
}

func (run *worldRun) markLowMana(c *worldClient, st *actorState, op string, mp int32) {
	st.lowManaUntil = time.Now().Add(30 * time.Second)
	run.lowMana.Add(1)
	run.note(c, op, "resource", fmt.Sprintf("MP 不足（mp=%d），30 秒內改近戰／藥水等待回魔", mp))
}

// checkKill 攻擊後短暫等待死亡動作（在同一 tick 送達），計入擊殺數。
// checkKill 不再在槽位內等待觀測（純觀測等待會被誤算成服務延遲）：
// 立即檢查一次，未死則留到下一槽開頭由 settleKillCheck 再看死亡動作是否已到。
func (run *worldRun) checkKill(c *worldClient, st *actorState, npcID int32) {
	if c.npcDead(npcID) {
		st.kills++
		run.kills.Add(1)
		st.pendingKill = 0
		return
	}
	st.pendingKill = npcID
}

// settleKillCheck 在槽位開頭結算上一槽的擊殺觀測。
func (run *worldRun) settleKillCheck(c *worldClient, st *actorState) {
	if st.pendingKill != 0 && c.npcDead(st.pendingKill) {
		st.kills++
		run.kills.Add(1)
	}
	st.pendingKill = 0
}

func headingToward(px, py, tx, ty int32) byte {
	dx, dy := tx-px, ty-py
	// 先走南北，再走東西；八方向僅在同時需要時使用
	switch {
	case dy < 0 && dx == 0:
		return 0
	case dy > 0 && dx == 0:
		return 4
	case dx > 0 && dy == 0:
		return 2
	case dx < 0 && dy == 0:
		return 6
	case dx > 0 && dy < 0:
		return 1
	case dx > 0 && dy > 0:
		return 3
	case dx < 0 && dy > 0:
		return 5
	default:
		return 7
	}
}

func mustPos(c *worldClient) (int32, int32) {
	x, y, _ := c.position()
	return x, y
}

// ---------------------------------------------------------------
// move：南北往返；配對時每 TeleportEvery 步一起書籤傳送
// ---------------------------------------------------------------

func (run *worldRun) moveLoopW(ctx context.Context, c *worldClient) {
	s := run.newSchedule(roleWorldMove, int64(c.actor.Index)+1)
	st := run.newActorState(c)
	for {
		scheduled, ok := run.waitSlot(ctx, s)
		if !ok {
			return
		}
		started := time.Now()
		if lop, handled, lerr := run.lifecycleStep(ctx, c, st); handled {
			if errors.Is(lerr, errClientClosed) {
				return
			}
			run.recordSlot(c, lop, scheduled, started, true, lerr)
			run.advance(s, time.Now(), st)
			continue
		}
		if !st.pace(ctx, &st.lastMove, time.Duration(run.m.Pace.MoveStepMS)*time.Millisecond) {
			return
		}
		heading := southNorthHeading(st.steps) // fixture 只保證南方一格可走：先南再北
		obs := run.pickObserver(c)
		if obs == nil {
			op, executed, nerr := run.noObserver(c, st)
			run.recordSlot(c, op, scheduled, started, executed, nerr)
			run.advance(s, time.Now(), st)
			continue
		}
		c.setOp("move")
		moveStart := time.Now() // 延遲只量伺服器往返，不含步距冷卻等待
		err := run.opMove(c, obs, heading)
		c.setOp("idle")
		run.finishOp(c, "move", moveStart, err)
		if errors.Is(err, errClientClosed) {
			return
		}
		run.afterMoveResult(c, st, err)
		if err == nil {
			st.steps++
		}
		run.recordSlot(c, "move", scheduled, started, true, err)
		run.advance(s, time.Now(), st)
	}
}

// southNorthHeading：偶數步往南（4）、奇數步往北（0），回到原點。
func southNorthHeading(step int) byte {
	if step%2 == 0 {
		return 4
	}
	return 0
}

func (run *worldRun) movePairLoop(ctx context.Context, a, b *worldClient) {
	s := run.newPairSchedule(roleWorldMove, int64(a.actor.Index)+1)
	st := &actorState{}
	states := map[*worldClient]*actorState{a: run.newActorState(a), b: run.newActorState(b)} // 每人獨立節奏與冷卻
	every := run.m.Items.TeleportEvery
	for {
		scheduled, ok := run.waitSlot(ctx, s)
		if !ok {
			return
		}
		// 任一人死亡／需恢復：本槽只做生命週期，兩人回家後同步重置步數與方向
		lifecycle := false
		for _, c := range []*worldClient{a, b} {
			cs := states[c]
			if lop, handled, lerr := run.lifecycleStep(ctx, c, cs); handled {
				if errors.Is(lerr, errClientClosed) {
					return
				}
				lifecycle = true
				run.recordSlot(c, lop, scheduled, time.Now(), true, lerr)
				if lop == "teleport" && lerr == nil {
					st.steps, st.away = 0, false
				}
			}
		}
		if lifecycle {
			run.advance(s, time.Now(), states[a], states[b])
			continue
		}
		if every > 0 && st.steps > 0 && st.steps%every == 0 {
			// 兩人依序傳送（出去 / 回家）
			for _, c := range []*worldClient{a, b} {
				bookmark, expect := c.actor.BookmarkOut, c.actor.TeleportTo
				if st.away {
					bookmark = c.actor.BookmarkHome
					expect = &worldLoc{MapID: c.actor.MapID, X: c.actor.X, Y: c.actor.Y}
				}
				if c.countOf(run.m.Items.TeleportScroll) == 0 {
					run.warnResource(c, &st.scrollWarned, "teleport", "傳送卷軸耗盡，停止傳送")
					break
				}
				c.setOp("teleport")
				ts := time.Now()
				err := run.opTeleport(c, bookmark, expect)
				c.setOp("idle")
				run.finishOp(c, "teleport", ts, err)
				if errors.Is(err, errClientClosed) {
					return
				}
				if err == nil {
					run.teleports.Add(1)
				}
				run.recordSlot(c, "teleport", scheduled, ts, true, err)
			}
			st.away = !st.away
			st.steps = 0 // 傳送後重置方向：下一步先往南
			run.advance(s, time.Now(), states[a], states[b])
			continue
		}
		heading := southNorthHeading(st.steps)
		moved := true
		for _, pair := range [][2]*worldClient{{a, b}, {b, a}} {
			mover, obs := pair[0], pair[1]
			if !run.observerInRange(mover, obs) {
				obs = run.pickObserver(mover)
			}
			if obs == nil {
				op, executed, nerr := run.noObserver(mover, states[mover])
				run.recordSlot(mover, op, scheduled, time.Now(), executed, nerr)
				moved = false
				continue
			}
			if !states[mover].pace(ctx, &states[mover].lastMove, time.Duration(run.m.Pace.MoveStepMS)*time.Millisecond) {
				return
			}
			mover.setOp("move")
			ms := time.Now()
			err := run.opMove(mover, obs, heading)
			mover.setOp("idle")
			run.finishOp(mover, "move", ms, err)
			if errors.Is(err, errClientClosed) {
				return
			}
			run.afterMoveResult(mover, states[mover], err)
			if err != nil {
				moved = false
			}
			run.recordSlot(mover, "move", scheduled, ms, true, err)
		}
		if !moved {
			// 任一人未確認移動：不推進步數，等生命週期把兩人同步回家後重置
			run.advance(s, time.Now(), states[a], states[b])
			continue
		}
		st.steps++
		run.advance(s, time.Now(), states[a], states[b])
	}
}

// ---------------------------------------------------------------
// npc：買 → 喝 → 賣（若有收購 NPC）→ 換裝
// ---------------------------------------------------------------

func (run *worldRun) npcStep(ctx context.Context, c *worldClient, st *actorState) (string, bool, error) {
	it := run.m.Items
	if st.shop == nil {
		npc := run.m.Npcs[c.actor.ShopNpc]
		id, err := run.resolveNpc(c, npc)
		if err != nil {
			run.finishOp(c, "shop_buy", time.Now(), fmt.Errorf("%w: %v", errSkipped, err))
			return "shop_buy", true, err
		}
		st.shop = &shopState{npcObjID: id}
		if it.ShopSell != 0 {
			sell := run.m.Npcs[c.actor.SellNpc]
			if sid, err := run.resolveNpc(c, sell); err == nil {
				if sid == id {
					st.sell = st.shop
				} else {
					st.sell = &shopState{npcObjID: sid}
				}
			}
		}
	}
	steps := []string{"shop_buy", "potion"}
	if it.ShopSell != 0 && st.sell != nil {
		steps = append(steps, "shop_sell")
	}
	if it.SwapWeaponA != 0 {
		steps = append(steps, "equip")
	}
	op := steps[st.cycle%len(steps)]
	st.cycle++
	c.setOp(op)
	defer c.setOp("idle")
	started := time.Now()
	var err error
	switch op {
	case "shop_buy":
		err = run.opShopBuy(c, st.shop, run.m.Npcs[c.actor.ShopNpc].CastleTaxRate)
		if err == nil {
			run.buys.Add(1)
			run.shopPaid.Add(shopPaymentForListPrice(it.ShopBuyPrice, it.ShopBuyQty, run.m.Npcs[c.actor.ShopNpc].CastleTaxRate))
		}
	case "potion":
		if !run.pacePotion(ctx, st, c) {
			return op, false, nil
		}
		err = run.opPotion(c)
		if err == nil {
			run.potions.Add(1)
		}
	case "shop_sell":
		err = run.opShopSell(c, st.sell)
		if err == nil {
			run.sells.Add(1)
			run.shopEarned.Add(int64(it.ShopSellPrice) * int64(it.ShopSellQty))
		}
	case "equip":
		weapon := it.SwapWeaponA
		if st.swapToB {
			weapon = it.SwapWeaponB
		}
		st.swapToB = !st.swapToB
		err = run.opEquip(c, weapon)
	}
	run.finishOp(c, op, started, err)
	return op, true, err
}

// ---------------------------------------------------------------
// warehouse
// ---------------------------------------------------------------

func (run *worldRun) warehouseStep(_ context.Context, c *worldClient, st *actorState) (string, bool, error) {
	if st.wh == nil {
		ws, err := run.warehouseState(c)
		if err != nil {
			run.finishOp(c, "warehouse_cycle", time.Now(), fmt.Errorf("%w: %v", errSkipped, err))
			return "warehouse_cycle", true, err
		}
		st.wh = ws
	}
	c.setOp("warehouse_cycle")
	defer c.setOp("idle")
	withdrew, err := run.opWarehouseCycle(c, st.wh)
	if withdrew {
		run.withdrawals.Add(1)
	}
	return "warehouse_cycle", true, err
}

// ---------------------------------------------------------------
// social：聊天 → 組隊 → 離隊
// ---------------------------------------------------------------

// partyInviteRange：伺服器 PartySystem.Invite 的距離規則（Chebyshev <= 7 且同地圖，否則 msg 952）。
const partyInviteRange = 7

// partnerReadyForParty：固定 partner 同圖、存活、連線中且在 7 格內才送組隊邀請（pre-send 合法檢查，不是結果中立化）。
func (run *worldRun) partnerReadyForParty(c, partner *worldClient) (bool, string) {
	cx, cy, _ := c.position()
	px, py, _ := partner.position()
	switch {
	case partner.isClosed():
		return false, "partner 連線已關閉"
	case partner.isDead():
		return false, "partner 死亡中"
	case partner.currentMap() != c.currentMap():
		return false, fmt.Sprintf("partner 在地圖 %d，自身在 %d", partner.currentMap(), c.currentMap())
	case chebyshev(cx, cy, px, py) > partyInviteRange:
		return false, fmt.Sprintf("partner 距離 %d > %d", chebyshev(cx, cy, px, py), partyInviteRange)
	}
	return true, ""
}

func (run *worldRun) socialStep(_ context.Context, c *worldClient, st *actorState) (string, bool, error) {
	partner := run.clients[*c.actor.PartnerIndex]
	var op string
	switch st.cycle % 3 {
	case 0:
		op = "chat"
	case 1:
		op = "party_invite"
	default:
		op = "party_leave"
	}
	// cycle 照常推進：遠方 partner 不得把其他可行的 chat 整分鐘堵死
	st.cycle++
	// 送出前合法檢查：chat 需要同圖、存活、連線中且 <= 15 格的真實旁觀者（固定 observer 或同圖其他 bot）；
	// party 只認固定 partner 且須在伺服器 7 格規則內。不成立就本槽 pre-send idle（errNoAction：不計 attempt／completed），
	// 不送出註定失敗的請求；送出後的錯誤仍由低層 op 照原規則記錄。
	switch op {
	case "chat":
		obs := run.pickObserver(c) // 合格定義（含連線中）集中在 observerInRange
		if obs == nil {
			run.countPreflight(c, "chat", "no_observer", &run.socialBlocked, &run.socialBlockedWarmup,
				fmt.Sprintf("pre-send idle：沒有同圖、存活、連線中且 <= %d 格的旁觀者；固定 observer %s", worldObserverMaxDist, run.clients[c.actor.ObserverIndex].whereabouts()))
			return op, false, errNoAction
		}
		c.setOp(op)
		defer c.setOp("idle")
		started := time.Now()
		st.chatSeq++
		err := run.opChat(c, obs, st.chatSeq)
		run.finishOp(c, op, started, err)
		return op, true, err
	case "party_invite":
		if ok, why := run.partnerReadyForParty(c, partner); !ok {
			run.countPreflight(c, "party_invite", "partner_unavailable", &run.socialBlocked, &run.socialBlockedWarmup,
				fmt.Sprintf("pre-send idle：%s；partner %s", why, partner.whereabouts()))
			return op, false, errNoAction
		}
	}
	c.setOp(op)
	defer c.setOp("idle")
	started := time.Now()
	var err error
	switch op {
	case "party_invite":
		err = run.opPartyInvite(c, partner)
		st.inParty = err == nil
	case "party_leave":
		if !st.inParty {
			return op, false, nil
		}
		err = run.opPartyLeave(c)
		st.inParty = false
	}
	run.finishOp(c, op, started, err)
	return op, true, err
}

// ---------------------------------------------------------------
// trade pair
// ---------------------------------------------------------------

func (run *worldRun) tradePairLoop(ctx context.Context, a, b *worldClient) {
	s := run.newPairSchedule(roleWorldTrade, int64(a.actor.Index)+1)
	states := map[*worldClient]*actorState{a: run.newActorState(a), b: run.newActorState(b)}
	initiatorIsA := true
	for {
		scheduled, ok := run.waitSlot(ctx, s)
		if !ok {
			return
		}
		// 任一人死亡／需恢復（重生 → 補血 → 回家 → 恢復面對面朝向）：本槽不交易
		lifecycle := false
		for _, c := range []*worldClient{a, b} {
			if lop, handled, lerr := run.lifecycleStep(ctx, c, states[c]); handled {
				if errors.Is(lerr, errClientClosed) {
					return
				}
				lifecycle = true
				run.recordSlot(c, lop, scheduled, time.Now(), true, lerr)
			}
		}
		if lifecycle {
			run.advance(s, time.Now(), states[a], states[b])
			continue
		}
		started := time.Now()
		init, resp := a, b
		if !initiatorIsA {
			init, resp = b, a
		}
		init.setOp("trade")
		resp.setOp("trade")
		err := run.opTrade(init, resp)
		init.setOp("idle")
		resp.setOp("idle")
		if errors.Is(err, errNoAction) {
			// 送出前歧義（partner 格疊著其他 bot）：沒有送出任何封包，計 pre-send idle 與 social_preflight_blocked，
			// 事件 partner_tile_shared；cycle 照常推進（下一槽換發起方再試）
			run.countPreflight(init, "trade", "partner_tile_shared", &run.socialBlocked, &run.socialBlockedWarmup,
				fmt.Sprintf("pre-send idle：%v；init %s；partner %s", err, init.whereabouts(), resp.whereabouts()))
			run.recordSlot(a, "trade", scheduled, started, false, errNoAction)
			run.recordSlot(b, "trade", scheduled, started, false, errNoAction)
			initiatorIsA = !initiatorIsA
			run.advance(s, time.Now(), states[a], states[b])
			continue
		}
		run.finishOp(init, "trade", started, err)
		run.mirrorOp(resp, "trade", started, err)
		if errors.Is(err, errClientClosed) {
			return
		}
		// 配對兩人各算一個活躍槽位
		run.recordSlot(a, "trade", scheduled, started, true, err)
		run.recordSlot(b, "trade", scheduled, started, true, err)
		initiatorIsA = !initiatorIsA
		run.advance(s, time.Now(), states[a], states[b])
	}
}

// ---------------------------------------------------------------
// 報告
// ---------------------------------------------------------------

func (run *worldRun) fillReport(r *worldReport, window time.Duration, finishedAt time.Time, holdingsErr, ledgerErr error) {
	r.MeasuredS = window.Seconds()
	r.FinishedAt = finishedAt.Format(time.RFC3339)
	r.WorkloadStartedAt = run.start.Format(time.RFC3339Nano)
	r.MeasuredStartedAt = run.measure.Format(time.RFC3339Nano)
	r.LoginLatency = run.loginMetrics.report(0).Latency

	run.metricsMu.Lock()
	for name, m := range run.metrics {
		r.Ops[name] = m.report(window)
	}
	for name, m := range run.lag {
		r.Lag[name] = m.report(window).Latency
	}
	for key, m := range run.group {
		parts := strings.SplitN(key, "|", 2)
		if r.ByPlacement[parts[0]] == nil {
			r.ByPlacement[parts[0]] = map[string]opReport{}
		}
		r.ByPlacement[parts[0]][parts[1]] = m.report(window)
	}
	run.metricsMu.Unlock()

	run.schedMu.Lock()
	for role, s := range run.sched {
		r.Schedule[role] = *s
	}
	for role, s := range run.schedWarmup {
		r.ScheduleWarmup[role] = *s
	}
	run.schedMu.Unlock()

	for name, op := range r.Ops {
		if target, ok := run.m.SLO[name]; ok && op.Success > 0 {
			r.SLO[name] = sloResult{P95Target: target[0], P99Target: target[1], P95: op.Latency.P95, P99: op.Latency.P99,
				OK: op.Latency.P95 <= target[0] && op.Latency.P99 <= target[1]}
		}
	}
	if target, ok := run.m.SLO["login"]; ok {
		r.SLO["login"] = sloResult{P95Target: target[0], P99Target: target[1], P95: r.LoginLatency.P95, P99: r.LoginLatency.P99,
			OK: r.LoginLatency.P95 <= target[0] && r.LoginLatency.P99 <= target[1]}
	}

	var sent int64
	for _, c := range run.clients {
		r.PacketBufferOverflows += c.overflows.Load()
		r.LoginBacklogEvicted += c.evicted.Load()
		sent += c.sentTotal.Load()
	}
	r.SentPackets = sent
	r.Totals = worldTotals{
		Kills: run.kills.Load(), Potions: run.potions.Load(), DropPickups: run.dropPickups.Load(),
		ShopBuys: run.buys.Load(), ShopSells: run.sells.Load(), ShopPaid: run.shopPaid.Load(), ShopEarned: run.shopEarned.Load(),
		WarehouseWithdrawals: run.withdrawals.Load(), Teleports: run.teleports.Load(),
		Deaths: run.restarts.Load(), LowManaEvents: run.lowMana.Load(),
		AttackHits: run.hits.Load(), AttackZeroDamage: run.zeroDamage.Load(),
		LootDestroyed: run.destroyed.Load(), ResourceExhaustedEvents: run.lowResource.Load(),
		Interrupted: run.interrupted.Load(), ObserverFallbacks: run.observerFallbacks.Load(), HomeReturns: run.homeReturns.Load(),
		TargetLost: run.targetLost.Load(), Overweight: run.overweight.Load(), AlternateObservers: run.alternateObservers.Load(),
		ObserverLost:       run.observerLost.Load(),
		SelfConfirmedHeals: run.selfConfirmedHeals.Load(), HealObserverConfirmed: run.healObserverConfirmed.Load(), HealBroadcastMissing: run.healBroadcastMissing.Load(),
		HealBroadcastSuperseded: run.healBroadcastSuperseded.Load(),
		Restocks:                run.restocks.Load(), RestockQty: run.restockQty.Load(), RestockPaid: run.restockPaid.Load(),
		Rejected:            run.rejected.Load(),
		LOSPreflightBlocked: run.losBlocked.Load(), LOSPreflightBlockedWarmup: run.losBlockedWarmup.Load(),
		StepPreflightBlocked: run.stepBlocked.Load(), StepPreflightBlockedWarmup: run.stepBlockedWarmup.Load(),
		NoReachableTarget: run.noReachableTarget.Load(), NoReachableTargetWarmup: run.noReachableTargetWarmup.Load(),
		NpcStale: run.npcStale.Load(), NpcStaleWarmup: run.npcStaleWarmup.Load(),
		SocialPreflightBlocked: run.socialBlocked.Load(), SocialPreflightBlockedWarmup: run.socialBlockedWarmup.Load(),
	}
	run.metricsMu.Lock()
	for name, m := range run.rejectedLag {
		r.RejectedLatency[name] = m.report(window).Latency
	}
	run.metricsMu.Unlock()
	r.Neutral, r.NeutralWarmup = run.neutralSnapshot()
	run.schedMu.Lock()
	for n, count := range run.deathAttackers {
		r.DeathAttackers[fmt.Sprint(n)] = count
	}
	run.schedMu.Unlock()
	r.PerActor = run.detail.actorReports()
	r.PerMinute = run.detail.minuteReports()
	if t := r.Totals; t.AttackHits+t.AttackZeroDamage > 0 && t.AttackZeroDamage*2 > t.AttackHits+t.AttackZeroDamage {
		r.Uncovered = append(r.Uncovered, fmt.Sprintf("attack：無傷攻擊 %d 次佔多數（有效 %d），PvE 可能處於資源耗盡或目標無效，不得視為正常", t.AttackZeroDamage, t.AttackHits))
	}
	if r.Totals.ResourceExhaustedEvents > 0 {
		r.Uncovered = append(r.Uncovered, fmt.Sprintf("resource：%d 位 actor 發生資源耗盡（藥水／卷軸／背包），見 events kind=resource", r.Totals.ResourceExhaustedEvents))
	}
	if run.m.Items.ShopSell == 0 {
		r.Uncovered = append(r.Uncovered, "shop_sell：manifest items.shop_sell=0，NPC 賣出未覆蓋")
	}
	if run.m.Items.SwapWeaponA == 0 {
		r.Uncovered = append(r.Uncovered, "equip：未設定 swap_weapon_a/b，換裝未覆蓋")
	}
	if run.m.Items.TeleportScroll == 0 {
		r.Uncovered = append(r.Uncovered, "teleport：未設定 teleport_scroll／書籤，轉圖未覆蓋")
	}
	if run.m.Skills.Attack == 0 {
		r.Uncovered = append(r.Uncovered, "cast_attack：skills.attack=0，攻擊技能未覆蓋")
	}
	for _, name := range []string{"attack", "cast_attack", "cast_heal", "potion", "pickup", "shop_buy", "trade", "warehouse_cycle", "chat", "party_invite", "teleport", "equip", "shop_sell"} {
		if op, ok := r.Ops[name]; !ok || op.Success+op.Warmup.Success == 0 {
			if !strings.HasPrefix(joinStrings(r.Uncovered, "\n"), name) {
				r.Uncovered = append(r.Uncovered, name+"：本輪沒有任何成功樣本，不得視為通過")
			}
		}
	}
	sort.Strings(r.Uncovered)

	r.AssetAggregates = run.ledger.aggregates()
	r.AssetEventCount = run.ledger.eventCount()
	r.Holdings = run.holdings()
	r.AssetChecks = run.assetChecks()
	_, r.UnexplainedGains = run.ledger.unexplainedGains()
	r.LootEvidenceCount, r.LootEvidence = run.ledger.lootEvidenceSnapshot()
	run.slowMu.Lock()
	r.SlowSuccessCount = run.slowCount
	r.SlowSuccesses = append([]slowEvent(nil), run.slowEvents...)
	run.slowMu.Unlock()
	r.Totals.UnmatchedLootMessages = run.unmatchedLootMessages
	r.Events, r.EventsDropped = run.events.snapshot()
	r.Disconnects = run.disconnects.Load()
	r.OK, r.Failure = run.judge(r, holdingsErr, ledgerErr)
	r.CapacityStatus, r.CapacityPass, r.CapacityReasons = run.capacity(r)
}

// 第一階段容量判定門檻。
const (
	capacityMinWarmup   = 300 * time.Second  // warmup 5 分
	capacityMinMeasured = 1200 * time.Second // 正式 20 分
	capacityMinSamples  = 20                 // 每個必要操作至少 20 個量測成功樣本
	capacityMaxMissed   = 0.05               // 排程略過比例上限
	capacityMaxIdle     = 0.25               // 無事可做比例上限
)

// capacity 嚴格判定：OK 只代表沒有錯誤；capacity_pass 另要求必要操作都有足夠樣本、
// 全部 SLO 達標、無資源耗盡、排程落後／閒置在上限內、每位 actor 都活躍。
// 短於正式長度的執行標為 incomplete，不得宣稱通過。
func (run *worldRun) capacity(r *worldReport) (status string, pass bool, reasons []string) {
	if !r.OK {
		reasons = append(reasons, "基本判定失敗: "+r.Failure)
	}
	required := []string{"move", "potion", "drop", "pickup", "shop_buy", "trade", "trade_confirm",
		"warehouse_deposit", "warehouse_withdraw", "warehouse_cycle", "chat", "party_invite", "party_leave"}
	if run.m.Skills.Attack != 0 {
		required = append(required, "cast_attack")
	} else {
		required = append(required, "attack")
	}
	if run.m.Items.TeleportScroll != 0 {
		required = append(required, "teleport")
	}
	if run.m.Items.SwapWeaponA != 0 {
		required = append(required, "equip")
	}
	if run.m.Items.ShopSell != 0 {
		required = append(required, "shop_sell")
	}
	for _, name := range required {
		op, ok := r.Ops[name]
		if !ok || op.Success < capacityMinSamples {
			reasons = append(reasons, fmt.Sprintf("%s 量測成功樣本 %d < %d", name, op.Success, capacityMinSamples))
		}
	}
	for _, name := range sortedSLOKeys(r.SLO) {
		if s := r.SLO[name]; !s.OK {
			reasons = append(reasons, fmt.Sprintf("%s p95=%.1f/p99=%.1f 超過目標 %.0f/%.0f", name, s.P95, s.P99, s.P95Target, s.P99Target))
		}
	}
	for _, u := range r.Uncovered {
		reasons = append(reasons, "未覆蓋: "+u)
	}
	if r.Totals.ResourceExhaustedEvents > 0 || r.Totals.LowManaEvents > 0 {
		reasons = append(reasons, fmt.Sprintf("資源狀態: 耗盡 %d 次、MP 不足 %d 次", r.Totals.ResourceExhaustedEvents, r.Totals.LowManaEvents))
	}
	var totalOps int64
	for _, op := range r.Ops {
		totalOps += op.Attempts
	}
	var interruptedMeasured int64
	for _, n := range r.Neutral {
		interruptedMeasured += n.Interrupted + n.ObserverLost
	}
	if totalOps > 0 && interruptedMeasured*100 > totalOps {
		reasons = append(reasons, fmt.Sprintf("量測期死亡中斷＋旁觀者失效 %d 次超過量測期操作數 %d 的 1%%", interruptedMeasured, totalOps))
	}
	// 拒絕比例逐操作判定：分母 = 該操作 success + errors + timeouts + rejected，不以全體移動量稀釋施法拒絕
	for _, name := range sortedNeutralKeys(r.Neutral) {
		n := r.Neutral[name]
		if n.Rejected == 0 {
			continue
		}
		op := r.Ops[name]
		denom := op.Success + op.Errors + op.Timeouts + n.Rejected
		if denom > 0 && n.Rejected*100 > denom {
			reasons = append(reasons, fmt.Sprintf("%s 明確拒絕 %d / %d 超過 1%%（見 events kind=rejected、rejected_latency.%s）", name, n.Rejected, denom, name))
		}
	}
	// 每位 actor 逐操作套用同一組 SLO（>= 20 個成功樣本才判），避免少數人的延遲被全體百分位掩蓋
	actorViolations := 0
	var actorExamples []string
	for _, a := range r.PerActor {
		for _, op := range sortedActorOps(a.Ops) {
			sum := a.Ops[op]
			target, ok := run.m.SLO[op]
			if !ok || sum.Success < capacityMinSamples {
				continue
			}
			if sum.P95 > target[0] || sum.P99 > target[1] {
				actorViolations++
				if len(actorExamples) < 5 {
					actorExamples = append(actorExamples, fmt.Sprintf("actor %d %s p95=%.1f/p99=%.1f（目標 %.0f/%.0f，n=%d）", a.Actor, op, sum.P95, sum.P99, target[0], target[1], sum.Success))
				}
			}
		}
	}
	if actorViolations > 0 {
		reasons = append(reasons, fmt.Sprintf("%d 個 (actor, 操作) 超過 SLO，例如 %s", actorViolations, strings.Join(actorExamples, "；")))
	}
	// 每位 actor 在每個完整 60 秒桶至少 1 次真正 completed；漏掉的分鐘算 0，最後未滿 60 秒的桶不計
	if completeMinutes := int(r.MeasuredS / 60); completeMinutes > 0 {
		if gaps, examples := run.detail.minuteGaps(run.clients, completeMinutes); gaps > 0 {
			reasons = append(reasons, fmt.Sprintf("%d 個 (actor, 分鐘) 桶沒有任何真正 completed（共 %d actor × %d 分鐘），例如 %s", gaps, len(run.clients), completeMinutes, strings.Join(examples, "、")))
		}
	}
	if r.Totals.Overweight > 0 {
		reasons = append(reasons, fmt.Sprintf("超重拒絕 %d 次（msg 110／316），戰利品清理不足", r.Totals.Overweight))
	}
	if r.Totals.ObserverFallbacks > 0 {
		// 僅剩朝向變更等需要旁觀者而無旁觀者的情況；自我治療已改為三項權威證據（self_confirmed_heals），不在此列
		reasons = append(reasons, fmt.Sprintf("observer 不在視野改用自身證據 %d 次（死亡／遠離）", r.Totals.ObserverFallbacks))
	}
	for _, role := range sortedScheduleKeys(r.Schedule) {
		s := r.Schedule[role]
		if s.Offered == 0 {
			reasons = append(reasons, role+" 沒有任何排程槽位")
			continue
		}
		if float64(s.Missed)/float64(s.Offered) > capacityMaxMissed {
			reasons = append(reasons, fmt.Sprintf("%s 排程略過 %d/%d 超過 %.0f%%", role, s.Missed, s.Offered, capacityMaxMissed*100))
		}
		if float64(s.Idle)/float64(s.Offered) > capacityMaxIdle {
			reasons = append(reasons, fmt.Sprintf("%s 閒置 %d/%d 超過 %.0f%%", role, s.Idle, s.Offered, capacityMaxIdle*100))
		}
	}
	inactive := 0
	for _, c := range run.clients {
		if run.detail.completedOf(c.actor.Index) == 0 {
			inactive++
		}
	}
	if inactive > 0 {
		reasons = append(reasons, fmt.Sprintf("%d 位 actor 在正式期沒有任何真實成功操作", inactive))
	}
	incomplete := run.cfg.Warmup < capacityMinWarmup || time.Duration(r.MeasuredS*float64(time.Second)) < capacityMinMeasured
	switch {
	case incomplete:
		reasons = append([]string{fmt.Sprintf("執行長度不足正式門檻（warmup %.0fs / measured %.0fs，需 %.0fs / %.0fs）", r.WarmupS, r.MeasuredS, capacityMinWarmup.Seconds(), capacityMinMeasured.Seconds())}, reasons...)
		return "incomplete", false, reasons
	case len(reasons) == 0:
		return "pass", true, nil
	default:
		return "fail", false, reasons
	}
}

func sortedActorOps(m map[string]actorOpSummary) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortedNeutralKeys(m map[string]neutralCounts) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortedSLOKeys(m map[string]sloResult) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortedScheduleKeys(m map[string]schedStats) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func (run *worldRun) holdings() []actorHoldings {
	out := make([]actorHoldings, 0, len(run.clients))
	for _, c := range run.clients {
		h := actorHoldings{
			Actor: c.actor.Index, Account: fmt.Sprintf("%s%03d", run.m.AccountPrefix, run.m.AccountStart+c.actor.Index),
			CharName: c.charName, CharID: c.charID, Role: c.actor.Role,
			Inventory: stringKeys(inventoryCounts(c)), StartInv: stringKeys(run.startInv[c.actor.Index]),
			NetEvents: map[string]int64{},
		}
		if wh, ok := run.endWh[c.actor.Index]; ok {
			h.Warehouse = stringKeys(wh)
		}
		if wh, ok := run.startWh[c.actor.Index]; ok {
			h.StartWh = stringKeys(wh)
		}
		run.ledger.mu.Lock()
		for item, net := range run.ledger.perActor[c.actor.Index] {
			h.NetEvents[fmt.Sprint(item)] = net
		}
		run.ledger.mu.Unlock()
		h.Objects, h.AmbiguousGroups = run.items.describe(c)
		out = append(out, h)
	}
	return out
}

func stringKeys(m map[int32]int64) map[string]int64 {
	out := make(map[string]int64, len(m))
	for k, v := range m {
		out[fmt.Sprint(k)] = v
	}
	return out
}

// assetChecks 守恆規則：每條以帳本彙總或總持有核對。
func (run *worldRun) assetChecks() []assetCheck {
	it := run.m.Items
	var checks []assetCheck
	add := func(name string, item int32, expected, actual int64, note string) {
		checks = append(checks, assetCheck{Name: name, ItemID: item, Expected: expected, Actual: actual, OK: expected == actual, Note: note})
	}
	// 1. 交易對稱：trade 期間金幣與物品淨變動為 0
	add("trade_gold_symmetric", it.Gold, 0, run.ledger.netFor("trade", it.Gold), "對稱交換後雙方金幣淨變動應為 0")
	add("trade_item_symmetric", it.TradeItem, 0, run.ledger.netFor("trade", it.TradeItem), "")
	// 2. 倉庫：物品存領淨 0，金幣 = -手續費×領出次數
	whNet := run.ledger.netFor("warehouse_deposit", it.WhItem) + run.ledger.netFor("warehouse_withdraw", it.WhItem) + run.ledger.netFor("warehouse_cycle", it.WhItem)
	add("warehouse_item_roundtrip", it.WhItem, 0, whNet, "存入與領出數量相抵")
	whGold := run.ledger.netFor("warehouse_deposit", it.Gold) + run.ledger.netFor("warehouse_withdraw", it.Gold) + run.ledger.netFor("warehouse_cycle", it.Gold)
	add("warehouse_fee", it.Gold, -int64(it.WhFee)*run.withdrawals.Load(), whGold, "每次成功領出扣手續費")
	// 3. 商店
	add("shop_buy_gold", it.Gold, run.shopPaid.Load(), run.ledger.minusFor("shop_buy", it.Gold), "列表價＋戰爭稅 15%＋城堡稅")
	add("shop_buy_gold_evidenced", it.Gold, run.ledger.lootFor("shop_buy", it.Gold), run.ledger.plusFor("shop_buy", it.Gold), "購買期間的金幣增加須全部有掉落訊息證據")
	add("shop_buy_item", it.ShopBuy, int64(it.ShopBuyQty)*run.buys.Load(), run.ledger.plusFor("shop_buy", it.ShopBuy), "")
	if it.ShopSell != 0 {
		add("shop_sell_gold", it.Gold, run.shopEarned.Load(), run.ledger.netFor("shop_sell", it.Gold), "收購價無稅")
		add("shop_sell_item", it.ShopSell, -int64(it.ShopSellQty)*run.sells.Load(), run.ledger.netFor("shop_sell", it.ShopSell), "")
	}
	// 3b. 補給購買（PvE 長測）：列表價＋稅，數量入帳
	if it.RestockBelow > 0 {
		add("restock_gold", it.Gold, run.restockPaid.Load(), run.ledger.minusFor("restock", it.Gold), "補給購買扣款（含稅）")
		add("restock_item", it.HealPotion, run.restockQty.Load(), run.ledger.plusFor("restock", it.HealPotion), "")
		// 補給期間的金幣增加只能來自已由 msg 143／813 證實的掉落：預期＝已配對證據總和，實際＝plus；無證據即不符
		add("restock_gold_evidenced", it.Gold, run.ledger.lootFor("restock", it.Gold), run.ledger.plusFor("restock", it.Gold), "補給期間的金幣增加須全部有掉落訊息證據")
	}
	// 4. 藥水消耗
	add("potion_consumed", it.HealPotion, run.potions.Load(), run.ledger.minusFor("potion", it.HealPotion), "每次成功喝水 -1；喝水期間同時入包的掉落藥水不計入消耗")
	// 5. 自丟自撿淨 0
	add("drop_pickup_roundtrip", it.HealPotion, 0, run.ledger.netFor("drop", it.HealPotion)+run.ledger.netFor("pickup", it.HealPotion), "")
	// 5b. 任何無掉落證據的正向變動都是失敗：預期 0
	var unmatchedGains, unmatchedLoot int64
	for _, c := range run.clients {
		g, l := c.flushLootMatching()
		unmatchedGains += g
		unmatchedLoot += l
	}
	count, _ := run.ledger.unexplainedGains()
	add("unexplained_asset_gains", 0, 0, count, "正向變動必須對應已解析的 msg 143／813（同 actor、同物品、同數量、3 秒內）")
	run.unmatchedLootMessages = unmatchedLoot
	_ = unmatchedGains
	// 6. 每位 actor：結束背包 − 起始背包 = 事件淨額（追蹤一致性）
	mismatch := 0
	for _, c := range run.clients {
		end := inventoryCounts(c)
		start := run.startInv[c.actor.Index]
		run.ledger.mu.Lock()
		nets := run.ledger.perActor[c.actor.Index]
		run.ledger.mu.Unlock()
		items := map[int32]bool{}
		for k := range end {
			items[k] = true
		}
		for k := range start {
			items[k] = true
		}
		for k := range nets {
			items[k] = true
		}
		for item := range items {
			if end[item]-start[item] != nets[item] {
				mismatch++
				if mismatch <= 5 {
					add(fmt.Sprintf("actor_%d_tracking", c.actor.Index), item, end[item]-start[item], nets[item], "背包變動與事件淨額不一致")
				}
			}
		}
	}
	add("actor_tracking_mismatches", 0, 0, int64(mismatch), "所有 actor 的背包變動都有對應事件")
	// 7. 全域：Σ(背包+倉庫) 結束 = 起始 + Σ 事件淨額（倉庫端變動由領出／存入事件反映在背包）
	for _, item := range []int32{it.Gold, it.HealPotion} {
		var startTotal, endTotal, netTotal int64
		for _, c := range run.clients {
			startTotal += run.startInv[c.actor.Index][item] + run.startWh[c.actor.Index][item]
			endTotal += inventoryCounts(c)[item] + run.endWh[c.actor.Index][item]
		}
		for _, a := range run.ledger.aggregates() {
			if a.ItemID == item {
				netTotal += a.Net
			}
		}
		// 倉庫中持有的變化不產生背包事件；以倉庫起訖差補回
		var whDelta int64
		for idx := range run.endWh {
			whDelta += run.endWh[idx][item] - run.startWh[idx][item]
		}
		add("global_conservation", item, startTotal+netTotal+whDelta, endTotal, "Σ背包＋倉庫 = 起始 + 事件淨額 + 倉庫淨額")
	}
	return checks
}

func (run *worldRun) judge(r *worldReport, holdingsErr, ledgerErr error) (bool, string) {
	var reasons []string
	for _, chk := range r.AssetChecks {
		if !chk.OK {
			reasons = append(reasons, fmt.Sprintf("資產核對失敗 %s item=%d 預期=%d 實際=%d", chk.Name, chk.ItemID, chk.Expected, chk.Actual))
		}
	}
	if holdingsErr != nil {
		reasons = append(reasons, "結束時倉庫持有讀取失敗: "+holdingsErr.Error())
	}
	if ledgerErr != nil {
		reasons = append(reasons, "資產事件檔寫入失敗: "+ledgerErr.Error())
	}
	if r.Disconnects > 0 {
		reasons = append(reasons, fmt.Sprintf("斷線 %d 次", r.Disconnects))
	}
	if r.PacketBufferOverflows > 0 {
		reasons = append(reasons, fmt.Sprintf("收包緩衝溢出 %d 次", r.PacketBufferOverflows))
	}
	for _, name := range sortedOpKeys(r.Ops) {
		op := r.Ops[name]
		if op.Errors > 0 || op.Timeouts > 0 || op.Warmup.Errors > 0 || op.Warmup.Timeouts > 0 {
			reasons = append(reasons, fmt.Sprintf("%s 錯誤=%d 逾時=%d（warmup 錯誤=%d 逾時=%d）", name, op.Errors, op.Timeouts, op.Warmup.Errors, op.Warmup.Timeouts))
		}
	}
	if len(reasons) == 0 {
		return true, ""
	}
	if len(reasons) > 12 {
		reasons = append(reasons[:12], fmt.Sprintf("...共 %d 項", len(reasons)))
	}
	return false, strings.Join(reasons, "; ")
}
