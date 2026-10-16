package main

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"sort"
	"strings"
)

// worldReport 是 world 情境的 JSON 報告。
type worldReport struct {
	Scenario          string         `json:"scenario"`
	ServerAddr        string         `json:"server_addr"`
	ManifestPath      string         `json:"manifest_path"`
	MapRoot           string         `json:"map_root"`       // -world-map-root；空字串表示未做地形預檢
	TerrainLoaded     bool           `json:"terrain_loaded"` // 地形是否載入（有 root 必為 true，缺圖即啟動失敗）
	Clients           int            `json:"clients"`
	Roles             map[string]int `json:"roles"`
	HotspotActors     int            `json:"hotspot_actors"`
	StartedAt         string         `json:"started_at"`
	WorkloadStartedAt string         `json:"workload_started_at"`
	MeasuredStartedAt string         `json:"measured_started_at"`
	FinishedAt        string         `json:"finished_at"`
	WarmupS           float64        `json:"warmup_s"`
	DurationS         float64        `json:"duration_s"`
	MeasuredS         float64        `json:"measured_s"`
	OpTimeoutS        float64        `json:"op_timeout_s"`
	Pace              worldPace      `json:"pace"`

	Login        opCounts      `json:"login"`
	LoginLatency latencyReport `json:"login_latency"`

	// Ops 以 client 端完成時間計；Lag 為實際開始時間減理想排程時間（排程落後）。
	Ops map[string]opReport      `json:"ops"`
	Lag map[string]latencyReport `json:"lag"`
	// Neutral：各操作不計成功／失敗的結果（rejected／interrupted／target_lost／overweight），逐操作列出。
	Neutral       map[string]neutralCounts `json:"neutral"`
	NeutralWarmup map[string]neutralCounts `json:"neutral_warmup"` // 暖機期對照，不進容量門檻
	// RejectedLatency：各操作從送出到收到明確拒絕的耗時（毫秒）。
	RejectedLatency map[string]latencyReport       `json:"rejected_latency"`
	ByPlacement     map[string]map[string]opReport `json:"by_placement"` // hotspot / spread → op
	Schedule        map[string]schedStats          `json:"schedule"`     // role → 量測期 offered/attempted/completed/missed/idle/cooldown_blocked（另有 offered_raw/missed_raw 原始時間軸）
	// ScheduleWarmup：暖機期的同一組統計，只供對照，不計入容量門檻。
	ScheduleWarmup map[string]schedStats `json:"schedule_warmup"`
	SLO            map[string]sloResult  `json:"slo"`
	Totals         worldTotals           `json:"totals"`
	Uncovered      []string              `json:"uncovered"`

	AssetEventsFile string       `json:"asset_events_file"`
	AssetEventCount int64        `json:"asset_event_count"`
	AssetAggregates []assetAgg   `json:"asset_aggregates"`
	AssetChecks     []assetCheck `json:"asset_checks"`
	// UnexplainedGains：沒有掉落訊息證據的正向背包變動（前 200 筆；任何一筆都使 unexplained_asset_gains 失敗）。
	UnexplainedGains []unexplainedGain `json:"unexplained_gains"`
	// SlowSuccesses：量測期成功但超過該操作 p99 目標的單筆記錄（前 500 筆），含本地節流時間，供與伺服器 loop 對時。
	SlowSuccessCount int64       `json:"slow_success_count"`
	SlowSuccesses    []slowEvent `json:"slow_successes"`
	// LootEvidence：已配對掉落證據（背包增額＋原始 msg 143／813）；報告保留前 2000 筆，NDJSON 事件檔以 kind=loot_evidence 保留全部。
	LootEvidenceCount int64           `json:"loot_evidence_count"`
	LootEvidence      []lootEvidence  `json:"loot_evidence"`
	Holdings          []actorHoldings `json:"holdings"`

	// DeathAttackers：死亡時死前 15 秒內攻擊者數 → 次數（集火分析，key 為攻擊者數）。
	DeathAttackers map[string]int64 `json:"death_attackers"`
	// PerActor：量測期每位 actor 的 attempted/completed/failed/neutral/idle 與各操作延遲摘要。
	PerActor []actorReport `json:"per_actor"`
	// PerMinute：量測期每分鐘各操作的成功數與延遲，不能只看整體平均。
	PerMinute map[string][]minuteSummary `json:"per_minute"`

	Events                []loadEvent `json:"events"`
	EventsDropped         int64       `json:"events_dropped"`
	Disconnects           int64       `json:"disconnects"`
	PacketBufferOverflows int64       `json:"packet_buffer_overflows"`
	// LoginBacklogEvicted：登入期 backlog（512）滿而淘汰的封包總數；>0 表示熱點登入壅塞，狀態已由 trackLoginState 保住（診斷）。
	LoginBacklogEvicted int64 `json:"login_backlog_evicted"`
	SentPackets         int64 `json:"sent_packets"`
	// OK：沒有錯誤／逾時／斷線／溢出／資產不符。
	OK      bool   `json:"ok"`
	Failure string `json:"failure,omitempty"`
	// CapacityStatus：pass / fail / incomplete；pass 另要求必要操作樣本、SLO、資源、排程與每人活躍全部達標。
	CapacityStatus  string   `json:"capacity_status"`
	CapacityPass    bool     `json:"capacity_pass"`
	CapacityReasons []string `json:"capacity_reasons,omitempty"`
}

