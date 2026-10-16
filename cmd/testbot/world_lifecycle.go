package main

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/l1jgo/server/internal/net/packet"
)

// 本檔處理所有角色共用的生命週期（死亡 → 重生 → 補血 → 回家 → 恢復朝向／步數）、
// 負重清理，以及每 actor／每分鐘的統計。所有恢復動作都走真實封包並以伺服器回應為證據。

const (
	recoverHPPercent       = 80 // 回家前至少補到的血量百分比
	recoverMaxHealsPerSlot = 8  // 單一槽位內最多補血次數（受施法／藥水節奏限制）
	weightCleanupPercent   = 45 // 負重達此百分比優先銷毀非保留戰利品
)

// errOverweight：伺服器以 msg 110（攻擊）／316（施法）拒絕，角色超重。
var errOverweight = errors.New("角色超重")

// errNoAction：生命週期／補給分支占用了槽位但沒有送出任何封包（例如只記了資源事件）。
// recordSlot 將其視為 idle，不得計入 attempted／completed。
var errNoAction = errors.New("本槽未送出任何動作")

// lifecycleStep 在每個槽位開頭執行；回傳 handled=true 表示本槽已被生命週期動作占用。
// 順序：死亡 → C_RESTART；重生後血量 < 80% → 治癒術／藥水；仍在重生點 → 卷軸回 home；
// 回家後依角色恢復（trade 朝向、move 步數重置）。
func (run *worldRun) lifecycleStep(ctx context.Context, c *worldClient, st *actorState) (op string, handled bool, err error) {
	if c.isDead() {
		// 重生的 S_WORLD 會清空攻擊者表，必須在送出 Restart 前先快照
		attackers := c.attackerCount(15 * time.Second)
		c.setOp("death_restart")
		started := time.Now()
		err = run.opRestart(c)
		c.setOp("idle")
		run.finishOp(c, "death_restart", started, err)
		if err == nil {
			run.restarts.Add(1)
			rx, ry := mustPos(c)
			run.recordDeathAttackers(attackers)
			run.note(c, "death_restart", "death", fmt.Sprintf("重生於 (%d,%d)；死前 15 秒內有 %d 隻怪攻擊", rx, ry, attackers))
			st.targetID = 0
			st.posUnverified = false
			st.needsHomeRecovery = rx != c.actor.X || ry != c.actor.Y
			st.needsHealRecovery = true
			st.homeFailed = false
			st.recoverHeals = 0
		}
		return "death_restart", true, err
	}
	if st.needsHealRecovery {
		hp, maxHP, _, _ := c.vitals()
		if maxHP > 0 && hp*100/maxHP >= recoverHPPercent || st.recoverHeals >= recoverMaxHealsPerSlot*3 {
			st.needsHealRecovery = false
		} else {
			op, acted, rerr := run.recoverHP(ctx, c, st)
			if !acted && rerr == nil {
				rerr = errNoAction
			}
			return op, true, rerr
		}
	}
	if st.needsHomeRecovery && !st.homeFailed {
		if c.actor.BookmarkHome == 0 || run.m.Items.TeleportScroll == 0 {
			run.warnResource(c, &st.scrollWarned, "teleport", "沒有 home 書籤或傳送卷軸設定，死亡後無法回出生點")
			st.homeFailed = true
			return "teleport", true, errNoAction
		}
		if c.countOf(run.m.Items.TeleportScroll) == 0 {
			run.warnResource(c, &st.scrollWarned, "teleport", "傳送卷軸耗盡，死亡後無法回出生點")
			st.homeFailed = true
			return "teleport", true, errNoAction
		}
		c.setOp("teleport")
		started := time.Now()
		err = run.opTeleport(c, c.actor.BookmarkHome, &worldLoc{MapID: c.actor.MapID, X: c.actor.X, Y: c.actor.Y})
		c.setOp("idle")
		run.finishOp(c, "teleport", started, err)
		if err == nil {
			run.teleports.Add(1)
			run.homeReturns.Add(1)
			st.needsHomeRecovery = false
			st.needsPostHome = true
			st.posUnverified = false // 權威 PutObject 已同步座標
			st.targetID = 0
			st.restock, st.shop, st.sell, st.wh = nil, nil, nil, nil // 傳送後 NPC 對話狀態作廢，重新對話
		} else if !errors.Is(err, errClientClosed) {
			st.homeFailed = true
		}
		return "teleport", true, err
	}
	if st.needsPostHome {
		st.needsPostHome = false
		st.steps = 0 // move：回家後從南開始
		if c.actor.Role == roleWorldTrade || c.actor.Role == roleWorldSocial {
			// 交易須面對面：以真實 C_CHANGE_DIRECTION 恢復 manifest 朝向，由 partner 收到 S_CHANGEHEADING 為證據
			partner := run.clients[c.actor.ObserverIndex]
			if c.actor.PartnerIndex != nil {
				partner = run.clients[*c.actor.PartnerIndex]
			}
			c.setOp("heading")
			started := time.Now()
			err = run.opChangeHeading(c, partner, c.actor.Heading)
			c.setOp("idle")
			run.finishOp(c, "heading", started, err)
			return "heading", true, err
		}
	}
	return "", false, nil
}

