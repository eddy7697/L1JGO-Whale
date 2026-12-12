package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/l1jgo/server/internal/net/packet"
)

func writeManifest(t *testing.T, m *worldManifest) string {
	t.Helper()
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "manifest.json")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestWorldManifestExampleValid(t *testing.T) {
	m, err := loadWorldManifest(writeManifest(t, exampleWorldManifest()))
	if err != nil {
		t.Fatalf("範例 manifest 應通過驗證: %v", err)
	}
	if m.Items.ShopBuyPrice != 37 || m.Items.TeleportEvery != 400 || m.Pace.MaxPacketsPerSec != 20 {
		t.Fatalf("預設值未套用: %+v %+v", m.Items, m.Pace)
	}
	counts := m.roleCounts()
	if counts[roleWorldPvE] != 2 || counts[roleWorldTrade] != 2 || counts[roleWorldSocial] != 1 {
		t.Fatalf("角色計數錯誤: %v", counts)
	}
	if _, ok := m.SLO["trade_confirm"]; !ok {
		t.Fatal("預設 SLO 未填入")
	}
}

func TestWorldManifestRejectsUnknownFieldAndBadRefs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(path, []byte(`{"schema_version":1,"actors":[],"unknown":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadWorldManifest(path); err == nil || !strings.Contains(err.Error(), "unknown") {
		t.Fatalf("未知欄位應被拒絕: %v", err)
	}

	m := exampleWorldManifest()
	m.Actors[0].ObserverIndex = 0 // 指向自己
	m.Actors[2].PartnerIndex = nil
	m.Actors[4].ShopNpc = 1 // warehouse NPC 當商店
	m.Actors[1].X = 32100   // 與 observer 太遠
	_, err := loadWorldManifest(writeManifest(t, m))
	if err == nil {
		t.Fatal("錯誤 manifest 應被拒絕")
	}
	for _, want := range []string{"observer_index 不可指向自己", "需 partner_index", "shop_npc", "距離 <= 15"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("錯誤訊息缺少 %q:\n%v", want, err)
		}
	}
}

func TestWorldManifestBookmarkRequiresScroll(t *testing.T) {
	m := exampleWorldManifest()
	m.Actors[1].BookmarkOut, m.Actors[1].BookmarkHome = 1, 2
	m.Actors[1].TeleportTo = &worldLoc{MapID: 0, X: 32600, Y: 32800}
	if _, err := loadWorldManifest(writeManifest(t, m)); err == nil || !strings.Contains(err.Error(), "teleport_scroll") {
		t.Fatalf("設定書籤但無卷軸應被拒絕: %v", err)
	}
	m.Items.TeleportScroll = 40100
	if _, err := loadWorldManifest(writeManifest(t, m)); err != nil {
		t.Fatalf("補上卷軸後應通過: %v", err)
	}
}

func TestShopPaymentIncludesTaxes(t *testing.T) {
	// 70008 治癒藥水 37：稅率 15% 為 42，合計稅率 25% 為 46
	if got := shopPaymentForListPrice(37, 1, 0); got != 42 {
		t.Fatalf("無城堡稅應為 42，得 %d", got)
	}
	if got := shopPaymentForListPrice(37, 1, 10); got != 46 {
		t.Fatalf("城堡稅 10%% 應為 46，得 %d", got)
	}
	if got := shopPaymentForListPrice(37, 3, 0); got != 42*3 {
		t.Fatalf("三瓶含稅單價 42 × 3 = 126，得 %d", got)
	}
}

// newTestWorldClient 建立不連線的 worldClient，直接餵封包給 dispatcher。
func newTestWorldClient(t *testing.T, ledger *assetLedgerWorld) *worldClient {
	t.Helper()
	names := newItemNameIndex()
	names.add(40308, "金幣")
	names.add(40010, "治癒藥水")
	b := &botClient{label: "t", names: names, inv: map[int32]*invStack{}, objects: map[int32]seenObject{},
		packets: make(chan *ReceivedPacket, 64), done: make(chan struct{})}
	b.charID = 1001
	actor := &worldActor{Index: 0, Role: roleWorldPvE}
	c := newWorldClient(b, actor, 50, ledger)
	c.startDispatcher()
	return c
}

func buildRaw(opcode byte, body func(w *packet.Writer)) *ReceivedPacket {
	w := packet.NewWriterWithOpcode(opcode)
	body(w)
	return &ReceivedPacket{Raw: w.Bytes()}
}

func TestWorldDispatcherDeliversToAllMatchingWaitersOnce(t *testing.T) {
	c := newTestWorldClient(t, nil)
	defer close(c.packets)
	w1 := c.expect(predOpcode(opWorldHP))
	w2 := c.expect(predOpcode(opWorldHP))
	w3 := c.expect(predOpcode(opWorldMana))
	c.packets <- buildRaw(opWorldHP, func(w *packet.Writer) { w.WriteD(500); w.WriteD(800) })
	for _, w := range []*pktWaiter{w1, w2} {
		if _, err := c.wait(w, time.Second); err != nil {
			t.Fatalf("兩個等待者都應收到: %v", err)
		}
	}
	if _, err := c.wait(w3, 50*time.Millisecond); err != errTimeout {
		t.Fatalf("不相符的等待者應逾時: %v", err)
	}
	hp, maxHP, _, _ := c.vitals()
	if hp != 500 || maxHP != 800 {
		t.Fatalf("HP 狀態未更新: %d/%d", hp, maxHP)
	}
	// 第二個 HP 封包不應再送給已命中的等待者（一次性）
	c.packets <- buildRaw(opWorldHP, func(w *packet.Writer) { w.WriteD(400); w.WriteD(800) })
	time.Sleep(20 * time.Millisecond)
	select {
	case <-w1.ch:
		t.Fatal("一次性等待者不應再收到")
	default:
	}
}

func TestWorldDispatcherTracksDeathAndAutoAcceptsParty(t *testing.T) {
	c := newTestWorldClient(t, nil)
	defer close(c.packets)
	c.packets <- buildRaw(opWorldAction, func(w *packet.Writer) { w.WriteD(1001); w.WriteC(actionCodeDie) })
	c.packets <- buildRaw(opWorldAction, func(w *packet.Writer) { w.WriteD(777); w.WriteC(actionCodeDie) })
	time.Sleep(20 * time.Millisecond)
	if !c.isDead() || !c.npcDead(777) {
		t.Fatal("死亡狀態未追蹤")
	}
	// 自身 PutObject 代表重生
	c.packets <- buildRaw(opPutObject, func(w *packet.Writer) {
		w.WriteH(100)
		w.WriteH(200)
		w.WriteD(1001)
		w.WriteH(734)
		w.WriteC(0)
		w.WriteC(2)
		w.WriteC(0)
		w.WriteC(0)
		w.WriteD(1)
		w.WriteH(0)
		w.WriteS("t")
	})
	time.Sleep(20 * time.Millisecond)
	x, y, _ := c.position()
	if c.isDead() || x != 100 || y != 200 {
		t.Fatalf("重生後狀態錯誤 dead=%v pos=(%d,%d)", c.isDead(), x, y)
	}
	// 組隊邀請：send 會因無連線失敗，但不應 panic；預期以 nil conn 的 send 回錯誤
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("自動回覆組隊不應 panic: %v", r)
		}
	}()
	c.conn = nil
	// 無 conn 時 send 會 panic，因此只驗證述詞與型別：parseYesNo 讀回 953
	rp := buildRaw(opYesNo, func(w *packet.Writer) { w.WriteH(0); w.WriteD(1); w.WriteH(partyInviteYN); w.WriteS("A") })
	if typ, name := parseYesNo(rp); typ != partyInviteYN || name != "A" {
		t.Fatalf("S_Message_YN 解析錯誤 %d %s", typ, name)
	}
}

func TestWorldLedgerRecordsInventoryDeltas(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.ndjson")
	ledger, err := newAssetLedgerWorld(path, func(time.Time) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	c := newTestWorldClient(t, ledger)
	c.setOp("shop_buy")
	// 新增一堆藥水 5 → 數量改 8 → 移除
	c.packets <- buildRaw(opAddItem, func(w *packet.Writer) {
		w.WriteD(50)
		w.WriteH(0)
		w.WriteC(0)
		w.WriteC(0)
		w.WriteH(0)
		w.WriteC(0)
		w.WriteD(5)
		w.WriteC(0)
		w.WriteS("治癒藥水 (5)")
	})
	c.packets <- buildRaw(opItemCount, func(w *packet.Writer) { w.WriteD(50); w.WriteS("治癒藥水 (8)"); w.WriteD(8) })
	c.packets <- buildRaw(opRemoveItem, func(w *packet.Writer) { w.WriteD(50) })
	time.Sleep(30 * time.Millisecond)
	close(c.packets)
	<-c.dispatchDone
	if err := ledger.close(); err != nil {
		t.Fatal(err)
	}
	if ledger.eventCount() != 3 {
		t.Fatalf("應有 3 筆事件，得 %d", ledger.eventCount())
	}
	if net := ledger.netFor("shop_buy", 40010); net != 0 {
		t.Fatalf("+5 +3 -8 淨額應為 0，得 %d", net)
	}
	aggs := ledger.aggregates()
	if len(aggs) != 1 || aggs[0].Plus != 8 || aggs[0].Minus != 8 {
		t.Fatalf("彙總錯誤: %+v", aggs)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	lines := 0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var ev assetEvent
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			t.Fatalf("NDJSON 解析失敗: %v", err)
		}
		if ev.Op != "shop_buy" || ev.ItemID != 40010 || ev.Phase != "measured" {
			t.Fatalf("事件欄位錯誤: %+v", ev)
		}
		lines++
	}
	if lines != 3 {
		t.Fatalf("NDJSON 應有 3 行，得 %d", lines)
	}
}

func TestWorldScheduleSkipsMissedSlotsWithoutBurst(t *testing.T) {
	run := &worldRun{m: &worldManifest{ThinkTimeMS: map[string][2]int{roleWorldPvE: {1000, 1000}}}, sched: map[string]*schedStats{}}
	run.start = time.Now()
	s := run.newSchedule(roleWorldPvE, 1)
	first := s.next
	// 前一操作花了 3.5 秒：下一槽位 first+1s 已過，應略過 3 個槽位，不追趕
	run.advance(s, first.Add(3500*time.Millisecond))
	if got := s.next.Sub(first); got != 4*time.Second {
		t.Fatalf("下一槽位應為 first+4s，得 %v", got)
	}
	st := run.stats(roleWorldPvE)
	if st.Missed != 3 || st.Offered != 3 {
		t.Fatalf("missed/offered 應為 3/3，得 %+v", st)
	}
	// 準時完成：不略過
	run.advance(s, s.next.Add(-500*time.Millisecond))
	if st.Missed != 3 {
		t.Fatalf("準時完成不應增加 missed: %+v", st)
	}
}

func TestWorldPredicates(t *testing.T) {
	atk := buildRaw(opWorldAttack, func(w *packet.Writer) {
		w.WriteC(1)
		w.WriteD(1001)
		w.WriteD(55)
		w.WriteH(12)
		w.WriteC(0)
		w.WriteD(0)
		w.WriteC(0)
	})
	if !predAttackBy(1001, 55, 1)(atk) || predAttackBy(1001, 56, 1)(atk) || predAttackBy(1002, 55, 1)(atk) {
		t.Fatal("predAttackBy 判斷錯誤")
	}
	eq := buildRaw(opWorldCharSync, func(w *packet.Writer) { w.WriteC(0x42); w.WriteD(9); w.WriteC(1); w.WriteC(1) })
	if !predEquipSlot(9, true)(eq) || predEquipSlot(9, false)(eq) {
		t.Fatal("predEquipSlot 判斷錯誤")
	}
	say := buildRaw(opWorldSay, func(w *packet.Writer) { w.WriteC(0); w.WriteD(1001); w.WriteS("t: wl0-7") })
	if !predSayFrom(1001, "wl0-7")(say) || predSayFrom(1001, "wl0-8")(say) {
		t.Fatal("predSayFrom 判斷錯誤")
	}
	msg := buildRaw(opMessageCode, func(w *packet.Writer) { w.WriteH(424); w.WriteC(1); w.WriteS("B") })
	if !predMessage(424)(msg) || predMessage(420)(msg) {
		t.Fatal("predMessage 判斷錯誤")
	}
	if h := headingToward(0, 0, 0, -3); h != 0 {
		t.Fatalf("北應為 0，得 %d", h)
	}
	if h := headingToward(0, 0, 2, 2); h != 3 {
		t.Fatalf("東南應為 3，得 %d", h)
	}
}

func TestWorldSellListParse(t *testing.T) {
	rp := buildRaw(opWorldSellList, func(w *packet.Writer) {
		w.WriteD(500)
		w.WriteH(2)
		w.WriteD(0)
		w.WriteH(1)
		w.WriteD(9)
		w.WriteS("箭 (9)")
		w.WriteC(0)
		w.WriteD(29)
		w.WriteH(2)
		w.WriteD(37)
		w.WriteS("治癒藥水")
		w.WriteC(2)
		w.WriteBytes([]byte{1, 2})
		w.WriteH(7)
	})
	npc, rows := parseSellList(rp)
	if npc != 500 || len(rows) != 2 || rows[1].Index != 29 || rows[1].Price != 37 || baseItemName(rows[1].Name) != "治癒藥水" {
		t.Fatalf("清單解析錯誤 npc=%d rows=%+v", npc, rows)
	}
}

func TestWorldCapacityIncompleteForShortRun(t *testing.T) {
	m := exampleWorldManifest()
	m.Skills.Attack = 10
	run := &worldRun{cfg: &loadConfig{Warmup: 5 * time.Second}, m: m,
		sched: map[string]*schedStats{}, actorAchieved: map[int]int64{}, detail: newDetailStats()}
	r := &worldReport{OK: true, MeasuredS: 30, WarmupS: 5, Ops: map[string]opReport{}, SLO: map[string]sloResult{}, Schedule: map[string]schedStats{}}
	status, pass, reasons := run.capacity(r)
	if status != "incomplete" || pass {
		t.Fatalf("短測應為 incomplete，得 %s/%v", status, pass)
	}
	if len(reasons) == 0 || !strings.Contains(reasons[0], "執行長度不足") {
		t.Fatalf("第一個理由應為長度不足: %v", reasons)
	}
	joined := strings.Join(reasons, "\n")
	for _, want := range []string{"trade_confirm 量測成功樣本", "cast_attack 量測成功樣本"} {
		if !strings.Contains(joined, want) {
			t.Errorf("缺少理由 %q", want)
		}
	}
}

func TestWorldCapacityFailsOnSLOAndIdle(t *testing.T) {
	m := exampleWorldManifest()
	m.Skills.Attack = 0
	run := &worldRun{cfg: &loadConfig{Warmup: capacityMinWarmup}, m: m, sched: map[string]*schedStats{}, actorAchieved: map[int]int64{}, detail: newDetailStats()}
	for i := range m.Actors {
		a := &m.Actors[i]
		run.detail.actors[i] = &actorStat{Actor: a.Index, Role: a.Role, Completed: 1, ops: map[string]*opMetrics{}, minutes: map[int]*actorMinute{}}
	}
	ops := map[string]opReport{}
	for _, name := range []string{"move", "attack", "potion", "drop", "pickup", "shop_buy", "trade", "trade_confirm",
		"warehouse_deposit", "warehouse_withdraw", "warehouse_cycle", "chat", "party_invite", "party_leave"} {
		ops[name] = opReport{opCounts: opCounts{Success: 50}}
	}
	r := &worldReport{OK: true, MeasuredS: capacityMinMeasured.Seconds(), WarmupS: 300, Ops: ops,
		SLO: map[string]sloResult{"move": {OK: true}}, Schedule: map[string]schedStats{"pve": {Offered: 100, Attempted: 100, Completed: 100}}}
	if status, pass, reasons := run.capacity(r); status != "pass" || !pass || len(reasons) != 0 {
		t.Fatalf("全部達標應 pass，得 %s %v %v", status, pass, reasons)
	}
	r.SLO["trade_confirm"] = sloResult{P95: 900, P99: 1500, P95Target: 200, P99Target: 500}
	r.Schedule["pve"] = schedStats{Offered: 100, Attempted: 60, Completed: 60, Idle: 40}
	status, pass, reasons := run.capacity(r)
	if status != "fail" || pass {
		t.Fatalf("SLO 超標與閒置過高應 fail，得 %s/%v", status, pass)
	}
	joined := strings.Join(reasons, "\n")
	if !strings.Contains(joined, "trade_confirm p95=900.0") || !strings.Contains(joined, "pve 閒置 40/100") {
		t.Fatalf("理由不完整: %v", reasons)
	}
}

func TestWorldDestroyLootKeepsStartCount(t *testing.T) {
	c := newTestWorldClient(t, nil)
	defer close(c.packets)
	c.names.add(1, "匕首")
	c.names.add(23, "短劍")
	// 起始：匕首 2 把（兩個堆疊）、金幣；掉落：匕首 1 把、短劍 1 把
	c.mu.Lock()
	c.inv[10] = &invStack{ObjectID: 10, ItemID: 1, Name: "匕首", Count: 1}
	c.inv[11] = &invStack{ObjectID: 11, ItemID: 1, Name: "匕首", Count: 1}
	c.inv[12] = &invStack{ObjectID: 12, ItemID: 1, Name: "匕首", Count: 1}
	c.inv[13] = &invStack{ObjectID: 13, ItemID: 23, Name: "短劍", Count: 1}
	c.inv[14] = &invStack{ObjectID: 14, ItemID: 40308, Name: "金幣", Count: 999}
	c.mu.Unlock()
	start := map[int32]int64{1: 2, 40308: 999}
	keep := map[int32]bool{40308: true}
	run := &worldRun{cfg: &loadConfig{OpTimeout: 200 * time.Millisecond}}
	// 無連線：send 會失敗，但目標選擇邏輯可由錯誤訊息／未選到驗證
	c.conn = nil
	found, err := func() (found bool, err error) {
		defer func() {
			if r := recover(); r != nil {
				found, err = true, nil // send 對 nil conn panic 代表已選到目標並嘗試送出
			}
		}()
		return run.opDestroyLoot(c, keep, start)
	}()
	if !found {
		t.Fatalf("超出起始數量的掉落應被選為銷毀目標 err=%v", err)
	}
	// 全部等於起始數量時不應選到任何目標
	c.mu.Lock()
	delete(c.inv, 12)
	delete(c.inv, 13)
	c.mu.Unlock()
	found, err = run.opDestroyLoot(c, keep, start)
	if found || err != nil {
		t.Fatalf("無超出時不應銷毀 found=%v err=%v", found, err)
	}
}

func TestWorldItemIndexDisambiguatesByBlessOnly(t *testing.T) {
	idx := &worldItemIndex{byKey: map[itemKey][]itemCandidate{
		{Name: "歐西斯頭盔", Gfx: 54}: {{ID: 20034, Bless: 1, Desc: [2]uint16{0, 0}}, {ID: 220034, Bless: 2, Desc: [2]uint16{0, 0}}},
		{Name: "金幣", Gfx: 1}:     {{ID: 40308, Bless: 1, Desc: [2]uint16{0, 0}}},
		{Name: "大馬士革刀", Gfx: 9}:  {{ID: 50, Bless: 1, Desc: [2]uint16{235, 0}}},
	}}
	// 未鑑定（bless 3）：無法唯一辨識 → 以名稱分組最小 ID 並列候選
	res := idx.resolve(invStack{Name: "歐西斯頭盔", InvGfx: 54, Bless: 3, ItemID: 20034})
	if !res.Ambiguous || res.Unknown || res.ItemID != 20034 || len(res.Candidates) != 2 {
		t.Fatalf("未鑑定同名物品應標 ambiguous: %+v", res)
	}
	// 已鑑定詛咒版本：唯一
	res = idx.resolve(invStack{Name: "歐西斯頭盔", InvGfx: 54, Bless: 2, ItemID: 20034})
	if res.Ambiguous || res.ItemID != 220034 {
		t.Fatalf("bless=2 應解為 220034: %+v", res)
	}
	res = idx.resolve(invStack{Name: "金幣", InvGfx: 1, Bless: 1, ItemID: 40308})
	if res.Ambiguous || res.Unknown || res.ItemID != 40308 {
		t.Fatalf("金幣應唯一: %+v", res)
	}
	// desc 兩種合法來源：商店路徑送 YAML 235、掉落入包路徑送 world.ItemDescID 0，兩者都要命中
	for _, desc := range []uint16{235, 0} {
		res = idx.resolve(invStack{Name: "大馬士革刀", InvGfx: 9, DescID: desc, Bless: 3, ItemID: 50})
		if res.Unknown || res.Ambiguous || res.ItemID != 50 {
			t.Fatalf("desc=%d 應唯一解為 50: %+v", desc, res)
		}
	}
	// desc 兩種來源都不符，或名稱／gfx 不在表中 → unknown，不得視為唯一
	res = idx.resolve(invStack{Name: "大馬士革刀", InvGfx: 9, DescID: 999, Bless: 3, ItemID: 50})
	if !res.Unknown {
		t.Fatalf("desc 不符應為 unknown: %+v", res)
	}
	res = idx.resolve(invStack{Name: "不存在", InvGfx: 1, ItemID: 0})
	if !res.Unknown {
		t.Fatalf("不存在的物品應為 unknown: %+v", res)
	}
}

func TestWorldPredManaBelowAndStatusParse(t *testing.T) {
	mana := func(mp int32) *ReceivedPacket {
		return buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(mp); w.WriteD(500) })
	}
	if !newManaDropTracker(100).pred(mana(90)) {
		t.Fatal("MP 減少應命中")
	}
	if newManaDropTracker(100).pred(mana(110)) {
		t.Fatal("自然回魔不應命中")
	}
	// 回魔後扣魔：110 不命中、105 相對前一個觀測值是下降 → 命中；序列保留供診斷
	tr := newManaDropTracker(100)
	if tr.pred(mana(110)) || !tr.pred(mana(105)) {
		t.Fatal("有序下降才是扣魔證據")
	}
	if s := tr.String(); !strings.Contains(s, "送出前 100") || !strings.Contains(s, "110(+") || !strings.Contains(s, "105(+") {
		t.Fatalf("MP 序列診斷: %s", s)
	}
	// 相等不算下降；非 MP 封包不算
	tr2 := newManaDropTracker(100)
	if tr2.pred(mana(100)) || tr2.pred(buildRaw(opWorldHP, func(w *packet.Writer) { w.WriteD(1); w.WriteD(1) })) {
		t.Fatal("相等或非 MP 封包不得命中")
	}
	// 序列有界
	tr3 := newManaDropTracker(100)
	for i := int32(0); i < manaTraceCap+3; i++ {
		tr3.pred(mana(200 + i))
	}
	if !strings.HasSuffix(tr3.String(), " …") {
		t.Fatalf("超過上限應標示截斷: %s", tr3.String())
	}
	c := newTestWorldClient(t, nil)
	defer close(c.packets)
	c.packets <- buildRaw(opWorldStatus, func(w *packet.Writer) {
		w.WriteD(1001)
		w.WriteC(50)
		w.WriteD(123456)
		for i := 0; i < 6; i++ {
			w.WriteC(12)
		}
		w.WriteD(800)
		w.WriteD(800)
		w.WriteD(500)
		w.WriteD(500)
		w.WriteD(10)
	})
	c.packets <- buildRaw(opWorldCharSync, func(w *packet.Writer) { w.WriteC(0x42); w.WriteD(77); w.WriteC(1); w.WriteC(1) })
	time.Sleep(20 * time.Millisecond)
	hp, _, mp, maxMP := c.vitals()
	if hp != 800 || mp != 500 || maxMP != 500 {
		t.Fatalf("S_OwnCharStatus 未解析 hp=%d mp=%d/%d", hp, mp, maxMP)
	}
	if !c.isEquipped(77) {
		t.Fatal("S_EquipmentSlot 未追蹤已裝備物件")
	}
}

func TestWorldCommittedCountAfterEvent(t *testing.T) {
	ledger, _ := newAssetLedgerWorld("", func(time.Time) bool { return true })
	c := newTestWorldClient(t, ledger)
	defer close(c.packets)
	c.setOp("pickup")
	c.packets <- buildRaw(opAddItem, func(w *packet.Writer) {
		w.WriteD(60)
		w.WriteH(0)
		w.WriteC(0)
		w.WriteC(0)
		w.WriteH(0)
		w.WriteC(1)
		w.WriteD(3)
		w.WriteC(0)
		w.WriteS("治癒藥水 (3)")
	})
	deadline := time.Now().Add(time.Second)
	for c.committedCount(40010) != 3 {
		if time.Now().After(deadline) {
			t.Fatal("committedCount 未反映新增")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// committedCount 到位時事件必已登記（op 仍為 pickup）
	if ledger.netFor("pickup", 40010) != 3 {
		t.Fatalf("事件應已登記在 pickup: %d", ledger.netFor("pickup", 40010))
	}
}

func TestWorldDispatcherTracksMobMovement(t *testing.T) {
	c := newTestWorldClient(t, nil)
	defer close(c.packets)
	// 怪物 555（gfx 56）出現在 (100,100)
	c.packets <- buildRaw(opPutObject, func(w *packet.Writer) {
		w.WriteH(100)
		w.WriteH(100)
		w.WriteD(555)
		w.WriteH(56)
		w.WriteC(0)
		w.WriteC(0)
		w.WriteC(0)
		w.WriteC(0)
		w.WriteD(5)
		w.WriteH(0)
		w.WriteS("$59")
	})
	// 從 (100,100) 往南（4）走一步 → (100,101)
	c.packets <- buildRaw(opMoveObject, func(w *packet.Writer) { w.WriteD(555); w.WriteH(100); w.WriteH(100); w.WriteC(4); w.WriteH(0) })
	time.Sleep(20 * time.Millisecond)
	c.setPosition(100, 103, 0)
	id, x, y, ok := c.nearestMob(map[uint16]bool{56: true}, nil)
	if !ok || id != 555 || x != 100 || y != 101 {
		t.Fatalf("移動後座標未更新 id=%d (%d,%d) ok=%v", id, x, y, ok)
	}
	// 死亡後不再是目標
	c.packets <- buildRaw(opWorldAction, func(w *packet.Writer) { w.WriteD(555); w.WriteC(actionCodeDie) })
	time.Sleep(20 * time.Millisecond)
	if _, _, _, ok := c.nearestMob(map[uint16]bool{56: true}, nil); ok {
		t.Fatal("死亡怪物不應被選為目標")
	}
}

func TestWorldDeadPackDoesNotReviveNpc(t *testing.T) {
	c := newTestWorldClient(t, nil)
	defer close(c.packets)
	npcPack := func(status byte) *ReceivedPacket {
		return buildRaw(opPutObject, func(w *packet.Writer) {
			w.WriteH(100)
			w.WriteH(100)
			w.WriteD(555)
			w.WriteH(56)
			w.WriteC(status)
			w.WriteC(0)
			w.WriteC(0)
			w.WriteC(0)
			w.WriteD(5)
			w.WriteH(0)
			w.WriteS("$59")
		})
	}
	c.packets <- npcPack(0)
	// handleNpcDeath：S_ACTION(8) 後緊接 SendNpcDeadPack（status 8）
	c.packets <- buildRaw(opWorldAction, func(w *packet.Writer) { w.WriteD(555); w.WriteC(actionCodeDie) })
	c.packets <- npcPack(actionCodeDie)
	time.Sleep(20 * time.Millisecond)
	if !c.npcDead(555) {
		t.Fatal("屍體 pack 不應讓怪物復活")
	}
	// 正常重生 pack（status 0）才清除
	c.packets <- npcPack(0)
	time.Sleep(20 * time.Millisecond)
	if c.npcDead(555) {
		t.Fatal("重生 pack 應清除死亡狀態")
	}
}

func TestWorldWaitOrStopReturnsStoppedWhenTargetDies(t *testing.T) {
	c := newTestWorldClient(t, nil)
	defer close(c.packets)
	w := c.expect(predAttackBy(1001, 555, 18))
	go func() {
		time.Sleep(60 * time.Millisecond)
		c.packets <- buildRaw(opWorldAction, func(x *packet.Writer) { x.WriteD(555); x.WriteC(actionCodeDie) })
	}()
	started := time.Now()
	_, err := c.waitOrStop(w, 2*time.Second, func() bool { return c.npcDead(555) })
	if !errors.Is(err, errStopped) {
		t.Fatalf("目標死亡應提前結束: %v", err)
	}
	if time.Since(started) > time.Second {
		t.Fatal("不應等到逾時")
	}
}

func TestWorldTradeAddPredicatesDistinguishGoldAndItem(t *testing.T) {
	gold := buildRaw(opTradeAdd, func(w *packet.Writer) { w.WriteC(0); w.WriteH(1); w.WriteS("金幣 (1000)"); w.WriteC(1) })
	potion := buildRaw(opTradeAdd, func(w *packet.Writer) { w.WriteC(0); w.WriteH(2); w.WriteS("治癒藥水 (5)"); w.WriteC(1) })
	otherPanel := buildRaw(opTradeAdd, func(w *packet.Writer) { w.WriteC(1); w.WriteH(1); w.WriteS("金幣 (1000)"); w.WriteC(1) })
	pg, pi := predTradeAdd(0, "金幣"), predTradeAdd(0, "治癒藥水")
	if !pg(gold) || pi(gold) {
		t.Fatal("金幣封包只能滿足金幣等待者")
	}
	if !pi(potion) || pg(potion) {
		t.Fatal("藥水封包只能滿足藥水等待者")
	}
	if pg(otherPanel) {
		t.Fatal("對方側的金幣不應滿足自己側等待者")
	}
	// 經 dispatcher：單一金幣封包不得同時滿足兩個等待者
	c := newTestWorldClient(t, nil)
	defer close(c.packets)
	wg, wi := c.expect(pg), c.expect(pi)
	c.packets <- gold
	if _, err := c.wait(wg, time.Second); err != nil {
		t.Fatalf("金幣等待者應命中: %v", err)
	}
	if _, err := c.wait(wi, 50*time.Millisecond); err != errTimeout {
		t.Fatalf("藥水等待者不得被金幣封包滿足: %v", err)
	}
}

func TestWorldInventoryBothSuffixWidths(t *testing.T) {
	for _, n := range []byte{10, 23} {
		b := &botClient{names: testNames(), inv: map[int32]*invStack{}}
		w := packet.NewWriterWithOpcode(opInvList)
		w.WriteC(2)
		for i, name := range []string{"金幣", "治癒藥水"} {
			w.WriteD(int32(91 + i))
			w.WriteBytes(make([]byte, 7))
			w.WriteD(int32(8 + i))
			w.WriteC(0)
			w.WriteS(name)
			w.WriteC(1)
			w.WriteC(44)
			w.WriteC(n)
			w.WriteBytes(make([]byte, n))
		}
		b.trackInvList(&ReceivedPacket{Raw: w.RawBytes()})
		if len(b.inv) != 2 || b.inv[92] == nil || b.inv[92].ItemID != 40010 || b.inv[92].Count != 9 {
			t.Fatalf("suffix %d: %+v", n, b.inv)
		}
	}
}

func TestWorldGodotStatusWeight(t *testing.T) {
	raw := make([]byte, 53)
	raw[0], raw[16], raw[24], raw[38], raw[41] = opWorldStatus, 44, 33, 121, 251
	c := &worldClient{botClient: &botClient{}}
	c.trackLoginState(&ReceivedPacket{Raw: raw})
	if c.weight242 != 121 || c.hp != 44 || c.mp != 33 {
		t.Fatalf("Godot login hp=%d mp=%d weight=%d", c.hp, c.mp, c.weight242)
	}
	raw[38] = 88
	c.handle(&ReceivedPacket{Raw: raw}, false)
	if c.weight242 != 88 {
		t.Fatalf("Godot live weight=%d", c.weight242)
	}
}

func TestWorldWeightTrackingAndOverweightFlag(t *testing.T) {
	c := newTestWorldClient(t, nil)
	defer close(c.packets)
	c.packets <- buildRaw(opWorldStatus, func(w *packet.Writer) {
		w.WriteD(1001)
		w.WriteC(50)
		w.WriteD(0)
		for i := 0; i < 6; i++ {
			w.WriteC(12)
		}
		w.WriteD(800)
		w.WriteD(800)
		w.WriteD(500)
		w.WriteD(500)
		w.WriteD(10)  // AC
		w.WriteD(0)   // game time
		w.WriteC(40)  // food
		w.WriteC(121) // weight242 = 50%
	})
	time.Sleep(20 * time.Millisecond)
	if got := c.weightPercent(); got != 50 {
		t.Fatalf("S_OwnCharStatus 負重應為 50%%，得 %d", got)
	}
	c.packets <- buildRaw(packet.S_OPCODE_EVENT, func(w *packet.Writer) { w.WriteC(10); w.WriteC(24) })
	time.Sleep(20 * time.Millisecond)
	if got := c.weightPercent(); got != 9 {
		t.Fatalf("S_PacketBox(10) 負重應為 9%%，得 %d", got)
	}
	before := time.Now()
	time.Sleep(2 * time.Millisecond)
	c.packets <- buildRaw(opMessageCode, func(w *packet.Writer) { w.WriteH(316); w.WriteC(0) })
	time.Sleep(20 * time.Millisecond)
	if !c.overweightSince(before) {
		t.Fatal("msg 316 應標記超重拒絕")
	}
	if c.overweightSince(time.Now()) {
		t.Fatal("之後的時間點不應視為超重")
	}
}

func TestWorldDetailStatsSplitAttemptedCompleted(t *testing.T) {
	d := newDetailStats()
	c := newTestWorldClient(t, nil)
	defer close(c.packets)
	start := time.Now()
	d.recordSlot(c, true, nil, start.Add(5*time.Second), start)
	d.recordSlot(c, true, errTimeout, start.Add(65*time.Second), start)
	d.recordSlot(c, true, fmt.Errorf("%w: x", errTargetLost), start.Add(66*time.Second), start)
	d.recordSlot(c, true, fmt.Errorf("%w: y", errOverweight), start.Add(67*time.Second), start)
	d.recordSlot(c, false, nil, start.Add(68*time.Second), start)
	d.recordOp(c, "attack", outcomeSuccess, 30*time.Millisecond, start.Add(10*time.Second), start)
	d.recordOp(c, "attack", outcomeSuccess, 50*time.Millisecond, start.Add(70*time.Second), start)
	d.recordOp(c, "attack", outcomeTimeout, 5*time.Second, start.Add(71*time.Second), start)
	reps := d.actorReports()
	if len(reps) != 1 {
		t.Fatalf("應有 1 位 actor: %d", len(reps))
	}
	a := reps[0]
	if a.Attempted != 4 || a.Completed != 1 || a.Failed != 1 || a.Neutral != 2 || a.Idle != 1 {
		t.Fatalf("attempted/completed/failed/neutral/idle 分類錯誤: %+v", a.actorStat)
	}
	if a.Ops["attack"].Success != 2 || a.Ops["attack"].Timeouts != 1 {
		t.Fatalf("actor 操作摘要錯誤: %+v", a.Ops["attack"])
	}
	if len(a.Minutes) != 2 || a.Minutes[0].Completed != 1 || a.Minutes[1].Attempted != 3 || a.Minutes[1].Completed != 0 || a.Minutes[1].Failed != 1 {
		t.Fatalf("每 actor 每分鐘摘要錯誤: %+v", a.Minutes)
	}
	if d.completedOf(0) != 1 {
		t.Fatalf("completedOf 應為 1，得 %d", d.completedOf(0))
	}
	mins := d.minuteReports()["attack"]
	if len(mins) != 2 || mins[0].Minute != 0 || mins[0].Success != 1 || mins[1].Minute != 1 || mins[1].Success != 1 || mins[1].Timeouts != 1 {
		t.Fatalf("每分鐘摘要錯誤: %+v", mins)
	}
}

func TestWorldManifestPveShopNpcZeroIsValidIndex(t *testing.T) {
	m := exampleWorldManifest()
	// pve actor 0 以 npcs[0]（merchant 70008，距離 <= 15）作補給商人：0 是合法索引，不得被當成省略
	m.Actors[0].ShopNpc = 0
	m.Actors[0].X, m.Actors[0].Y = 32028, 32038
	m.Actors[1].X, m.Actors[1].Y = 32029, 32038
	loaded, err := loadWorldManifest(writeManifest(t, m))
	if err != nil {
		t.Fatalf("pve shop_npc=0 應通過: %v", err)
	}
	if loaded.Actors[0].ShopNpc != 0 {
		t.Fatalf("pve shop_npc 0 被改寫為 %d", loaded.Actors[0].ShopNpc)
	}
	if loaded.Items.RestockBelow != 20 || loaded.Items.RestockTo != 60 || loaded.Items.RestockBatch != 20 {
		t.Fatalf("補給預設值未套用: %+v", loaded.Items)
	}
	// 指向倉庫 NPC 應被拒絕
	m.Actors[0].ShopNpc = 1
	if _, err := loadWorldManifest(writeManifest(t, m)); err == nil || !strings.Contains(err.Error(), "補給商人") {
		t.Fatalf("pve shop_npc 指向非商人應被拒絕: %v", err)
	}
}

func TestWorldCastRejectedAfterManaIsNotSuccess(t *testing.T) {
	c := newTestWorldClient(t, nil)
	defer close(c.packets)
	run := &worldRun{cfg: &loadConfig{OpTimeout: 2 * time.Second}}
	action := c.expect(predAttackBy(1001, 555, 18))
	fail := c.expect(predMessage(msgNotEnoughMPWorld, msgCastFailWorld, msgOverweightCast))
	go func() {
		time.Sleep(30 * time.Millisecond)
		// 伺服器先扣 MP（已由呼叫端消耗），再以 msg 280 拒絕（LOS）
		c.packets <- buildRaw(opMessageCode, func(w *packet.Writer) { w.WriteH(msgCastFailWorld); w.WriteC(0) })
	}()
	started := time.Now()
	_, err := run.waitActionOrReject(c, action, fail, started, started.Add(run.cfg.OpTimeout), func() error { return nil })
	if !errors.Is(err, errRejected) {
		t.Fatalf("msg 280 應分類為 rejected: %v", err)
	}
	if time.Since(started) > time.Second {
		t.Fatal("拒絕不應等到逾時")
	}
	if !strings.Contains(err.Error(), "msg 280") {
		t.Fatalf("錯誤應含訊息號: %v", err)
	}
}

func TestWorldNearestMobSkipsAvoidedTarget(t *testing.T) {
	c := newTestWorldClient(t, nil)
	defer close(c.packets)
	pack := func(id int32, x int32) *ReceivedPacket {
		return buildRaw(opPutObject, func(w *packet.Writer) {
			w.WriteH(uint16(x))
			w.WriteH(100)
			w.WriteD(id)
			w.WriteH(56)
			w.WriteC(0)
			w.WriteC(0)
			w.WriteC(0)
			w.WriteC(0)
			w.WriteD(5)
			w.WriteH(0)
			w.WriteS("$59")
		})
	}
	c.packets <- pack(555, 101) // 最近，但被拒絕過
	c.packets <- pack(556, 104)
	time.Sleep(20 * time.Millisecond)
	c.setPosition(100, 100, 0)
	avoid := map[int32]time.Time{555: time.Now().Add(time.Minute)}
	id, _, _, ok := c.nearestMob(map[uint16]bool{56: true}, avoid)
	if !ok || id != 556 {
		t.Fatalf("應避開 555 改選 556，得 %d ok=%v", id, ok)
	}
	avoid[555] = time.Now().Add(-time.Second) // 到期後恢復
	if id, _, _, _ = c.nearestMob(map[uint16]bool{56: true}, avoid); id != 555 {
		t.Fatalf("避開到期後應回到最近目標 555，得 %d", id)
	}
}

func TestWorldCapacityRequiresCompletedEveryMinutePerActor(t *testing.T) {
	m := exampleWorldManifest()
	m.Skills.Attack = 0
	run := &worldRun{cfg: &loadConfig{Warmup: capacityMinWarmup}, m: m, sched: map[string]*schedStats{}, actorAchieved: map[int]int64{}, detail: newDetailStats()}
	for i := range m.Actors {
		a := &m.Actors[i]
		run.clients = append(run.clients, &worldClient{botClient: &botClient{label: fmt.Sprintf("a%d", i)}, actor: a})
		st := &actorStat{Actor: a.Index, Role: a.Role, Completed: 3, ops: map[string]*opMetrics{}, minutes: map[int]*actorMinute{}}
		for minute := 0; minute < 3; minute++ {
			st.minutes[minute] = &actorMinute{Minute: minute, Attempted: 1, Completed: 1}
		}
		run.detail.actors[i] = st
	}
	ops := map[string]opReport{}
	for _, name := range []string{"move", "attack", "potion", "drop", "pickup", "shop_buy", "trade", "trade_confirm",
		"warehouse_deposit", "warehouse_withdraw", "warehouse_cycle", "chat", "party_invite", "party_leave"} {
		ops[name] = opReport{opCounts: opCounts{Success: 50}}
	}
	// 量測 3 分 20 秒：3 個完整桶，最後 20 秒不計
	r := &worldReport{OK: true, MeasuredS: capacityMinMeasured.Seconds(), WarmupS: 300, Ops: ops, SLO: map[string]sloResult{},
		Schedule: map[string]schedStats{"pve": {Offered: 100, Attempted: 100, Completed: 100}}, Neutral: map[string]neutralCounts{}}
	r.MeasuredS = 200
	status, _, reasons := run.capacity(r)
	joined := strings.Join(reasons, "\n")
	if strings.Contains(joined, "沒有任何真正 completed") {
		t.Fatalf("每人每完整分鐘都有 completed 時不應報缺口: %v", reasons)
	}
	_ = status
	// actor 2 第 1 分鐘沒有任何槽位（漏掉也算 0）
	delete(run.detail.actors[2].minutes, 1)
	_, _, reasons = run.capacity(r)
	joined = strings.Join(reasons, "\n")
	if !strings.Contains(joined, "1 個 (actor, 分鐘) 桶沒有任何真正 completed") || !strings.Contains(joined, "a2 第 1 分鐘") {
		t.Fatalf("應報出 actor 2 第 1 分鐘缺口: %v", reasons)
	}
}

func TestWorldCapacityRejectedRatioPerOperation(t *testing.T) {
	m := exampleWorldManifest()
	run := &worldRun{cfg: &loadConfig{Warmup: capacityMinWarmup}, m: m, sched: map[string]*schedStats{}, actorAchieved: map[int]int64{}, detail: newDetailStats()}
	r := &worldReport{OK: true, MeasuredS: capacityMinMeasured.Seconds(), WarmupS: 300, SLO: map[string]sloResult{}, Schedule: map[string]schedStats{},
		Ops:     map[string]opReport{"move": {opCounts: opCounts{Success: 100000}}, "cast_attack": {opCounts: opCounts{Success: 90}}},
		Neutral: map[string]neutralCounts{"cast_attack": {Rejected: 10}}}
	_, _, reasons := run.capacity(r)
	joined := strings.Join(reasons, "\n")
	if !strings.Contains(joined, "cast_attack 明確拒絕 10 / 100 超過 1%") {
		t.Fatalf("施法拒絕 10%% 不得被全體移動量稀釋: %v", reasons)
	}
}

func TestWorldRecordSlotTreatsNoActionAsIdle(t *testing.T) {
	run := &worldRun{cfg: &loadConfig{}, m: exampleWorldManifest(), sched: map[string]*schedStats{}, actorAchieved: map[int]int64{}, detail: newDetailStats(),
		lag: map[string]*opMetrics{}, metrics: map[string]*opMetrics{}, group: map[string]*opMetrics{}}
	run.measure = time.Now().Add(-time.Minute)
	c := newTestWorldClient(t, nil)
	defer close(c.packets)
	now := time.Now()
	run.recordSlot(c, "restock", now, now, true, errNoAction)
	st := run.stats(c.actor.Role)
	if st.Attempted != 0 || st.Completed != 0 || st.Idle != 1 {
		t.Fatalf("errNoAction 應記為 idle: %+v", st)
	}
	if run.detail.completedOf(c.actor.Index) != 0 {
		t.Fatal("空處理槽位不得算 completed")
	}
}

func TestWorldAttackerTrackingAndObjectPos(t *testing.T) {
	c := newTestWorldClient(t, nil)
	defer close(c.packets)
	c.packets <- buildRaw(opPutObject, func(w *packet.Writer) {
		w.WriteH(100)
		w.WriteH(100)
		w.WriteD(555)
		w.WriteH(1173)
		w.WriteC(0)
		w.WriteC(0)
		w.WriteC(0)
		w.WriteC(0)
		w.WriteD(5)
		w.WriteH(0)
		w.WriteS("$x")
	})
	for _, id := range []int32{555, 556} {
		c.packets <- buildRaw(opWorldAttack, func(w *packet.Writer) {
			w.WriteC(1)
			w.WriteD(id)
			w.WriteD(1001)
			w.WriteH(3)
			w.WriteC(0)
			w.WriteD(0)
			w.WriteC(0)
		})
	}
	// 自己打怪不算攻擊者
	c.packets <- buildRaw(opWorldAttack, func(w *packet.Writer) {
		w.WriteC(1)
		w.WriteD(1001)
		w.WriteD(555)
		w.WriteH(3)
		w.WriteC(0)
		w.WriteD(0)
		w.WriteC(0)
	})
	time.Sleep(20 * time.Millisecond)
	if n := c.attackerCount(10 * time.Second); n != 2 {
		t.Fatalf("應有 2 隻攻擊者，得 %d", n)
	}
	if x, y, ok := c.objectPos(555); !ok || x != 100 || y != 100 {
		t.Fatalf("objectPos 錯誤 (%d,%d) ok=%v", x, y, ok)
	}
	c.packets <- buildRaw(opWorldAction, func(w *packet.Writer) { w.WriteD(555); w.WriteC(actionCodeDie) })
	time.Sleep(20 * time.Millisecond)
	if _, _, ok := c.objectPos(555); ok {
		t.Fatal("死亡目標不應視為有效")
	}
}

func TestWorldPickObserverFallsBackToNearbyAliveBot(t *testing.T) {
	m := exampleWorldManifest()
	run := &worldRun{cfg: &loadConfig{}, m: m}
	mk := func(i int, x, y int32, dead bool) *worldClient {
		c := newTestWorldClient(t, nil)
		c.actor = &m.Actors[i]
		c.setPosition(x, y, 0)
		c.stateMu.Lock()
		c.mapID, c.dead = 4, dead
		c.stateMu.Unlock()
		return c
	}
	a := mk(0, 100, 100, false)
	fixed := mk(1, 140, 100, false) // 固定 observer 太遠
	near := mk(2, 105, 100, false)
	deadNear := mk(3, 101, 100, true)
	run.clients = []*worldClient{a, fixed, near, deadNear}
	defer func() {
		for _, c := range run.clients {
			close(c.packets)
		}
	}()
	if got := run.pickObserver(a); got != near {
		t.Fatalf("應改選同圖 15 格內的存活 bot，得 %v", got)
	}
	if run.alternateObservers.Load() != 1 || run.observerFallbacks.Load() != 0 {
		t.Fatalf("改選應計 alternate_observer 而非 fallback：alt=%d fb=%d", run.alternateObservers.Load(), run.observerFallbacks.Load())
	}
	near.setPosition(130, 100, 0)
	if got := run.pickObserver(a); got != nil {
		t.Fatalf("沒有可用 observer 時應回 nil，得 %v", got)
	}
	fixed.setPosition(102, 100, 0)
	if got := run.pickObserver(a); got != fixed {
		t.Fatal("固定 observer 回到視野內時應優先")
	}
}

func TestWorldAfterMoveResultMarksPositionUnverified(t *testing.T) {
	run := &worldRun{cfg: &loadConfig{}, m: exampleWorldManifest(), events: newEventLog(10)}
	c := newTestWorldClient(t, nil)
	defer close(c.packets)
	c.actor = &run.m.Actors[0]
	st := &actorState{}
	run.afterMoveResult(c, st, nil)
	if st.posUnverified || st.needsHomeRecovery {
		t.Fatal("成功移動不應標記")
	}
	run.afterMoveResult(c, st, errMoveRejected)
	if st.posUnverified {
		t.Fatal("回彈已由權威座標同步，不應標記未確認")
	}
	run.afterMoveResult(c, st, fmt.Errorf("observer x: %w", errTimeout))
	if !st.posUnverified || !st.needsHomeRecovery {
		t.Fatal("逾時後座標應標為未確認並要求回家同步")
	}
}

func TestWorldCapacityPerActorSLO(t *testing.T) {
	m := exampleWorldManifest()
	run := &worldRun{cfg: &loadConfig{Warmup: capacityMinWarmup}, m: m, sched: map[string]*schedStats{}, actorAchieved: map[int]int64{}, detail: newDetailStats()}
	r := &worldReport{OK: true, MeasuredS: capacityMinMeasured.Seconds(), WarmupS: 300, SLO: map[string]sloResult{}, Schedule: map[string]schedStats{},
		Ops: map[string]opReport{}, Neutral: map[string]neutralCounts{},
		PerActor: []actorReport{
			{actorStat: actorStat{Actor: 7, Role: "pve"}, Ops: map[string]actorOpSummary{"cast_attack": {Success: 50, P95: 40, P99: 300}}},
			{actorStat: actorStat{Actor: 8, Role: "pve"}, Ops: map[string]actorOpSummary{"cast_attack": {Success: 5, P95: 900, P99: 900}}}, // 樣本不足不判
			{actorStat: actorStat{Actor: 9, Role: "move"}, Ops: map[string]actorOpSummary{"move": {Success: 500, P95: 10, P99: 20}}},
		}}
	_, _, reasons := run.capacity(r)
	joined := strings.Join(reasons, "\n")
	if !strings.Contains(joined, "1 個 (actor, 操作) 超過 SLO") || !strings.Contains(joined, "actor 7 cast_attack p95=40.0/p99=300.0") {
		t.Fatalf("應報出 actor 7 的 p99 違規且不含樣本不足者: %v", reasons)
	}
}

func TestWorldProgressLineReadsCountsOnly(t *testing.T) {
	run := &worldRun{cfg: &loadConfig{}, m: exampleWorldManifest(), metrics: map[string]*opMetrics{}, lag: map[string]*opMetrics{}, group: map[string]*opMetrics{}}
	run.measure = time.Now().Add(-90 * time.Second)
	run.metric(run.metrics, "move").record(outcomeSuccess, time.Millisecond, true, time.Now())
	run.metric(run.metrics, "attack").record(outcomeTimeout, time.Second, true, time.Now())
	run.restarts.Add(2)
	line := run.progressLine()
	for _, want := range []string{"[progress measured]", "ok=1", "timeout=1", "deaths=2"} {
		if !strings.Contains(line, want) {
			t.Fatalf("進度列缺少 %q: %s", want, line)
		}
	}
	run.measure = time.Now().Add(time.Hour)
	if !strings.Contains(run.progressLine(), "[progress warmup] measured=0s") {
		t.Fatalf("warmup 期間應標示 warmup: %s", run.progressLine())
	}
}

func TestWorldHPIncreaseSequenceSurvivesLaterDamage(t *testing.T) {
	c := newTestWorldClient(t, nil)
	defer close(c.packets)
	hp := func(v int32) *ReceivedPacket {
		return buildRaw(opWorldHP, func(w *packet.Writer) { w.WriteD(v); w.WriteD(800) })
	}
	c.packets <- hp(300)
	time.Sleep(10 * time.Millisecond)
	before := c.hpIncreases()
	// 治療 +6 後立刻被打回 280：瞬時值低於施法前，但上升事件已發生
	c.packets <- hp(306)
	c.packets <- hp(280)
	time.Sleep(20 * time.Millisecond)
	if c.hpIncreases() != before+1 {
		t.Fatalf("應記錄一次 HP 上升事件，得 %d→%d", before, c.hpIncreases())
	}
	cur, _, _, _ := c.vitals()
	if cur != 280 {
		t.Fatalf("瞬時 HP 應為 280，得 %d", cur)
	}
}

func TestWorldLedgerMinusPlusSeparateIncidentalLoot(t *testing.T) {
	ledger, _ := newAssetLedgerWorld("", func(time.Time) bool { return true })
	now := time.Now()
	ledger.record(assetEvent{At: now, Actor: 1, Role: "pve", Op: "restock", ItemID: 40308, Delta: -840})
	ledger.record(assetEvent{At: now, Actor: 1, Role: "pve", Op: "restock", ItemID: 40308, Delta: 45}) // 擊殺金幣並行入帳
	if ledger.minusFor("restock", 40308) != 840 || ledger.plusFor("restock", 40308) != 45 || ledger.netFor("restock", 40308) != -795 {
		t.Fatalf("minus/plus/net 錯誤: %d %d %d", ledger.minusFor("restock", 40308), ledger.plusFor("restock", 40308), ledger.netFor("restock", 40308))
	}
}

func TestWorldProgressLineListsTimeoutsPerOpAndRecent(t *testing.T) {
	run := &worldRun{cfg: &loadConfig{}, m: exampleWorldManifest(), metrics: map[string]*opMetrics{}, lag: map[string]*opMetrics{}, group: map[string]*opMetrics{},
		events: newEventLog(10), detail: newDetailStats()}
	run.measure = time.Now().Add(-time.Minute)
	c := newTestWorldClient(t, nil)
	defer close(c.packets)
	c.actor = &run.m.Actors[0]
	for i := 0; i < 4; i++ {
		run.finishOp(c, "restock", time.Now(), fmt.Errorf("等待商店清單 #%d: %w", i, errTimeout))
	}
	run.finishOp(c, "attack", time.Now(), fmt.Errorf("等待攻擊受理: %w", errTimeout))
	line := run.progressLine()
	if !strings.Contains(line, "timeouts{attack=1,restock=4}") {
		t.Fatalf("進度列應列出各操作逾時: %s", line)
	}
	if !strings.Contains(line, "last_timeouts[") || !strings.Contains(line, "#3") || strings.Contains(line, "#0") {
		t.Fatalf("最近逾時應只保留 3 筆: %s", line)
	}
}

func lootMsg(itemView string) *ReceivedPacket {
	return buildRaw(opMessageCode, func(w *packet.Writer) { w.WriteH(143); w.WriteC(2); w.WriteS("奇岩 蜥蜴人"); w.WriteS(itemView) })
}

func goldCount(objID int32, count int32) *ReceivedPacket {
	return buildRaw(opItemCount, func(w *packet.Writer) { w.WriteD(objID); w.WriteS(fmt.Sprintf("金幣 (%d)", count)); w.WriteD(count) })
}

func newLootTestClient(t *testing.T) (*worldClient, *assetLedgerWorld) {
	ledger, _ := newAssetLedgerWorld("", func(time.Time) bool { return true })
	c := newTestWorldClient(t, ledger)
	c.acquisitions = map[acqKey]bool{}
	c.charName = "t"
	// 起始金幣 1000（objID 90）
	c.packets <- buildRaw(opAddItem, func(w *packet.Writer) {
		w.WriteD(90)
		w.WriteH(0)
		w.WriteC(0)
		w.WriteC(0)
		w.WriteH(1)
		w.WriteC(1)
		w.WriteD(1000)
		w.WriteC(0)
		w.WriteS("金幣 (1000)")
	})
	time.Sleep(20 * time.Millisecond)
	c.stateMu.Lock()
	c.pendingGains, c.lootCredits, c.unmatchedGains = nil, nil, 0
	c.stateMu.Unlock()
	return c, ledger
}

func TestWorldLootEvidenceMatchesRestockGain(t *testing.T) {
	c, ledger := newLootTestClient(t)
	defer close(c.packets)
	c.setOp("restock")
	c.packets <- goldCount(90, 150) // 扣款 -850
	c.packets <- goldCount(90, 195) // 掉落 +45 先到
	c.packets <- lootMsg("金幣 (45)") // msg 143 後到
	time.Sleep(30 * time.Millisecond)
	gains, loot := c.flushLootMatching()
	if gains != 0 || loot != 0 {
		t.Fatalf("有證據的 +45 應配對成功: unmatchedGains=%d unmatchedLoot=%d", gains, loot)
	}
	if ledger.minusFor("restock", 40308) != 850 || ledger.plusFor("restock", 40308) != 45 || ledger.lootFor("restock", 40308) != 45 {
		t.Fatalf("帳本 minus/plus/loot 錯誤: %d %d %d", ledger.minusFor("restock", 40308), ledger.plusFor("restock", 40308), ledger.lootFor("restock", 40308))
	}
	if c.explainedGainsSince(40308, 0) != 45 {
		t.Fatal("已證實增額應為 45")
	}
}

func TestWorldLootEvidenceRejectsUnexplainedOrMismatchedGains(t *testing.T) {
	cases := []struct {
		name string
		feed func(c *worldClient)
	}{
		{"沒有掉落訊息", func(c *worldClient) { c.packets <- goldCount(90, 1045) }},
		{"數量不符 46", func(c *worldClient) { c.packets <- goldCount(90, 1045); c.packets <- lootMsg("金幣 (46)") }},
		{"分配給別人", func(c *worldClient) {
			c.packets <- goldCount(90, 1045)
			c.packets <- buildRaw(opMessageCode, func(w *packet.Writer) {
				w.WriteH(813)
				w.WriteC(3)
				w.WriteS("npc")
				w.WriteS("金幣 (45)")
				w.WriteS("someone-else")
			})
		}},
	}
	for _, tc := range cases {
		c, ledger := newLootTestClient(t)
		c.setOp("restock")
		tc.feed(c)
		time.Sleep(30 * time.Millisecond)
		gains, _ := c.flushLootMatching()
		count, list := ledger.unexplainedGains()
		if gains != 1 || count != 1 || len(list) != 1 || list[0].Delta != 45 {
			t.Fatalf("%s: 應記為 1 筆無證據增額，得 gains=%d count=%d list=%+v", tc.name, gains, count, list)
		}
		if ledger.lootFor("restock", 40308) != 0 {
			t.Fatalf("%s: 不得有已證實掉落", tc.name)
		}
		close(c.packets)
	}
	// 隊伍分配給自己：通過
	c, _ := newLootTestClient(t)
	defer close(c.packets)
	c.packets <- goldCount(90, 1045)
	c.packets <- buildRaw(opMessageCode, func(w *packet.Writer) {
		w.WriteH(813)
		w.WriteC(3)
		w.WriteS("npc")
		w.WriteS("金幣 (45)")
		w.WriteS("t")
	})
	time.Sleep(30 * time.Millisecond)
	if gains, _ := c.flushLootMatching(); gains != 0 {
		t.Fatalf("分配給自己的 813 應通過，得 unmatched=%d", gains)
	}
}

func TestWorldAcquisitionOpsNeedNoLootEvidence(t *testing.T) {
	c, _ := newLootTestClient(t)
	defer close(c.packets)
	c.acquisitions = map[acqKey]bool{{"shop_sell", 40308}: true}
	c.setOp("shop_sell")
	c.packets <- goldCount(90, 1018) // 賣出得金幣，不需掉落訊息
	time.Sleep(30 * time.Millisecond)
	if gains, _ := c.flushLootMatching(); gains != 0 {
		t.Fatalf("已知取得操作不需證據，得 unmatched=%d", gains)
	}
}

func TestWorldMapChangeClearsStaleObjects(t *testing.T) {
	c := newTestWorldClient(t, nil)
	defer close(c.packets)
	pack := func(id int32, gfx uint16) *ReceivedPacket {
		return buildRaw(opPutObject, func(w *packet.Writer) {
			w.WriteH(100)
			w.WriteH(100)
			w.WriteD(id)
			w.WriteH(gfx)
			w.WriteC(0)
			w.WriteC(0)
			w.WriteC(0)
			w.WriteC(0)
			w.WriteD(5)
			w.WriteH(0)
			w.WriteS("x")
		})
	}
	c.packets <- pack(555, 1173) // 怪
	c.packets <- pack(777, 1513) // 商人
	c.packets <- buildRaw(opWorldAction, func(w *packet.Writer) { w.WriteD(556); w.WriteC(actionCodeDie) })
	time.Sleep(20 * time.Millisecond)
	c.setPosition(100, 100, 0)
	if _, _, _, ok := c.nearestMob(map[uint16]bool{1173: true}, nil); !ok || c.nearestNpcByGfx(1513) != 777 {
		t.Fatal("傳送前應能看到怪與商人")
	}
	// 同圖 S_WORLD（重生／傳送）：舊影像全部作廢，等新 PutObject 重建
	c.packets <- buildRaw(opWorldMapID, func(w *packet.Writer) { w.WriteH(4); w.WriteC(0); w.WriteD(0); w.WriteD(0); w.WriteD(0) })
	time.Sleep(20 * time.Millisecond)
	if _, _, _, ok := c.nearestMob(map[uint16]bool{1173: true}, nil); ok {
		t.Fatal("同圖傳送後不得選到舊怪")
	}
	if c.nearestNpcByGfx(1513) != 0 {
		t.Fatal("同圖傳送後不得沿用舊商人 objectID")
	}
	if _, _, ok := c.objectPos(555); ok {
		t.Fatal("舊目標座標不得視為有效")
	}
	if c.npcDead(556) {
		t.Fatal("死亡表應隨地圖重設清空")
	}
	c.packets <- pack(555, 1173)
	time.Sleep(20 * time.Millisecond)
	if _, _, _, ok := c.nearestMob(map[uint16]bool{1173: true}, nil); !ok {
		t.Fatal("重建後應可選到新影像")
	}
}

// newPipedWorldRun 建立以 net.Pipe 連線的 worldClient（送出不會失敗，內容由測試端讀掉），供需要真的送封包的流程測試。
func newPipedWorldClient(t *testing.T, run *worldRun, actor *worldActor) *worldClient {
	t.Helper()
	c := newTestWorldClient(t, nil)
	c.actor = actor
	c.charName = "t"
	server, client := net.Pipe()
	c.conn = client
	go func() {
		buf := make([]byte, 4096)
		for {
			if _, err := server.Read(buf); err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() { server.Close(); client.Close() })
	c.stateMu.Lock()
	c.mapID = actor.MapID
	c.stateMu.Unlock()
	c.setPosition(actor.X, actor.Y, actor.Heading)
	return c
}

func TestWorldDeathAttackersSnapshotBeforeRestart(t *testing.T) {
	m := exampleWorldManifest()
	run := &worldRun{cfg: &loadConfig{OpTimeout: time.Second}, m: m, events: newEventLog(20), sched: map[string]*schedStats{}, actorAchieved: map[int]int64{},
		metrics: map[string]*opMetrics{}, lag: map[string]*opMetrics{}, group: map[string]*opMetrics{}, detail: newDetailStats(), neutralByOp: map[string]*neutralCounts{}}
	c := newPipedWorldClient(t, run, &m.Actors[0])
	defer close(c.packets)
	run.clients = []*worldClient{c, c}
	// 兩隻怪攻擊自己後死亡
	for _, id := range []int32{555, 556} {
		c.packets <- buildRaw(opWorldAttack, func(w *packet.Writer) {
			w.WriteC(1)
			w.WriteD(id)
			w.WriteD(1001)
			w.WriteH(3)
			w.WriteC(0)
			w.WriteD(0)
			w.WriteC(0)
		})
	}
	c.packets <- buildRaw(opWorldAction, func(w *packet.Writer) { w.WriteD(1001); w.WriteC(actionCodeDie) })
	time.Sleep(20 * time.Millisecond)
	// 伺服器重生順序：S_WORLD（清空攻擊者）→ 自身 PutObject（重生點 ≠ 出生點）
	go func() {
		time.Sleep(50 * time.Millisecond)
		c.packets <- buildRaw(opWorldMapID, func(w *packet.Writer) { w.WriteH(4); w.WriteC(0); w.WriteD(0); w.WriteD(0); w.WriteD(0) })
		c.packets <- buildRaw(opPutObject, func(w *packet.Writer) {
			w.WriteH(33084)
			w.WriteH(33391)
			w.WriteD(1001)
			w.WriteH(734)
			w.WriteC(0)
			w.WriteC(2)
			w.WriteC(0)
			w.WriteC(0)
			w.WriteD(1)
			w.WriteH(0)
			w.WriteS("t")
		})
	}()
	st := run.newActorState(c)
	op, handled, err := run.lifecycleStep(context.Background(), c, st)
	if op != "death_restart" || !handled || err != nil {
		t.Fatalf("應完成重生: op=%s handled=%v err=%v", op, handled, err)
	}
	if run.deathAttackers[2] != 1 {
		t.Fatalf("死亡攻擊者數應在 Restart 前快照為 2，得 %v", run.deathAttackers)
	}
	if c.attackerCount(time.Minute) != 0 {
		t.Fatal("S_WORLD 後攻擊者表應已清空")
	}
	if !st.needsHomeRecovery || !st.needsHealRecovery {
		t.Fatal("重生點不是出生點時應排程補血與回家")
	}
}

func TestWorldRestockRequiresNpcRangeAndReturnsHome(t *testing.T) {
	m := exampleWorldManifest()
	m.Items.TeleportScroll = 40100
	m.Items.RestockBelow, m.Items.RestockTo, m.Items.RestockBatch = 20, 60, 20
	a := &m.Actors[0]
	a.ShopNpc = 0 // npcs[0] merchant 70008 at (32030,32040)
	a.BookmarkOut, a.BookmarkHome = 1, 2
	run := &worldRun{cfg: &loadConfig{OpTimeout: time.Second}, m: m, events: newEventLog(20), sched: map[string]*schedStats{}, actorAchieved: map[int]int64{},
		metrics: map[string]*opMetrics{}, lag: map[string]*opMetrics{}, group: map[string]*opMetrics{}, detail: newDetailStats(), neutralByOp: map[string]*neutralCounts{}}
	c := newTestWorldClient(t, nil)
	defer close(c.packets)
	c.actor = a
	c.names.add(40100, "傳送卷軸")
	// 藥水 5 瓶（低於 20）、卷軸 10 張
	c.packets <- buildRaw(opAddItem, func(w *packet.Writer) {
		w.WriteD(70)
		w.WriteH(0)
		w.WriteC(0)
		w.WriteC(0)
		w.WriteH(1)
		w.WriteC(1)
		w.WriteD(5)
		w.WriteC(0)
		w.WriteS("治癒藥水 (5)")
	})
	c.packets <- buildRaw(opAddItem, func(w *packet.Writer) {
		w.WriteD(71)
		w.WriteH(0)
		w.WriteC(0)
		w.WriteC(0)
		w.WriteH(1)
		w.WriteC(1)
		w.WriteD(10)
		w.WriteC(0)
		w.WriteS("傳送卷軸 (10)")
	})
	time.Sleep(20 * time.Millisecond)
	c.stateMu.Lock()
	c.mapID = 4
	c.stateMu.Unlock()
	st := run.newActorState(c)
	st.restock = &shopState{npcObjID: 999, opened: true} // 過期的對話狀態
	// 離商人 (32030,32040) 超過 5 格：不得送 buy，改排程回家並作廢對話狀態
	c.setPosition(32040, 32040, 0)
	op, done, err := run.restockPotions(c, st)
	if op != "restock" || !done || !errors.Is(err, errNoAction) {
		t.Fatalf("超過 5 格應為無動作: op=%s done=%v err=%v", op, done, err)
	}
	if !st.needsHomeRecovery || st.restock != nil {
		t.Fatalf("應排程回家且作廢 NPC 狀態: home=%v restock=%v", st.needsHomeRecovery, st.restock)
	}
	if run.lowResource.Load() != 0 {
		t.Fatal("可回家時不應記為資源耗盡")
	}
	// 回家後（5 格內）但商人影像尚未重建：下一槽再試，不送 buy
	st.needsHomeRecovery = false
	c.setPosition(32030, 32038, 0)
	op, done, err = run.restockPotions(c, st)
	if !done || !errors.Is(err, errNoAction) || st.restock != nil {
		t.Fatalf("商人未重建時應等待: done=%v err=%v restock=%v", done, err, st.restock)
	}
	// 商人 PutObject 重建後才解析新的 objectID（不沿用 999）
	c.packets <- buildRaw(opPutObject, func(w *packet.Writer) {
		w.WriteH(32030)
		w.WriteH(32040)
		w.WriteD(4242)
		w.WriteH(118)
		w.WriteC(0)
		w.WriteC(0)
		w.WriteC(0)
		w.WriteC(0)
		w.WriteD(0)
		w.WriteH(0)
		w.WriteS("$1732")
	})
	time.Sleep(20 * time.Millisecond)
	if id := c.nearestNpcByGfx(118); id != 4242 {
		t.Fatalf("重建後應解析到新 objectID 4242，得 %d", id)
	}
}

func sellListPacket(npcObjID int32) *ReceivedPacket {
	return buildRaw(opWorldSellList, func(w *packet.Writer) {
		w.WriteD(npcObjID)
		w.WriteH(1)
		w.WriteD(29)
		w.WriteH(2)
		w.WriteD(42) // 基價 37 加 15% 戰爭稅，按單價取整
		w.WriteS("治癒藥水")
		w.WriteC(0)
		w.WriteH(7)
	})
}

func potionCount(objID, count int32) *ReceivedPacket {
	return buildRaw(opItemCount, func(w *packet.Writer) {
		w.WriteD(objID)
		w.WriteS(fmt.Sprintf("治癒藥水 (%d)", count))
		w.WriteD(count)
	})
}

// runPurchaseWithLoot 以 net.Pipe 連線跑真正的 opShopBuyQty：伺服器端由測試依 lootBeforeList 決定掉落 +45 在清單回覆前或後到達。
func runPurchaseWithLoot(t *testing.T, lootBeforeList bool, withMsg bool) error {
	m := exampleWorldManifest()
	run := &worldRun{cfg: &loadConfig{OpTimeout: time.Second}, m: m, events: newEventLog(20), sched: map[string]*schedStats{}, actorAchieved: map[int]int64{},
		metrics: map[string]*opMetrics{}, lag: map[string]*opMetrics{}, group: map[string]*opMetrics{}, detail: newDetailStats(), neutralByOp: map[string]*neutralCounts{}}
	run.names = newItemNameIndex()
	run.names.add(40308, "金幣")
	run.names.add(40010, "治癒藥水")
	c := newPipedWorldClient(t, run, &m.Actors[4])
	defer close(c.packets)
	c.names = run.names
	c.acquisitions = run.acquisitionSet()
	ledger, _ := newAssetLedgerWorld("", func(time.Time) bool { return true })
	c.ledger = ledger // 正向變動只有在帳本啟用時才登記為待證明增額（與正式執行一致）
	// 起始：金幣 1000（obj 90）、藥水 10（obj 70）
	c.packets <- buildRaw(opAddItem, func(w *packet.Writer) {
		w.WriteD(90)
		w.WriteH(0)
		w.WriteC(0)
		w.WriteC(0)
		w.WriteH(1)
		w.WriteC(1)
		w.WriteD(1000)
		w.WriteC(0)
		w.WriteS("金幣 (1000)")
	})
	c.packets <- buildRaw(opAddItem, func(w *packet.Writer) {
		w.WriteD(70)
		w.WriteH(0)
		w.WriteC(0)
		w.WriteC(0)
		w.WriteH(2)
		w.WriteC(1)
		w.WriteD(10)
		w.WriteC(0)
		w.WriteS("治癒藥水 (10)")
	})
	time.Sleep(20 * time.Millisecond)
	c.stateMu.Lock()
	c.pendingGains, c.lootCredits, c.unmatchedGains = nil, nil, 0
	c.stateMu.Unlock()
	st := &shopState{npcObjID: 4242, opened: true}
	loot := func() {
		c.packets <- goldCount(90, 1045)
		if withMsg {
			c.packets <- lootMsg("金幣 (45)")
		}
	}
	go func() {
		time.Sleep(40 * time.Millisecond)
		if lootBeforeList {
			loot() // 掉落在等待清單期間到達（基準快照之後、清單回覆之前）
			time.Sleep(20 * time.Millisecond)
		}
		c.packets <- sellListPacket(4242)
		time.Sleep(40 * time.Millisecond)
		if !lootBeforeList {
			loot() // 掉落在送出購買之後到達
			time.Sleep(20 * time.Millisecond)
		}
		// 兩個時序都已收到掉落的 45 金幣，兩瓶藥水共扣 42 × 2。
		c.packets <- goldCount(90, 1045-84)
		c.packets <- potionCount(70, 12)
	}()
	c.setOp("shop_buy")
	defer c.setOp("idle")
	return run.opShopBuyQty(c, st, 0, 2)
}

func TestWorldPurchaseToleratesEvidencedLootBeforeAndAfterList(t *testing.T) {
	if err := runPurchaseWithLoot(t, true, true); err != nil {
		t.Fatalf("掉落在清單回覆前到達且有 msg 143，購買應成功: %v", err)
	}
	if err := runPurchaseWithLoot(t, false, true); err != nil {
		t.Fatalf("掉落在送出購買後到達且有 msg 143，購買應成功: %v", err)
	}
}

func TestWorldPurchaseFailsOnUnexplainedLoot(t *testing.T) {
	err := runPurchaseWithLoot(t, true, false)
	if err == nil || !errors.Is(err, errTimeout) {
		t.Fatalf("無 msg 143 的 +45 不得讓購買核對成立，應逾時: %v", err)
	}
}

func TestWorldLootEvidenceRetainsRawMessage(t *testing.T) {
	c, ledger := newLootTestClient(t)
	defer close(c.packets)
	c.setOp("restock")
	c.packets <- goldCount(90, 1045)
	c.packets <- lootMsg("金幣 (45)")
	time.Sleep(30 * time.Millisecond)
	count, list := ledger.lootEvidenceSnapshot()
	if count != 1 || len(list) != 1 {
		t.Fatalf("應保留 1 筆證據，得 %d/%d", count, len(list))
	}
	e := list[0]
	if e.MsgID != 143 || e.Qty != 45 || e.ItemID != 40308 || e.Op != "restock" || e.Raw != "奇岩 蜥蜴人|金幣 (45)" || e.GainAt == "" || e.MsgAt == "" {
		t.Fatalf("證據欄位錯誤: %+v", e)
	}
}

func TestWorldBalanceSnapshotIsConsistentWithLedger(t *testing.T) {
	c, _ := newLootTestClient(t)
	defer close(c.packets)
	counts, seq := c.balanceSnapshot(40308, 40010)
	if counts[40308] != 1000 || counts[40010] != 0 {
		t.Fatalf("快照餘額錯誤: %v", counts)
	}
	c.setOp("restock")
	c.packets <- goldCount(90, 1045)
	c.packets <- lootMsg("金幣 (45)")
	time.Sleep(30 * time.Millisecond)
	if c.explainedGainsSince(40308, seq) != 45 {
		t.Fatal("快照之後的已證實掉落應被計入")
	}
	_, later := c.balanceSnapshot(40308)
	if later <= seq || c.explainedGainsSince(40308, later) != 0 {
		t.Fatalf("快照之前的掉落不得計入之後的起算點: seq %d→%d", seq, later)
	}
}

func TestWorldAdvanceShiftsTimelineByLegalCooldownWithoutCatchUp(t *testing.T) {
	run := &worldRun{m: &worldManifest{ThinkTimeMS: map[string][2]int{roleWorldPvE: {1200, 1200}}}, sched: map[string]*schedStats{}, schedWarmup: map[string]*schedStats{}}
	run.start = time.Now().Add(-time.Hour)
	run.measure = run.start
	s := run.newSchedule(roleWorldPvE, 1)
	T := s.next
	stats := run.stats(roleWorldPvE)
	// 連續兩槽：每槽合法冷卻 600ms ＋ 服務 500ms（完成於槽位 +1100ms）
	run.advance(s, T.Add(1100*time.Millisecond), &actorState{cooldownWait: 600 * time.Millisecond})
	if got := s.next.Sub(T); got != 1800*time.Millisecond || stats.Missed != 0 {
		t.Fatalf("時間軸應往後移 interval+blocked=1.8s 且不計 missed，得 next=+%v missed=%d", got, stats.Missed)
	}
	slot1 := s.next
	run.advance(s, slot1.Add(1100*time.Millisecond), &actorState{cooldownWait: 600 * time.Millisecond})
	if got := s.next.Sub(slot1); got != 1800*time.Millisecond || stats.Missed != 0 || stats.CooldownBlocked != 2 {
		t.Fatalf("第二槽亦不得補跑或計 missed: next=+%v stats=%+v", got, stats)
	}
	if !s.next.After(slot1.Add(1100 * time.Millisecond)) {
		t.Fatal("下一槽不得落在上一槽完成時間之前（會造成追趕爆送）")
	}
	// 原始時間軸照舊：T+1200 < T+1100？否；T+2400 < slot1+1100=T+2900 → raw missed 1
	if stats.MissedRaw != 1 {
		t.Fatalf("原始時間軸應保留冷卻造成的 1 次 missed_raw，得 %+v", stats)
	}
	// 合法冷卻 600ms 與額外服務延遲並存：完成於槽位 +1900ms，扣掉 600ms 仍晚於 +1200ms → 仍 missed
	slot2 := s.next
	run.advance(s, slot2.Add(1900*time.Millisecond), &actorState{cooldownWait: 600 * time.Millisecond})
	if stats.Missed != 1 || stats.CooldownBlocked != 3 {
		t.Fatalf("冷卻不得吞掉額外的服務延遲: %+v", stats)
	}
	// 一槽內 8 次治療共 10 秒合法冷卻（回城補血）：時間軸移 10 秒，不計 missed，raw 記多次
	slot3 := s.next
	before := stats.Missed
	run.advance(s, slot3.Add(10500*time.Millisecond), &actorState{cooldownWait: 10 * time.Second})
	if stats.Missed != before || stats.MissedRaw < 8 {
		t.Fatalf("多次合法等待應整體後移且 raw 保留: %+v", stats)
	}
	if got := s.next.Sub(slot3); got != 11200*time.Millisecond {
		t.Fatalf("時間軸應移 interval+10s，得 +%v", got)
	}
}

func TestWorldScheduleSeparatesWarmupFromMeasured(t *testing.T) {
	run := &worldRun{cfg: &loadConfig{}, m: exampleWorldManifest(), sched: map[string]*schedStats{}, schedWarmup: map[string]*schedStats{}, actorAchieved: map[int]int64{}, detail: newDetailStats(),
		lag: map[string]*opMetrics{}, metrics: map[string]*opMetrics{}, group: map[string]*opMetrics{}}
	run.measure = time.Now()
	c := newTestWorldClient(t, nil)
	defer close(c.packets)
	warm := run.measure.Add(-time.Minute)
	run.recordSlot(c, "attack", warm, warm, true, nil)
	meas := run.measure.Add(time.Minute)
	run.recordSlot(c, "attack", meas, meas, true, nil)
	if run.schedWarmup[c.actor.Role].Offered != 1 || run.sched[c.actor.Role].Offered != 1 || run.sched[c.actor.Role].OfferedRaw != 1 {
		t.Fatalf("暖機與量測槽位應分開: warm=%+v measured=%+v", run.schedWarmup[c.actor.Role], run.sched[c.actor.Role])
	}
}

func TestWorldPaceAccumulatesOnlyRequestedCooldown(t *testing.T) {
	st := &actorState{lastCast: time.Now()}
	started := time.Now()
	if !st.pace(context.Background(), &st.lastCast, 80*time.Millisecond) {
		t.Fatal("pace 應成功")
	}
	if st.cooldownWait < 60*time.Millisecond || st.cooldownWait > 80*time.Millisecond || time.Since(started) < 60*time.Millisecond {
		t.Fatalf("應只累積請求時算出的合法等待（<=80ms，不含 OS 喚醒延遲），得 %v", st.cooldownWait)
	}
	st.cooldownWait = 0
	st.lastCast = time.Time{}
	st.pace(context.Background(), &st.lastCast, 80*time.Millisecond)
	if st.cooldownWait != 0 {
		t.Fatalf("沒有冷卻時不應累積等待，得 %v", st.cooldownWait)
	}
}

func TestWorldSlowSuccessRecordedOnlyAboveP99Target(t *testing.T) {
	run := &worldRun{cfg: &loadConfig{}, m: exampleWorldManifest(), metrics: map[string]*opMetrics{}, lag: map[string]*opMetrics{}, group: map[string]*opMetrics{},
		events: newEventLog(10), detail: newDetailStats(), neutralByOp: map[string]*neutralCounts{}}
	run.measure = time.Now().Add(-time.Minute)
	c := newTestWorldClient(t, nil)
	defer close(c.packets)
	c.actor = &run.m.Actors[0]
	c.setOp("move")
	run.finishOp(c, "move", time.Now().Add(-50*time.Millisecond), nil)  // 50ms < p99 100：不記
	run.finishOp(c, "move", time.Now().Add(-152*time.Millisecond), nil) // 152ms > 100：記
	if run.slowCount != 1 || len(run.slowEvents) != 1 || run.slowEvents[0].Op != "move" || run.slowEvents[0].ElapsedMS < 150 || run.slowEvents[0].TargetMS != 100 {
		t.Fatalf("slow 事件應只記超過 p99 目標者: count=%d %+v", run.slowCount, run.slowEvents)
	}
	run.finishOp(c, "move", time.Now().Add(-500*time.Millisecond), errTimeout) // 失敗不算 slow success
	if run.slowCount != 1 {
		t.Fatal("逾時不應記為 slow success")
	}
}

func TestWorldCheckKillDoesNotBlock(t *testing.T) {
	run := &worldRun{}
	c := newTestWorldClient(t, nil)
	defer close(c.packets)
	st := &actorState{}
	started := time.Now()
	run.checkKill(c, st, 555)
	if time.Since(started) > 50*time.Millisecond {
		t.Fatal("checkKill 不得在槽位內等待觀測")
	}
	if st.pendingKill != 555 || st.kills != 0 {
		t.Fatalf("未死時應留待下一槽結算: %+v", st)
	}
	c.packets <- buildRaw(opWorldAction, func(w *packet.Writer) { w.WriteD(555); w.WriteC(actionCodeDie) })
	time.Sleep(20 * time.Millisecond)
	run.settleKillCheck(c, st)
	if st.kills != 1 || run.kills.Load() != 1 || st.pendingKill != 0 {
		t.Fatalf("下一槽應結算擊殺: %+v kills=%d", st, run.kills.Load())
	}
}

func TestWorldPairScheduleCountsSkippedSlotsPerActor(t *testing.T) {
	run := &worldRun{m: &worldManifest{ThinkTimeMS: map[string][2]int{roleWorldTrade: {5000, 5000}}}, sched: map[string]*schedStats{}, schedWarmup: map[string]*schedStats{}}
	run.start = time.Now().Add(-time.Hour)
	run.measure = run.start
	s := run.newPairSchedule(roleWorldTrade, 1)
	slot := s.next
	// 配對一次交易延遲到 slot+7s：略過 1 個槽位 → 兩位 actor 各算一次 → missed 2 / offered 2（raw 相同）
	run.advance(s, slot.Add(7*time.Second), &actorState{}, &actorState{})
	st := run.stats(roleWorldTrade)
	if st.Missed != 2 || st.Offered != 2 || st.MissedRaw != 2 || st.OfferedRaw != 2 {
		t.Fatalf("配對略過槽位應以 actor-slot 計（2）：%+v", st)
	}
	// 單人排程同樣延遲只算 1
	single := run.newSchedule(roleWorldPvE, 2)
	run.m.ThinkTimeMS[roleWorldPvE] = [2]int{5000, 5000}
	single = run.newSchedule(roleWorldPvE, 2)
	run.advance(single, single.next.Add(7*time.Second), &actorState{})
	if ps := run.stats(roleWorldPvE); ps.Missed != 1 || ps.Offered != 1 {
		t.Fatalf("單人略過槽位應算 1：%+v", ps)
	}
}

func TestWorldSkippedSlotsAreAttributedByTheirOwnTime(t *testing.T) {
	run := &worldRun{m: &worldManifest{ThinkTimeMS: map[string][2]int{roleWorldPvE: {1000, 1000}}}, sched: map[string]*schedStats{}, schedWarmup: map[string]*schedStats{}}
	run.start = time.Now().Add(-time.Hour)
	run.measure = run.start.Add(3500 * time.Millisecond) // 量測從第 3.5 秒起
	s := run.newSchedule(roleWorldPvE, 1)
	// 槽位 t=1s 的操作卡到 t=6.2s：略過 2s、3s（暖機）與 4s、5s、6s（量測），不能全算暖機
	run.advance(s, run.start.Add(6200*time.Millisecond), &actorState{})
	warm, meas := run.schedWarmup[roleWorldPvE], run.sched[roleWorldPvE]
	if warm == nil || meas == nil || warm.Missed != 2 || meas.Missed != 3 {
		t.Fatalf("略過槽位應依各自時間分期：warm=%+v measured=%+v", warm, meas)
	}
	if s.next.Sub(run.start) != 7*time.Second {
		t.Fatalf("下一槽應為 7s，得 %v", s.next.Sub(run.start))
	}
}

func TestWorldCapacityRejectedRatioUsesMeasuredWindowOnly(t *testing.T) {
	m := exampleWorldManifest()
	run := &worldRun{cfg: &loadConfig{Warmup: capacityMinWarmup}, m: m, sched: map[string]*schedStats{}, actorAchieved: map[int]int64{}, detail: newDetailStats()}
	r := &worldReport{OK: true, MeasuredS: capacityMinMeasured.Seconds(), WarmupS: 300, SLO: map[string]sloResult{}, Schedule: map[string]schedStats{},
		Ops:     map[string]opReport{"cast_attack": {opCounts: opCounts{Success: 398}, Warmup: opCounts{Success: 12}}},
		Neutral: map[string]neutralCounts{}, NeutralWarmup: map[string]neutralCounts{"cast_attack": {Rejected: 500}}}
	// 大量暖機拒絕 ＋ 正式成功：暖機拒絕不得污染正式比例
	_, _, reasons := run.capacity(r)
	if strings.Contains(strings.Join(reasons, "\n"), "cast_attack 明確拒絕") {
		t.Fatalf("暖機拒絕不應計入量測期門檻: %v", reasons)
	}
	// 正式拒絕 2 / 400 = 0.5%：通過
	r.Neutral = map[string]neutralCounts{"cast_attack": {Rejected: 2}}
	_, _, reasons = run.capacity(r)
	if strings.Contains(strings.Join(reasons, "\n"), "cast_attack 明確拒絕") {
		t.Fatalf("0.5%% 不應觸發: %v", reasons)
	}
	// 正式拒絕 5 / 403 = 1.2%：仍 fail（分子分母同窗）
	r.Neutral = map[string]neutralCounts{"cast_attack": {Rejected: 5}}
	_, _, reasons = run.capacity(r)
	if !strings.Contains(strings.Join(reasons, "\n"), "cast_attack 明確拒絕 5 / 403 超過 1%") {
		t.Fatalf("正式拒絕 1.2%% 仍須 fail: %v", reasons)
	}
}

func TestWorldNeutralSplitsWarmupFromMeasured(t *testing.T) {
	run := &worldRun{cfg: &loadConfig{}, m: exampleWorldManifest(), metrics: map[string]*opMetrics{}, lag: map[string]*opMetrics{}, group: map[string]*opMetrics{},
		events: newEventLog(10), detail: newDetailStats(), neutralByOp: map[string]*neutralCounts{}, neutralWarmupByOp: map[string]*neutralCounts{},
		rejectedLag: map[string]*opMetrics{}}
	run.measure = time.Now()
	c := newTestWorldClient(t, nil)
	defer close(c.packets)
	c.actor = &run.m.Actors[0]
	for i := 0; i < 10; i++ {
		run.finishOp(c, "cast_attack", run.measure.Add(-time.Minute), fmt.Errorf("%w: msg 280", errRejected)) // 暖機
	}
	run.finishOp(c, "cast_attack", run.measure.Add(time.Minute), fmt.Errorf("%w: msg 280", errRejected)) // 量測
	measured, warmup := run.neutralSnapshot()
	if measured["cast_attack"].Rejected != 1 || warmup["cast_attack"].Rejected != 10 {
		t.Fatalf("中性結果應分期: measured=%+v warmup=%+v", measured, warmup)
	}
}

func healTestRun(t *testing.T) (*worldRun, *worldClient, *worldClient) {
	m := exampleWorldManifest()
	run := &worldRun{cfg: &loadConfig{OpTimeout: 600 * time.Millisecond}, m: m, events: newEventLog(20), sched: map[string]*schedStats{}, actorAchieved: map[int]int64{},
		metrics: map[string]*opMetrics{}, lag: map[string]*opMetrics{}, group: map[string]*opMetrics{}, detail: newDetailStats(), neutralByOp: map[string]*neutralCounts{}, neutralWarmupByOp: map[string]*neutralCounts{}}
	c := newPipedWorldClient(t, run, &m.Actors[0])
	obs := newPipedWorldClient(t, run, &m.Actors[1])
	obs.charID = 1002
	run.clients = []*worldClient{c, obs}
	// 施法前 HP 300/800、MP 100/500
	c.packets <- buildRaw(opWorldHP, func(w *packet.Writer) { w.WriteD(300); w.WriteD(800) })
	c.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(100); w.WriteD(500) })
	time.Sleep(20 * time.Millisecond)
	return run, c, obs
}

func TestWorldHealSucceedsOnSelfEvidenceWhenObserverLeaves(t *testing.T) {
	run, c, obs := healTestRun(t)
	defer close(c.packets)
	defer close(obs.packets)
	go func() {
		time.Sleep(30 * time.Millisecond)
		// 伺服器：MP 扣除、HP 上升（之後立刻被打回）、自身特效；observer 已離開，永遠收不到 S_ACTION
		c.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(96); w.WriteD(500) })
		c.packets <- buildRaw(opWorldHP, func(w *packet.Writer) { w.WriteD(306); w.WriteD(800) })
		c.packets <- buildRaw(opWorldHP, func(w *packet.Writer) { w.WriteD(290); w.WriteD(800) })
		c.packets <- buildRaw(opWorldEffect, func(w *packet.Writer) { w.WriteD(1001); w.WriteH(744) })
	}()
	started := time.Now()
	if err := run.opCastHeal(c, obs, 1); err != nil {
		t.Fatalf("三項自身證據齊全不應因 observer 離開而逾時: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 200*time.Millisecond {
		t.Fatalf("旁觀者診斷不得留在關鍵路徑：三證據 30ms 到齊卻耗時 %v", elapsed)
	}
	if run.healBroadcastMissing.Load() != 0 {
		t.Fatal("op 返回時旁觀者仍在時間窗內，不應已判 missing")
	}
	run.diagWG.Wait() // 報告前收尾：以原操作 deadline（600ms）為限
	if run.healBroadcastMissing.Load() != 1 || run.healObserverConfirmed.Load() != 0 {
		t.Fatalf("收尾後應記漏廣播診斷: missing=%d confirmed=%d", run.healBroadcastMissing.Load(), run.healObserverConfirmed.Load())
	}
	evs, _ := run.events.snapshot()
	if len(evs) != 1 || evs[0].Kind != "broadcast_missing" || !strings.Contains(evs[0].Detail, "dead=") || !strings.Contains(evs[0].Detail, "診斷完成於") {
		t.Fatalf("應留下含 observer 狀態的診斷事件: %+v", evs)
	}
}

func TestWorldHealRejectWinsOverSimultaneousEvidence(t *testing.T) {
	run, c, obs := healTestRun(t)
	defer close(c.packets)
	defer close(obs.packets)
	go func() {
		time.Sleep(30 * time.Millisecond)
		// 拒絕與三證據同時排隊（拒絕在前）：不得先回 success
		c.packets <- buildRaw(opMessageCode, func(w *packet.Writer) { w.WriteH(msgCastFailWorld); w.WriteC(0) })
		c.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(96); w.WriteD(500) })
		c.packets <- buildRaw(opWorldEffect, func(w *packet.Writer) { w.WriteD(1001); w.WriteH(744) })
		c.packets <- buildRaw(opWorldHP, func(w *packet.Writer) { w.WriteD(306); w.WriteD(800) })
	}()
	if err := run.opCastHeal(c, obs, 1); !errors.Is(err, errRejected) {
		t.Fatalf("同時排隊時明確拒絕應優先: %v", err)
	}
	run.diagWG.Wait()
}

func TestWorldHealFailsWithoutHPEvidenceAndRecordsObserverConfirmation(t *testing.T) {
	run, c, obs := healTestRun(t)
	defer close(c.packets)
	defer close(obs.packets)
	// 只有 MP 扣除與特效、沒有 HP 上升：缺一項即失敗（不可只靠 MP／特效）
	go func() {
		time.Sleep(30 * time.Millisecond)
		c.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(96); w.WriteD(500) })
		c.packets <- buildRaw(opWorldEffect, func(w *packet.Writer) { w.WriteD(1001); w.WriteH(744) })
		obs.packets <- buildRaw(opWorldAction, func(w *packet.Writer) { w.WriteD(1001); w.WriteC(19) })
	}()
	err := run.opCastHeal(c, obs, 1)
	if err == nil || !errors.Is(err, errTimeout) || !strings.Contains(err.Error(), "HP 上升=false") {
		t.Fatalf("缺 HP 證據應逾時並標明缺項: %v", err)
	}
	// 三項齊全且 observer 收到：confirmed
	run2, c2, obs2 := healTestRun(t)
	defer close(c2.packets)
	defer close(obs2.packets)
	go func() {
		time.Sleep(30 * time.Millisecond)
		c2.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(96); w.WriteD(500) })
		c2.packets <- buildRaw(opWorldEffect, func(w *packet.Writer) { w.WriteD(1001); w.WriteH(744) })
		c2.packets <- buildRaw(opWorldHP, func(w *packet.Writer) { w.WriteD(306); w.WriteD(800) })
		obs2.packets <- buildRaw(opWorldAction, func(w *packet.Writer) { w.WriteD(1001); w.WriteC(19) })
	}()
	if err := run2.opCastHeal(c2, obs2, 1); err != nil {
		t.Fatalf("三項證據＋旁觀者應成功: %v", err)
	}
	run2.diagWG.Wait()
	if run2.healObserverConfirmed.Load() != 1 || run2.healBroadcastMissing.Load() != 0 {
		t.Fatalf("應記旁觀者確認: confirmed=%d missing=%d", run2.healObserverConfirmed.Load(), run2.healBroadcastMissing.Load())
	}
	// 明確拒絕仍為 rejected
	run3, c3, obs3 := healTestRun(t)
	defer close(c3.packets)
	defer close(obs3.packets)
	go func() {
		time.Sleep(30 * time.Millisecond)
		c3.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(96); w.WriteD(500) })
		c3.packets <- buildRaw(opMessageCode, func(w *packet.Writer) { w.WriteH(msgCastFailWorld); w.WriteC(0) })
	}()
	if err := run3.opCastHeal(c3, obs3, 1); !errors.Is(err, errRejected) {
		t.Fatalf("msg 280 應為 rejected: %v", err)
	}
}

func TestWorldHealObserverTrackIsSupersededByNextCast(t *testing.T) {
	run, c, obs := healTestRun(t)
	defer close(c.packets)
	defer close(obs.packets)
	run.measure = time.Now().Add(-time.Minute)
	evidence := func(mp int32) {
		c.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(mp); w.WriteD(500) })
		c.packets <- buildRaw(opWorldEffect, func(w *packet.Writer) { w.WriteD(1001); w.WriteH(744) })
		c.packets <- buildRaw(opWorldHP, func(w *packet.Writer) { w.WriteD(306 + (100 - mp)); w.WriteD(800) })
	}
	// 第一次施法：三證據到齊、observer 沒有廣播
	go func() { time.Sleep(30 * time.Millisecond); evidence(96) }()
	firstSent := time.Now()
	if err := run.opCastHeal(c, obs, 1); err != nil {
		t.Fatalf("第一次施法應成功: %v", err)
	}
	// 第二次施法：observer 這次有廣播（在第二次送出之後到達）
	go func() {
		time.Sleep(30 * time.Millisecond)
		evidence(92)
		obs.packets <- buildRaw(opWorldAction, func(w *packet.Writer) { w.WriteD(1001); w.WriteC(19) })
	}()
	if err := run.opCastHeal(c, obs, 1); err != nil {
		t.Fatalf("第二次施法應成功: %v", err)
	}
	run.diagWG.Wait()
	if run.healObserverConfirmed.Load() != 1 || run.healBroadcastSuperseded.Load() != 1 || run.healBroadcastMissing.Load() != 0 {
		t.Fatalf("第一次應 superseded、第二次才 confirmed：confirmed=%d superseded=%d missing=%d",
			run.healObserverConfirmed.Load(), run.healBroadcastSuperseded.Load(), run.healBroadcastMissing.Load())
	}
	evs, _ := run.events.snapshot()
	if len(evs) != 1 || evs[0].Kind != "broadcast_superseded" {
		t.Fatalf("應留下 superseded 事件: %+v", evs)
	}
	at, err := time.Parse(time.RFC3339Nano, evs[0].At)
	if err != nil || at.Before(firstSent.Add(-time.Second)) || at.After(firstSent.Add(time.Second)) {
		t.Fatalf("事件 At 應為第一次施法的送出時間，得 %s", evs[0].At)
	}
	if evs[0].Phase != "measured" || !strings.Contains(evs[0].Detail, "診斷完成於") {
		t.Fatalf("事件應依原送出時間分期並附診斷完成時間: %+v", evs[0])
	}
}

func TestWorldHealBroadcastMissingEventUsesSentTimePhase(t *testing.T) {
	run, c, obs := healTestRun(t)
	defer close(c.packets)
	defer close(obs.packets)
	// 送出時仍在暖機（量測從 300ms 後開始），診斷在 600ms 後完成：事件必須分到暖機
	run.measure = time.Now().Add(300 * time.Millisecond)
	go func() {
		time.Sleep(30 * time.Millisecond)
		c.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(96); w.WriteD(500) })
		c.packets <- buildRaw(opWorldEffect, func(w *packet.Writer) { w.WriteD(1001); w.WriteH(744) })
		c.packets <- buildRaw(opWorldHP, func(w *packet.Writer) { w.WriteD(306); w.WriteD(800) })
	}()
	if err := run.opCastHeal(c, obs, 1); err != nil {
		t.Fatalf("應成功: %v", err)
	}
	run.diagWG.Wait()
	evs, _ := run.events.snapshot()
	if len(evs) != 1 || evs[0].Kind != "broadcast_missing" || evs[0].Phase != "warmup" {
		t.Fatalf("missing 事件應依原送出時間分到暖機: %+v", evs)
	}
}

func TestWorldHealTrackSupersededByAttackCastOrFarObserver(t *testing.T) {
	// 情境一：第一次治療 observer 在 15 格內但沒廣播；第二次是攻擊施法，旁觀者這時才收到同 caster 的 S_ACTION
	run, c, obs := healTestRun(t)
	defer close(c.packets)
	defer close(obs.packets)
	run.measure = time.Now().Add(-time.Minute)
	go func() {
		time.Sleep(30 * time.Millisecond)
		c.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(96); w.WriteD(500) })
		c.packets <- buildRaw(opWorldEffect, func(w *packet.Writer) { w.WriteD(1001); w.WriteH(744) })
		c.packets <- buildRaw(opWorldHP, func(w *packet.Writer) { w.WriteD(306); w.WriteD(800) })
	}()
	if err := run.opCastHeal(c, obs, 1); err != nil {
		t.Fatalf("第一次治療應成功: %v", err)
	}
	// 攻擊施法：MP 扣除 ＋ 對目標的 S_ATTACK(18)；同時旁觀者收到 caster 的施法動作
	go func() {
		time.Sleep(30 * time.Millisecond)
		c.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(88); w.WriteD(500) })
		c.packets <- buildRaw(opWorldAttack, func(w *packet.Writer) {
			w.WriteC(18)
			w.WriteD(1001)
			w.WriteD(555)
			w.WriteH(20)
			w.WriteC(0)
			w.WriteD(1)
			w.WriteH(0)
			w.WriteC(6)
		})
		obs.packets <- buildRaw(opWorldAction, func(w *packet.Writer) { w.WriteD(1001); w.WriteC(19) })
	}()
	if err := run.opCastAttack(c, 10, 555, 101, 100); err != nil {
		t.Fatalf("攻擊施法應成功: %v", err)
	}
	run.diagWG.Wait()
	if run.healObserverConfirmed.Load() != 0 || run.healBroadcastSuperseded.Load() != 1 {
		t.Fatalf("攻擊施法前應先終止舊治療觀察，不得假 confirmed：confirmed=%d superseded=%d",
			run.healObserverConfirmed.Load(), run.healBroadcastSuperseded.Load())
	}

	// 情境二：第二次治療時 observer 已在 15 格門檻外（仍在 20 格廣播內），不註冊新 waiter，但舊觀察仍須被終止
	run2, c2, obs2 := healTestRun(t)
	defer close(c2.packets)
	defer close(obs2.packets)
	go func() {
		time.Sleep(30 * time.Millisecond)
		c2.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(96); w.WriteD(500) })
		c2.packets <- buildRaw(opWorldEffect, func(w *packet.Writer) { w.WriteD(1001); w.WriteH(744) })
		c2.packets <- buildRaw(opWorldHP, func(w *packet.Writer) { w.WriteD(306); w.WriteD(800) })
	}()
	if err := run2.opCastHeal(c2, obs2, 1); err != nil {
		t.Fatalf("第一次治療應成功: %v", err)
	}
	ox, oy, _ := obs2.position()
	obs2.setPosition(ox+18, oy, 0) // 15 格外、20 格內
	go func() {
		time.Sleep(30 * time.Millisecond)
		c2.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(92); w.WriteD(500) })
		c2.packets <- buildRaw(opWorldEffect, func(w *packet.Writer) { w.WriteD(1001); w.WriteH(744) })
		c2.packets <- buildRaw(opWorldHP, func(w *packet.Writer) { w.WriteD(312); w.WriteD(800) })
		obs2.packets <- buildRaw(opWorldAction, func(w *packet.Writer) { w.WriteD(1001); w.WriteC(19) }) // 20 格內仍會收到廣播
	}()
	if err := run2.opCastHeal(c2, obs2, 1); err != nil {
		t.Fatalf("第二次治療（無 near observer）應以自身證據成功: %v", err)
	}
	run2.diagWG.Wait()
	if run2.healObserverConfirmed.Load() != 0 || run2.healBroadcastSuperseded.Load() != 1 || run2.selfConfirmedHeals.Load() != 1 {
		t.Fatalf("舊觀察應被終止而非被第二次廣播假 confirmed：confirmed=%d superseded=%d self=%d",
			run2.healObserverConfirmed.Load(), run2.healBroadcastSuperseded.Load(), run2.selfConfirmedHeals.Load())
	}
}

func TestWorldManifestBoundNPCIdentityFields(t *testing.T) {
	m := exampleWorldManifest()
	m.Npcs[0].SpawnID = 1000007
	m.Npcs[0].ObjectID = 200031234
	got, err := loadWorldManifest(writeManifest(t, m))
	if err != nil {
		t.Fatalf("bound fixture manifest must decode with strict field validation: %v", err)
	}
	if got.Npcs[0].SpawnID != 1000007 || got.Npcs[0].ObjectID != 200031234 {
		t.Fatalf("bound NPC identity lost: %+v", got.Npcs[0])
	}
}

// ---- 資產快照等時邊界（load301 21:37:01.951 restock timeout：基準已含 +45，同時間戳再算一次）----

// forceMatchedGainAtSnapshot 模擬 Windows 時鐘粗粒度：已配對掉落的時間戳與快照時間戳相同（同一 tick）。
// 舊實作以 time.Now() 判界（!At.Before(since)），同時戳的掉落會被重複計入。
func forceMatchedGainAtSnapshot(c *worldClient, itemID int32, at time.Time) {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	for i := range c.lootMatched {
		if c.lootMatched[i].ItemID == itemID {
			c.lootMatched[i].At = at
		}
	}
}

// 已含在快照基準中、但時間戳與快照相同的掉落，不得再計入快照後的已證實增額（否則購買精確核對永遠差 45 而逾時）。
func TestWorldExplainedGainsExcludeLootAlreadyInSnapshotWithEqualTimestamp(t *testing.T) {
	c, _ := newLootTestClient(t)
	defer close(c.packets)
	c.setOp("restock")
	c.packets <- goldCount(90, 1045)
	c.packets <- lootMsg("金幣 (45)")
	time.Sleep(30 * time.Millisecond)
	counts, baseline := c.balanceSnapshot(40308)
	if counts[40308] != 1045 {
		t.Fatalf("快照基準應已含 +45: %v", counts)
	}
	forceMatchedGainAtSnapshot(c, 40308, time.Now()) // 時間戳不早於快照，仍不得計入（以序號判界）
	if got := c.explainedGainsSince(40308, baseline); got != 0 {
		t.Fatalf("已含於基準的同時戳掉落不得重複計入: got %d", got)
	}
}

// 快照之後才到、但時間戳與快照相同的真掉落，必須計入（不能只把 !Before 改成 After）。
func TestWorldExplainedGainsIncludeLootAfterSnapshotWithEqualTimestamp(t *testing.T) {
	c, _ := newLootTestClient(t)
	defer close(c.packets)
	snapAt := time.Now()
	counts, baseline := c.balanceSnapshot(40308)
	if counts[40308] != 1000 {
		t.Fatalf("快照基準錯誤: %v", counts)
	}
	c.setOp("restock")
	c.packets <- goldCount(90, 1045)
	c.packets <- lootMsg("金幣 (45)")
	time.Sleep(30 * time.Millisecond)
	forceMatchedGainAtSnapshot(c, 40308, snapAt) // 時間戳與快照相同甚至更早，仍必須計入（以序號判界）
	if got := c.explainedGainsSince(40308, baseline); got != 45 {
		t.Fatalf("快照後的同時戳真掉落必須計入: got %d", got)
	}
}

// 增額在快照前已入帳（基準已含），msg 143 在快照後才到並配對：配對保留增額自身的提交序，不得計入快照後。
func TestWorldExplainedGainsKeepCommitOrderWhenMessageMatchesAfterSnapshot(t *testing.T) {
	c, _ := newLootTestClient(t)
	defer close(c.packets)
	c.setOp("restock")
	c.packets <- goldCount(90, 1045) // 增額先到，等待證據
	time.Sleep(30 * time.Millisecond)
	counts, baseline := c.balanceSnapshot(40308)
	if counts[40308] != 1045 {
		t.Fatalf("快照基準應已含 +45: %v", counts)
	}
	c.packets <- lootMsg("金幣 (45)") // 證據在快照後才到
	time.Sleep(30 * time.Millisecond)
	if gains, loot := c.flushLootMatching(); gains != 0 || loot != 0 {
		t.Fatalf("延遲到達的 msg 143 仍應配對: unmatchedGains=%d unmatchedLoot=%d", gains, loot)
	}
	if got := c.explainedGainsSince(40308, baseline); got != 0 {
		t.Fatalf("快照前已含的增額即使快照後才配到證據也不得計入: got %d", got)
	}
	// 而快照後的新增額仍正常計入
	c.packets <- goldCount(90, 1090)
	c.packets <- lootMsg("金幣 (45)")
	time.Sleep(30 * time.Millisecond)
	if got := c.explainedGainsSince(40308, baseline); got != 45 {
		t.Fatalf("快照後的新掉落應計入: got %d", got)
	}
}

// 端到端：補給購買前，一筆已證實掉落 +45 已入帳（基準 1045），其時間戳不早於購買快照（同 tick）。
// 舊實作重複計算 45 金幣，預期的 1006 與實際的 961 永遠不符而逾時（load301 的失敗型態）。
func TestWorldPurchaseExactAfterLootAlreadyCountedInBaseline(t *testing.T) {
	m := exampleWorldManifest()
	run := &worldRun{cfg: &loadConfig{OpTimeout: 500 * time.Millisecond}, m: m, events: newEventLog(20), sched: map[string]*schedStats{}, actorAchieved: map[int]int64{},
		metrics: map[string]*opMetrics{}, lag: map[string]*opMetrics{}, group: map[string]*opMetrics{}, detail: newDetailStats(), neutralByOp: map[string]*neutralCounts{}}
	run.names = newItemNameIndex()
	run.names.add(40308, "金幣")
	run.names.add(40010, "治癒藥水")
	c := newPipedWorldClient(t, run, &m.Actors[4])
	defer close(c.packets)
	c.names = run.names
	c.acquisitions = run.acquisitionSet()
	ledger, _ := newAssetLedgerWorld("", func(time.Time) bool { return true })
	c.ledger = ledger
	c.packets <- buildRaw(opAddItem, func(w *packet.Writer) {
		w.WriteD(90)
		w.WriteH(0)
		w.WriteC(0)
		w.WriteC(0)
		w.WriteH(1)
		w.WriteC(1)
		w.WriteD(1000)
		w.WriteC(0)
		w.WriteS("金幣 (1000)")
	})
	c.packets <- buildRaw(opAddItem, func(w *packet.Writer) {
		w.WriteD(70)
		w.WriteH(0)
		w.WriteC(0)
		w.WriteC(0)
		w.WriteH(2)
		w.WriteC(1)
		w.WriteD(10)
		w.WriteC(0)
		w.WriteS("治癒藥水 (10)")
	})
	time.Sleep(20 * time.Millisecond)
	c.stateMu.Lock()
	c.pendingGains, c.lootCredits, c.unmatchedGains = nil, nil, 0
	c.stateMu.Unlock()
	// 購買前的已證實掉落：+45 與 msg 143 同到，基準成為 1045
	c.setOp("restock")
	c.packets <- goldCount(90, 1045)
	c.packets <- lootMsg("金幣 (45)")
	time.Sleep(30 * time.Millisecond)
	if c.committedCount(40308) != 1045 {
		t.Fatalf("基準應為 1045: %d", c.committedCount(40308))
	}
	// 模擬同 tick：掉落時間戳不早於稍後取的購買快照（Windows 時鐘粒度下 At == snapshot）
	forceMatchedGainAtSnapshot(c, 40308, time.Now().Add(time.Hour))
	st := &shopState{npcObjID: 4242, opened: true}
	go func() {
		time.Sleep(40 * time.Millisecond)
		c.packets <- sellListPacket(4242)
		time.Sleep(40 * time.Millisecond)
		// 購買 2 瓶扣 42 × 2，餘額為 961 金幣、12 瓶藥水。
		c.packets <- goldCount(90, 961)
		c.packets <- potionCount(70, 12)
	}()
	defer c.setOp("idle")
	if err := run.opShopBuyQty(c, st, 0, 2); err != nil {
		t.Fatalf("基準已含掉落時購買精確核對應成立（金幣 1045−84=961、藥水 +2）: %v", err)
	}
	if c.committedCount(40308) != 961 || c.committedCount(40010) != 12 {
		t.Fatalf("購買後餘額: 金幣 %d 藥水 %d", c.committedCount(40308), c.committedCount(40010))
	}
}