type sloResult struct {
	P95Target float64 `json:"p95_target_ms"`
	P99Target float64 `json:"p99_target_ms"`
	P95       float64 `json:"p95_ms"`
	P99       float64 `json:"p99_ms"`
	OK        bool    `json:"ok"`
}

type worldTotals struct {
	Kills                int64 `json:"kills"`
	Potions              int64 `json:"potions"`
	DropPickups          int64 `json:"drop_pickups"`
	ShopBuys             int64 `json:"shop_buys"`
	ShopSells            int64 `json:"shop_sells"`
	ShopPaid             int64 `json:"shop_paid_gold"`
	ShopEarned           int64 `json:"shop_earned_gold"`
	WarehouseWithdrawals int64 `json:"warehouse_withdrawals"`
	Teleports            int64 `json:"teleports"`
	Deaths               int64 `json:"deaths"`
	LowManaEvents        int64 `json:"low_mana_events"`
	AttackHits           int64 `json:"attack_hits"`
	AttackZeroDamage     int64 `json:"attack_zero_damage"`
	LootDestroyed        int64 `json:"loot_destroyed"`
	// ResourceExhaustedEvents：藥水／卷軸耗盡或背包滿且無可清理物的 actor 數（報告必須明記）。
	ResourceExhaustedEvents int64 `json:"resource_exhausted_events"`
	// Interrupted：操作期間死亡、伺服器依規則忽略的請求（不計成功也不計失敗）。
	Interrupted int64 `json:"interrupted"`
	// ObserverFallbacks：沒有任何旁觀者可用、改以自身權威封包（MP/HP/特效）為證據的施法／朝向次數；計入容量門檻。
	ObserverFallbacks int64 `json:"observer_fallbacks"`
	// AlternateObservers：固定 observer 不可用，改由其他同圖視野內 bot 收到廣播確認的次數；證據等同固定 observer，不影響容量門檻。
	AlternateObservers int64 `json:"alternate_observers"`
	// SelfConfirmedHeals：無旁觀者時以 MP 扣除＋自身 S_EFFECT＋HP 上升／已滿 HP 三項權威證據確認的自我治療；不影響容量門檻。
	SelfConfirmedHeals int64 `json:"self_confirmed_heals"`
	// HealObserverConfirmed／HealBroadcastMissing：有旁觀者時的廣播覆蓋統計與漏廣播診斷（自身證據齊全才會計入，非失敗）。
	HealObserverConfirmed int64 `json:"heal_observer_confirmed"`
	HealBroadcastMissing  int64 `json:"heal_broadcast_missing"`
	// HealBroadcastSuperseded：旁觀者觀察尚未完成即被同一 actor 的下一次施法取代（censored），不計 confirmed／missing。
	HealBroadcastSuperseded int64 `json:"heal_broadcast_superseded"`
	HomeReturns             int64 `json:"home_returns"`            // 死亡重生後以卷軸回出生點次數
	TargetLost              int64 `json:"target_lost"`             // 受理後目標已被他人擊殺或移出視野（不計成功／失敗）
	ObserverLost            int64 `json:"observer_lost"`           // 等待移動廣播期間旁觀者死亡／換圖／離開範圍（有狀態證據；與 interrupted 合併受 1% 門檻）
	UnmatchedLootMessages   int64 `json:"unmatched_loot_messages"` // 有 msg 143／813 但無對應背包變動（資訊）
	Overweight              int64 `json:"overweight"`              // 超重被 msg 110／316 拒絕（不計成功／失敗，需清理）
	Restocks                int64 `json:"restocks"`                // 補給購買次數
	RestockQty              int64 `json:"restock_qty"`             // 補給瓶數
	RestockPaid             int64 `json:"restock_paid_gold"`
	Rejected                int64 `json:"rejected"` // 受理後被系統訊息明確拒絕（msg 280 LOS 等；不計成功／失敗，計入容量門檻）
	// LOSPreflightBlocked／StepPreflightBlocked：有 -world-map-root 時，施法前靜態 LOS 預檢擋下的施法、
	// 以及沒有合法追怪步（地形不可通行／本格回彈遮罩／observer 範圍）而 idle 的槽。沒送出任何請求，不計 attempt／success；
	// 另列暖機期數字供對照。
	LOSPreflightBlocked        int64 `json:"los_preflight_blocked"`
	LOSPreflightBlockedWarmup  int64 `json:"los_preflight_blocked_warmup"`
	StepPreflightBlocked       int64 `json:"step_preflight_blocked"`
	StepPreflightBlockedWarmup int64 `json:"step_preflight_blocked_warmup"`
	// NoReachableTarget：有活怪可見但全部在 observer 追怪範圍（14+reach）外、或沒有可用 observer 而無法追的 idle 槽；
	// 不避開目標、不計 stale_target，純粹是 idle 的歸因（計入 idle 門檻，不另放寬）。
	NoReachableTarget       int64 `json:"no_reachable_target"`
	NoReachableTargetWarmup int64 `json:"no_reachable_target_warmup"`
	// NpcStale：補給送出前驗證到快取的 NPC objectID 失效（不同圖／不在視野／即時距離 > 5）而重新解析的次數；沒送封包。
	NpcStale       int64 `json:"npc_stale"`
	NpcStaleWarmup int64 `json:"npc_stale_warmup"`
	// SocialPreflightBlocked：social 送出前合法檢查不成立（chat 無同圖存活 <=15 格旁觀者；party partner 非同圖／死亡／斷線／>7 格）
	// 而 pre-send idle 的槽；不送請求、不計 attempt／success，計入 idle 門檻。
	SocialPreflightBlocked       int64 `json:"social_preflight_blocked"`
	SocialPreflightBlockedWarmup int64 `json:"social_preflight_blocked_warmup"`
}