// recoverHP 在重生點補血：有 MP 先用治癒術（observer 多半不在視野，改用自身證據），否則喝藥水。
// 回傳 acted=false 表示本次沒有送出任何補血封包（呼叫端記為 idle，不算 completed）。
func (run *worldRun) recoverHP(ctx context.Context, c *worldClient, st *actorState) (op string, acted bool, lastErr error) {
	obs := run.clients[c.actor.ObserverIndex]
	pace := run.m.Pace
	op = "cast_heal"
	for n := 0; n < recoverMaxHealsPerSlot; n++ {
		hp, maxHP, mp, _ := c.vitals()
		if maxHP > 0 && hp*100/maxHP >= recoverHPPercent {
			st.needsHealRecovery = false
			return op, acted, lastErr
		}
		st.recoverHeals++
		if run.m.Skills.Heal != 0 && mp >= 4 && time.Now().After(st.lowManaUntil) {
			if !st.pace(ctx, &st.lastCast, time.Duration(pace.CastIntervalMS)*time.Millisecond) {
				return op, acted, lastErr
			}
			c.setOp("cast_heal")
			started := time.Now()
			err := run.opCastHeal(c, obs, run.m.Skills.Heal)
			c.setOp("idle")
			acted = true
			if errors.Is(err, errLowMana) {
				run.markLowMana(c, st, "cast_heal", mp)
				continue
			}
			run.finishOp(c, "cast_heal", started, err)
			if err != nil {
				lastErr = err
				if errors.Is(err, errClientClosed) {
					return op, acted, err
				}
			}
			continue
		}
		op = "potion"
		if c.countOf(run.m.Items.HealPotion) == 0 {
			run.warnResource(c, &st.potionWarned, "potion", "治癒藥水耗盡，重生後無法補血")
			st.needsHealRecovery = false
			return op, acted, lastErr
		}
		if !st.pace(ctx, &st.lastPotion, time.Duration(pace.PotionIntervalMS)*time.Millisecond) {
			return op, acted, lastErr
		}
		c.setOp("potion")
		started := time.Now()
		err := run.opPotion(c)
		c.setOp("idle")
		acted = true
		run.finishOp(c, "potion", started, err)
		if err == nil {
			run.potions.Add(1)
		} else {
			lastErr = err
			if errors.Is(err, errClientClosed) {
				return op, acted, err
			}
		}
	}
	return op, acted, lastErr
}

// opChangeHeading 送 C_CHANGE_DIRECTION [C heading]；observer 收到 S_CHANGEHEADING [D id][C heading]。
func (run *worldRun) opChangeHeading(c, obs *worldClient, heading byte) error {
	var seen *pktWaiter
	if run.observerInRange(c, obs) {
		seen = obs.expect(func(rp *ReceivedPacket) bool {
			if rp.Opcode() != packet.S_OPCODE_CHANGEHEADING {
				return false
			}
			r := rp.NewReader()
			return r.ReadD() == c.charID && r.ReadC() == heading
		})
	} else {
		run.observerFallbacks.Add(1)
	}
	w := packet.NewWriterWithOpcode(packet.C_OPCODE_CHANGE_DIRECTION)
	w.WriteC(heading)
	if err := c.sendPkt(w); err != nil {
		if seen != nil {
			obs.cancel(seen)
		}
		return err
	}
	x, y, _ := c.position()
	c.setPosition(x, y, heading)
	if seen != nil {
		if _, err := obs.wait(seen, run.cfg.OpTimeout); err != nil {
			return fmt.Errorf("partner 未收到朝向變更: %w", err)
		}
	}
	return nil
}

// restockPotions 長測補給：藥水低於 restock_below 時向 shop_npc 商人真實購買，補到 restock_to，
// 每槽一批（restock_batch），負重 >= 45% 即停。回傳 done=true 表示本槽已用於補給或記錄資源問題。
func (run *worldRun) restockPotions(c *worldClient, st *actorState) (op string, done bool, err error) {
	it := run.m.Items
	if it.RestockBelow <= 0 || c.countOf(it.HealPotion) >= int64(it.RestockBelow) || st.restockFailed {
		return "", false, nil
	}
	if c.actor.ShopNpc < 0 || c.actor.ShopNpc >= len(run.m.Npcs) {
		run.warnResource(c, &st.restockWarned, "restock", "藥水低於門檻但 manifest 未提供 shop_npc，無法補給")
		st.restockFailed = true
		return "restock", true, errNoAction
	}
	npc := run.m.Npcs[c.actor.ShopNpc]
	// 伺服器 HandleNpcAction 要求與 NPC 同圖且 X/Y 各 <= 5 格（HandleNpcTalk 沒有此檢查，
	// 所以對話開得起來卻永遠等不到商店清單）。不在範圍內就不送 buy：以合法回家傳送回到補給點。
	px, py, _ := c.position()
	c.stateMu.Lock()
	cm := c.mapID
	c.stateMu.Unlock()
	if cm != npc.MapID || abs32(px-npc.X) > npcActionRange || abs32(py-npc.Y) > npcActionRange {
		st.restock = nil // 過期的 NPC 對話狀態作廢
		if st.needsHomeRecovery || st.homeFailed {
			return "restock", true, errNoAction
		}
		if c.actor.BookmarkHome != 0 && run.m.Items.TeleportScroll != 0 && c.countOf(run.m.Items.TeleportScroll) > 0 {
			st.needsHomeRecovery = true
			run.note(c, "restock", "resync", fmt.Sprintf("藥水低於門檻但距補給商人 (%d,%d) 超過 %d 格，先回家再補給", abs32(px-npc.X), abs32(py-npc.Y), npcActionRange))
			return "restock", true, errNoAction
		}
		run.warnResource(c, &st.restockWarned, "restock", "藥水低於門檻、離補給商人太遠且無法回家")
		return "restock", true, errNoAction
	}
	if st.restock == nil {
		id, rerr := run.resolveNpc(c, npc)
		if rerr != nil {
			run.warnResource(c, &st.restockWarned, "restock", "藥水低於門檻但補給商人不在視野: "+rerr.Error())
			return "restock", true, errNoAction // 下一槽再試（商人可能稍後進入視野）
		}
		st.restock = &shopState{npcObjID: id}
	}
	// 送出前以即時狀態驗證快取的 objectID（同圖／可見／gfx／對物件觀測座標 <= 5 格）：
	// manifest 座標檢查過但快取的是別的商人、或 S_WORLD 後物件表已重建時，不對過期 objID 送 buy 造成假逾時。
	if verr := run.verifyNpcTarget(c, st.restock, npc); verr != nil {
		run.countPreflight(c, "restock", "npc_stale", &run.npcStale, &run.npcStaleWarmup,
			fmt.Sprintf("補給前驗證失敗，重新解析商人：%v", verr))
		st.restock = nil
		id, rerr := run.resolveNpc(c, npc)
		if rerr != nil {
			return "restock", true, errNoAction // 不送封包；下一槽再試
		}
		st.restock = &shopState{npcObjID: id}
		if verr := run.verifyNpcTarget(c, st.restock, npc); verr != nil {
			st.restock = nil
			return "restock", true, errNoAction
		}
	}
	if c.weightPercent() >= weightCleanupPercent {
		run.warnResource(c, &st.restockWarned, "restock", fmt.Sprintf("負重 %d%% 無法補給藥水", c.weightPercent()))
		return "restock", true, errNoAction
	}
	need := int64(it.RestockTo) - c.countOf(it.HealPotion)
	qty := int32(need)
	if qty > it.RestockBatch {
		qty = it.RestockBatch
	}
	if qty <= 0 {
		return "", false, nil
	}
	price := shopPaymentForListPrice(it.ShopBuyPrice, qty, npc.CastleTaxRate)
	if c.countOf(it.Gold) < price {
		run.warnResource(c, &st.restockWarned, "restock", fmt.Sprintf("金幣 %d 不足補給 %d 瓶（需 %d）", c.countOf(it.Gold), qty, price))
		st.restockFailed = true
		return "restock", true, errNoAction
	}
	c.setOp("restock")
	started := time.Now()
	err = run.opShopBuyQty(c, st.restock, npc.CastleTaxRate, qty)
	c.setOp("idle")
	run.finishOp(c, "restock", started, err)
	if errors.Is(err, errTimeout) {
		// 清單沒回來：作廢對話狀態，下一槽重新對話；連續三次逾時後改回家重試而不是原地重送
		st.restock = nil
		st.restockTimeouts++
		if st.restockTimeouts >= 3 && c.actor.BookmarkHome != 0 && run.m.Items.TeleportScroll != 0 {
			st.needsHomeRecovery = true
			st.restockTimeouts = 0
		}
	} else {
		st.restockTimeouts = 0
	}
	if err == nil {
		run.restocks.Add(1)
		run.restockQty.Add(int64(qty))
		run.restockPaid.Add(price)
	} else if errors.Is(err, errSkipped) || strings.Contains(err.Error(), "商店清單沒有") {
		run.warnResource(c, &st.restockWarned, "restock", "補給失敗: "+err.Error())
		st.restockFailed = true
	}
	return "restock", true, err
}