func newWorldReport(cfg *loadConfig, m *worldManifest, manifestPath, eventsPath string) *worldReport {
	r := &worldReport{
		Scenario: "world", ServerAddr: cfg.Addr, ManifestPath: manifestPath, Clients: len(m.Actors), Roles: m.roleCounts(),
		WarmupS: cfg.Warmup.Seconds(), DurationS: cfg.Duration.Seconds(), OpTimeoutS: cfg.OpTimeout.Seconds(), Pace: m.Pace,
		Ops: map[string]opReport{}, Lag: map[string]latencyReport{}, RejectedLatency: map[string]latencyReport{}, ByPlacement: map[string]map[string]opReport{},
		Schedule: map[string]schedStats{}, ScheduleWarmup: map[string]schedStats{}, SLO: map[string]sloResult{}, AssetEventsFile: eventsPath, DeathAttackers: map[string]int64{},
	}
	for _, a := range m.Actors {
		if a.Hotspot {
			r.HotspotActors++
		}
	}
	return r
}

func writeWorldJSON(path string, r *worldReport) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

func printWorldSummary(r *worldReport) {
	fmt.Println("========================================")
	fmt.Printf("  world 結果  clients=%d warmup=%.0fs measured=%.1fs hotspot=%d\n", r.Clients, r.WarmupS, r.MeasuredS, r.HotspotActors)
	roles := make([]string, 0, len(r.Roles))
	for k := range r.Roles {
		roles = append(roles, k)
	}
	sort.Strings(roles)
	for _, k := range roles {
		s := r.Schedule[k]
		fmt.Printf("  role %-9s n=%-4d offered=%d attempted=%d completed=%d missed=%d idle=%d cooldown_blocked=%d(%dms) raw_missed=%d/%d\n", k, r.Roles[k], s.Offered, s.Attempted, s.Completed, s.Missed, s.Idle, s.CooldownBlocked, s.CooldownBlockedMS, s.MissedRaw, s.OfferedRaw)
	}
	fmt.Printf("  登入: %d/%d 成功  p95=%.1fms p99=%.1fms\n", r.Login.Success, r.Login.Attempts, r.LoginLatency.P95, r.LoginLatency.P99)
	for _, name := range sortedOpKeys(r.Ops) {
		op := r.Ops[name]
		if op.Attempts == 0 && op.Warmup.Attempts == 0 {
			continue
		}
		lag := r.Lag[name]
		slo := ""
		if s, ok := r.SLO[name]; ok {
			if s.OK {
				slo = " SLO✅"
			} else {
				slo = fmt.Sprintf(" SLO❌(%.0f/%.0f)", s.P95Target, s.P99Target)
			}
		}
		fmt.Printf("  %-19s ok=%d err=%d timeout=%d  p50=%.1f p95=%.1f p99=%.1f max=%.1fms  %.2f/s  lag p95=%.0fms%s\n",
			name, op.Success, op.Errors, op.Timeouts, op.Latency.P50, op.Latency.P95, op.Latency.P99, op.Latency.Max, op.Throughput, lag.P95, slo)
	}
	t := r.Totals
	fmt.Printf("  totals: kills=%d potions=%d drop/pickup=%d buys=%d(paid %d) sells=%d(earned %d) withdrawals=%d teleports=%d deaths=%d lowMana=%d sent=%d\n",
		t.Kills, t.Potions, t.DropPickups, t.ShopBuys, t.ShopPaid, t.ShopSells, t.ShopEarned, t.WarehouseWithdrawals, t.Teleports, t.Deaths, t.LowManaEvents, r.SentPackets)
	for _, chk := range r.AssetChecks {
		mark := "✅"
		if !chk.OK {
			mark = "❌"
		}
		fmt.Printf("  %s %s item=%d expected=%d actual=%d\n", mark, chk.Name, chk.ItemID, chk.Expected, chk.Actual)
	}
	fmt.Printf("  資產事件 %d 筆 → %s\n", r.AssetEventCount, r.AssetEventsFile)
	for _, u := range r.Uncovered {
		fmt.Printf("  ⚠️  未覆蓋: %s\n", u)
	}
	if r.Disconnects > 0 {
		fmt.Printf("  ⚠️  斷線次數: %d\n", r.Disconnects)
	}
	if r.PacketBufferOverflows > 0 {
		fmt.Printf("  ⚠️  收包緩衝溢出: %d\n", r.PacketBufferOverflows)
	}
	if len(r.Events) > 0 {
		fmt.Printf("  事件 %d 筆（另略過 %d）：\n", len(r.Events), r.EventsDropped)
		for i, ev := range r.Events {
			if i >= 10 {
				fmt.Printf("    ... 其餘見 JSON\n")
				break
			}
			fmt.Printf("    [%s] %s %s %s: %s\n", ev.Phase, ev.Client, ev.Op, ev.Kind, ev.Detail)
		}
	}
	if r.OK {
		fmt.Println("  基本判定: OK（無錯誤／逾時／斷線／資產不符）")
	} else {
		fmt.Printf("  基本判定: FAIL — %s\n", r.Failure)
	}
	fmt.Printf("  容量判定: %s\n", strings.ToUpper(r.CapacityStatus))
	for i, reason := range r.CapacityReasons {
		if i >= 12 {
			fmt.Printf("    ... 其餘 %d 項見 JSON\n", len(r.CapacityReasons)-12)
			break
		}
		fmt.Printf("    - %s\n", reason)
	}
	fmt.Println("========================================")
}