// npcActionRange：伺服器 HandleNpcAction 接受的 X／Y 各自最大距離。
const npcActionRange = 5

func abs32(v int32) int32 {
	if v < 0 {
		return -v
	}
	return v
}

// weightCleanup 負重達門檻時銷毀一筆非保留戰利品；回傳是否執行了銷毀。
func (run *worldRun) weightCleanup(c *worldClient, st *actorState) (string, bool, error) {
	if c.weightPercent() < weightCleanupPercent && c.slotCount() <= st.startSlots+run.m.Items.LootCleanupSlack {
		return "", false, nil
	}
	c.setOp("destroy_loot")
	started := time.Now()
	found, err := run.opDestroyLoot(c, st.reserved, run.startInv[c.actor.Index])
	c.setOp("idle")
	if found {
		run.finishOp(c, "destroy_loot", started, err)
		if err == nil {
			run.destroyed.Add(1)
		}
		return "destroy_loot", true, err
	}
	if c.weightPercent() >= weightCleanupPercent {
		run.warnResource(c, &st.fullWarned, "destroy_loot", fmt.Sprintf("負重 %d%% 但沒有可銷毀的非保留物品", c.weightPercent()))
	}
	return "", false, nil
}

// ---------------------------------------------------------------
// 每 actor／每分鐘統計
// ---------------------------------------------------------------

type actorStat struct {
	Actor     int    `json:"actor"`
	Role      string `json:"role"`
	Hotspot   bool   `json:"hotspot"`
	Attempted int64  `json:"attempted"` // 量測期執行的操作槽位
	Completed int64  `json:"completed"` // 成功
	Failed    int64  `json:"failed"`    // 錯誤／逾時
	Neutral   int64  `json:"neutral"`   // 死亡中斷／目標失效／超重等不計成敗
	Idle      int64  `json:"idle"`      // 無事可做
	ops       map[string]*opMetrics
	minutes   map[int]*actorMinute
}

// actorMinute 每位 actor 每分鐘的槽位結果，證明整場持續活躍而非只有整體平均。
type actorMinute struct {
	Minute    int   `json:"minute"`
	Attempted int64 `json:"attempted"`
	Completed int64 `json:"completed"`
	Failed    int64 `json:"failed"`
}

type actorOpSummary struct {
	Success  int64   `json:"success"`
	Errors   int64   `json:"errors"`
	Timeouts int64   `json:"timeouts"`
	P50      float64 `json:"p50_ms"`
	P95      float64 `json:"p95_ms"`
	P99      float64 `json:"p99_ms"`
	Max      float64 `json:"max_ms"`
}

type actorReport struct {
	actorStat
	Ops     map[string]actorOpSummary `json:"ops"`
	Minutes []actorMinute             `json:"minutes"`
}

type minuteSummary struct {
	Minute   int     `json:"minute"` // 自量測開始的第幾分鐘（0 起）
	Success  int64   `json:"success"`
	Errors   int64   `json:"errors"`
	Timeouts int64   `json:"timeouts"`
	P50      float64 `json:"p50_ms"`
	P95      float64 `json:"p95_ms"`
	P99      float64 `json:"p99_ms"`
}

const (
	perActorSamples  = 256
	perMinuteSamples = 2000
)

type detailStats struct {
	mu      sync.Mutex
	actors  map[int]*actorStat
	minutes map[string]map[int]*opMetrics // op → minute → metrics
}

func newDetailStats() *detailStats {
	return &detailStats{actors: map[int]*actorStat{}, minutes: map[string]map[int]*opMetrics{}}
}

func (d *detailStats) actor(c *worldClient) *actorStat {
	a := d.actors[c.actor.Index]
	if a == nil {
		a = &actorStat{Actor: c.actor.Index, Role: c.actor.Role, Hotspot: c.actor.Hotspot, ops: map[string]*opMetrics{}, minutes: map[int]*actorMinute{}}
		d.actors[c.actor.Index] = a
	}
	return a
}

// recordOp 登記量測期的單筆操作結果到 actor 與分鐘桶。
func (d *detailStats) recordOp(c *worldClient, op string, outcome opOutcome, latency time.Duration, at time.Time, measureStart time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	a := d.actor(c)
	m := a.ops[op]
	if m == nil {
		m = newOpMetrics(perActorSamples, int64(c.actor.Index*31+len(a.ops)))
		a.ops[op] = m
	}
	m.record(outcome, latency, true, at)
	minute := int(at.Sub(measureStart) / time.Minute)
	if minute < 0 {
		minute = 0
	}
	byMinute := d.minutes[op]
	if byMinute == nil {
		byMinute = map[int]*opMetrics{}
		d.minutes[op] = byMinute
	}
	mm := byMinute[minute]
	if mm == nil {
		mm = newOpMetrics(perMinuteSamples, int64(minute*17+len(op)))
		byMinute[minute] = mm
	}
	mm.record(outcome, latency, true, at)
}

func (d *detailStats) recordSlot(c *worldClient, executed bool, err error, at time.Time, measureStart time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	a := d.actor(c)
	minute := int(at.Sub(measureStart) / time.Minute)
	if minute < 0 {
		minute = 0
	}
	am := a.minutes[minute]
	if am == nil {
		am = &actorMinute{Minute: minute}
		a.minutes[minute] = am
	}
	switch {
	case !executed:
		a.Idle++
	case err == nil:
		a.Attempted++
		a.Completed++
		am.Attempted++
		am.Completed++
	case errors.Is(err, errInterrupted), errors.Is(err, errTargetLost), errors.Is(err, errOverweight), errors.Is(err, errRejected):
		a.Attempted++
		a.Neutral++
		am.Attempted++
	default:
		a.Attempted++
		a.Failed++
		am.Attempted++
		am.Failed++
	}
}

// minuteGaps 回傳量測期每個完整 60 秒桶中沒有任何真正 completed 的 (actor, minute) 數量與前幾筆說明。
// 漏掉的分鐘（沒有任何槽位）也算 0；最後未滿 60 秒的桶不納入。
func (d *detailStats) minuteGaps(actors []*worldClient, completeMinutes int) (gaps int, examples []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, c := range actors {
		a := d.actors[c.actor.Index]
		for minute := 0; minute < completeMinutes; minute++ {
			var completed int64
			if a != nil {
				if am := a.minutes[minute]; am != nil {
					completed = am.Completed
				}
			}
			if completed == 0 {
				gaps++
				if len(examples) < 5 {
					examples = append(examples, fmt.Sprintf("%s 第 %d 分鐘", c.label, minute))
				}
			}
		}
	}
	return gaps, examples
}

// completedOf 回傳 actor 在量測期的真實成功次數（供每人活躍判定）。
func (d *detailStats) completedOf(index int) int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	if a := d.actors[index]; a != nil {
		return a.Completed
	}
	return 0
}

func (d *detailStats) actorReports() []actorReport {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]actorReport, 0, len(d.actors))
	for _, a := range d.actors {
		r := actorReport{actorStat: *a, Ops: map[string]actorOpSummary{}}
		for op, m := range a.ops {
			rep := m.report(0)
			r.Ops[op] = actorOpSummary{Success: rep.Success, Errors: rep.Errors, Timeouts: rep.Timeouts, P50: rep.Latency.P50, P95: rep.Latency.P95, P99: rep.Latency.P99, Max: rep.Latency.Max}
		}
		for _, am := range a.minutes {
			r.Minutes = append(r.Minutes, *am)
		}
		sort.Slice(r.Minutes, func(i, j int) bool { return r.Minutes[i].Minute < r.Minutes[j].Minute })
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Actor < out[j].Actor })
	return out
}

func (d *detailStats) minuteReports() map[string][]minuteSummary {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := map[string][]minuteSummary{}
	for op, byMinute := range d.minutes {
		var list []minuteSummary
		for minute, m := range byMinute {
			rep := m.report(time.Minute)
			list = append(list, minuteSummary{Minute: minute, Success: rep.Success, Errors: rep.Errors, Timeouts: rep.Timeouts, P50: rep.Latency.P50, P95: rep.Latency.P95, P99: rep.Latency.P99})
		}
		sort.Slice(list, func(i, j int) bool { return list[i].Minute < list[j].Minute })
		out[op] = list
	}
	return out
}