func lookupEnv(name string) string { return os.Getenv(name) }

func splitHostPort(addr string) (string, string, error) { return net.SplitHostPort(addr) }

// runWorldMain 執行 world 情境並輸出摘要／JSON；回傳程序結束碼（同 runLoadMain 慣例）。
func runWorldMain(cfg *loadConfig, wcfg worldLoadConfig) int {
	fmt.Println("========================================")
	fmt.Println("  L1JGO Test Bot — world 混合負載")
	fmt.Printf("  伺服器: %s  manifest: %s  暖身: %s  量測: %s\n", cfg.Addr, wcfg.ManifestPath, cfg.Warmup, cfg.Duration)
	fmt.Println("========================================")
	report, err := runWorld(cfg, wcfg)
	if report != nil {
		printWorldSummary(report)
		if cfg.JSONPath != "" {
			if werr := writeWorldJSON(cfg.JSONPath, report); werr != nil {
				fmt.Printf("❌ 寫入 JSON 報告失敗: %v\n", werr)
				return 3
			}
			fmt.Printf("JSON 報告: %s\n", cfg.JSONPath)
		}
	}
	if err != nil {
		fmt.Printf("❌ world 負載失敗: %v\n", err)
		if report != nil && report.Login.Success == report.Login.Attempts && report.Login.Attempts > 0 {
			return 2
		}
		return 1
	}
	return 0
}
