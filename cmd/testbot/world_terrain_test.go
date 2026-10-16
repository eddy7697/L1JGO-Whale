package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/l1jgo/server/internal/net/packet"
)

// writeTerrainRoot 建立一個 runtime 根目錄：map_list.yaml 只有地圖 4（32000..32063），
// 地形以 CSV 寫出；blocked 內的格寫 0（完全不可通行、無視線），其餘 31（可走可射）。
func writeTerrainRoot(t *testing.T, blocked map[[2]int32]bool) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "data", "yaml"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "map"), 0o755); err != nil {
		t.Fatal(err)
	}
	yaml := "maps:\n  - {map_id: 4, name: terrain test, start_x: 32000, end_x: 32063, start_y: 32000, end_y: 32063}\n"
	if err := os.WriteFile(filepath.Join(root, "data", "yaml", "map_list.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	var sb strings.Builder
	for y := int32(32000); y <= 32063; y++ {
		cells := make([]string, 0, 64)
		for x := int32(32000); x <= 32063; x++ {
			if blocked[[2]int32{x, y}] {
				cells = append(cells, "0")
			} else {
				cells = append(cells, "31")
			}
		}
		sb.WriteString(strings.Join(cells, ","))
		sb.WriteString("\n")
	}
	if err := os.WriteFile(filepath.Join(root, "map", "4.txt"), []byte(sb.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestWorldTerrainMissingMapFailsClosed(t *testing.T) {
	m := exampleWorldManifest()
	// 空 root：沒有 map_list.yaml
	if _, err := loadWorldTerrain(t.TempDir(), m); err == nil {
		t.Fatal("缺 map_list.yaml 必須失敗，不得靜默退回無地形")
	}
	// 有 yaml 但缺 map/4.txt（LoadMapData 會靜默略過該圖）→ 仍須失敗
	root := writeTerrainRoot(t, nil)
	if err := os.Remove(filepath.Join(root, "map", "4.txt")); err != nil {
		t.Fatal(err)
	}
	_, err := loadWorldTerrain(root, m)
	if err == nil || !strings.Contains(err.Error(), "地形缺少地圖 4") {
		t.Fatalf("缺 tile 檔應明確失敗: %v", err)
	}
	// manifest 用到 yaml 沒列的圖
	root = writeTerrainRoot(t, nil)
	m2 := exampleWorldManifest()
	m2.Actors[1].MapID = 5
	if _, err := loadWorldTerrain(root, m2); err == nil || !strings.Contains(err.Error(), "地形缺少地圖 5") {
		t.Fatalf("manifest 引用未載入地圖應失敗: %v", err)
	}
	// 出生點在 tile 範圍外
	m3 := exampleWorldManifest()
	m3.Actors[0].X = 32100
	if _, err := loadWorldTerrain(root, m3); err == nil || !strings.Contains(err.Error(), "不在地圖 4 的 tile 範圍") {
		t.Fatalf("出生點超出 tile 範圍應失敗: %v", err)
	}
	// 未給 root：nil 地形、無錯（維持原行為）
	if tr, err := loadWorldTerrain("", m); err != nil || tr != nil {
		t.Fatalf("未給 root 應回 nil, nil: %v %v", tr, err)
	}
	if tr, err := loadWorldTerrain(root, m); err != nil || tr == nil {
		t.Fatalf("完整地形應載入成功: %v", err)
	}
}

func TestWorldTerrainTrueLOSBlock(t *testing.T) {
	// 自身 (32020,32020)，目標 (32022,32020)，中間 (32021,32020) 為牆：伺服器 glanceCheck 會判無視線
	root := writeTerrainRoot(t, map[[2]int32]bool{{32021, 32020}: true})
	tr, err := loadWorldTerrain(root, exampleWorldManifest())
	if err != nil {
		t.Fatal(err)
	}
	if tr.hasLOS(4, 32020, 32020, 32022, 32020) {
		t.Fatal("隔牆兩格應無視線")
	}
	if !tr.hasLOS(4, 32020, 32020, 32022, 32022) {
		t.Fatal("無牆的對角兩格應有視線")
	}
	if !tr.hasLOS(4, 32020, 32020, 32021, 32021) {
		t.Fatal("相鄰永遠有視線")
	}
	// 牆格不可走入，繞行格可走
	if tr.canStep(4, 32020, 32020, 2) {
		t.Fatal("朝牆走應不可通行")
	}
	if !tr.canStep(4, 32020, 32020, 3) {
		t.Fatal("往東南繞行應可通行")
	}
}

func TestWorldPickStepLegalDetourAndNoPath(t *testing.T) {
	// 牆在正東，目標在東 2 格：直走不可通行，應選對角繞行（距離 2→1，相鄰即有視線）
	root := writeTerrainRoot(t, map[[2]int32]bool{{32021, 32020}: true})
	tr, err := loadWorldTerrain(root, exampleWorldManifest())
	if err != nil {
		t.Fatal(err)
	}
	plan := stepPlan{mapID: 4, px: 32020, py: 32020, tx: 32022, ty: 32020, anchorX: 32020, anchorY: 32020, maxFromAnchor: chaseObserverMaxDist, wantLOS: true, terrain: tr}
	h, ok := pickStep(plan)
	if !ok || (h != 1 && h != 3) {
		t.Fatalf("應選東北／東南繞行一步，得 %d ok=%v", h, ok)
	}
	// 無地形：直走（headingToward），不再盲目重送已回彈的朝向
	plain := plan
	plain.terrain = nil
	if h, ok := pickStep(plain); !ok || h != 2 {
		t.Fatalf("無地形應直走東，得 %d ok=%v", h, ok)
	}
	plain.avoidMask = 1 << 2
	if h, ok := pickStep(plain); !ok || h == 2 {
		t.Fatalf("回彈遮罩後不得重送東，得 %d ok=%v", h, ok)
	}
	// 三面牆：東、東北、東南都不可走 → 沒有能縮短距離的合法步 → idle
	root = writeTerrainRoot(t, map[[2]int32]bool{{32021, 32020}: true, {32021, 32019}: true, {32021, 32021}: true})
	tr, err = loadWorldTerrain(root, exampleWorldManifest())
	if err != nil {
		t.Fatal(err)
	}
	plan.terrain = tr
	if h, ok := pickStep(plan); ok {
		t.Fatalf("無路時不得送出步伐，得 %d", h)
	}
	// observer 錨點：步後會離 observer 超過 14 格的方向不可選（移動證據必須仍由 observer 收到）
	far := stepPlan{mapID: 4, px: 32034, py: 32020, tx: 32040, ty: 32020, anchorX: 32020, anchorY: 32020, maxFromAnchor: chaseObserverMaxDist, wantLOS: true}
	if h, ok := pickStep(far); ok {
		t.Fatalf("超出 observer 範圍的步不可選，得 %d", h)
	}
	// 離出生點 4 格以上但 observer 就在旁邊：允許繼續追（原本的 4 格出生點半徑已移除）
	near := stepPlan{mapID: 4, px: 32026, py: 32020, tx: 32030, ty: 32020, anchorX: 32025, anchorY: 32020, maxFromAnchor: chaseObserverMaxDist, wantLOS: true}
	if h, ok := pickStep(near); !ok || h != 2 {
		t.Fatalf("observer 在旁時應可繼續朝東追，得 %d ok=%v", h, ok)
	}
}

// pveTestRun 建立 PvE actor（有 observer）與地形，怪物以 S_PUT_OBJECT 餵入可見物件。
func pveTestRun(t *testing.T, root string) (*worldRun, *worldClient, *worldClient, *actorState) {
	t.Helper()
	m := exampleWorldManifest()
	m.Skills.Attack = 10 // 正式 manifest 的攻擊技能（範例未填）
	tr, err := loadWorldTerrain(root, m)
	if err != nil {
		t.Fatal(err)
	}
	run := &worldRun{cfg: &loadConfig{OpTimeout: 300 * time.Millisecond}, m: m, events: newEventLog(50), sched: map[string]*schedStats{}, schedWarmup: map[string]*schedStats{}, actorAchieved: map[int]int64{},
		metrics: map[string]*opMetrics{}, lag: map[string]*opMetrics{}, group: map[string]*opMetrics{}, rejectedLag: map[string]*opMetrics{}, detail: newDetailStats(),
		neutralByOp: map[string]*neutralCounts{}, neutralWarmupByOp: map[string]*neutralCounts{}, terrain: tr}
	run.measure = time.Now().Add(-time.Minute)
	c := newPipedWorldClient(t, run, &m.Actors[0])
	obs := newPipedWorldClient(t, run, &m.Actors[1])
	obs.charID = 1002
	run.clients = []*worldClient{c, obs}
	c.packets <- buildRaw(opWorldHP, func(w *packet.Writer) { w.WriteD(800); w.WriteD(800) })
	c.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(100); w.WriteD(500) })
	time.Sleep(20 * time.Millisecond)
	// 藥水充足：不觸發補給分支
	c.mu.Lock()
	c.inv[20] = &invStack{ObjectID: 20, ItemID: m.Items.HealPotion, Name: "治癒藥水", Count: 60}
	c.mu.Unlock()
	st := run.newActorState(c)
	return run, c, obs, st
}

func contextWithTimeout(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func putMob(c *worldClient, id, x, y int32) {
	c.mu.Lock()
	c.objects[id] = seenObject{X: x, Y: y, Gfx: 56, Name: "$59"}
	c.mu.Unlock()
}

func TestWorldPveLOSBlockedCastBecomesDetourStep(t *testing.T) {
	// 牆在 (32021,32020)：怪在東 2 格，施法會被伺服器 msg 280 拒絕 → 預檢擋下，改走一步繞行
	root := writeTerrainRoot(t, map[[2]int32]bool{{32021, 32020}: true})
	run, c, obs, st := pveTestRun(t, root)
	defer close(c.packets)
	defer close(obs.packets)
	putMob(c, 555, 32022, 32020)
	st.lastMove = time.Now().Add(-time.Hour)
	go func() {
		time.Sleep(30 * time.Millisecond)
		// observer 收到移動廣播（任一方向皆接受）
		obs.packets <- buildRaw(opMoveObject, func(w *packet.Writer) { w.WriteD(1001); w.WriteH(32020); w.WriteH(32020); w.WriteC(3) })
	}()
	op, executed, err := run.pveStep(contextWithTimeout(t), c, st)
	if op != "move" || !executed || err != nil {
		t.Fatalf("無視線時應改走位而非施法: op=%s executed=%v err=%v", op, executed, err)
	}
	if run.losBlocked.Load() != 1 || run.stepBlocked.Load() != 0 {
		t.Fatalf("應記一次 LOS 預檢擋下: los=%d step=%d", run.losBlocked.Load(), run.stepBlocked.Load())
	}
	px, py, h := c.position()
	if (h != 1 && h != 3) || px != 32021 {
		t.Fatalf("應以合法繞行朝向走一步: (%d,%d) heading %d", px, py, h)
	}
	if c.sentTotal.Load() == 0 {
		t.Fatal("應有送出移動封包")
	}
	evs, _ := run.events.snapshot()
	var seen bool
	for _, e := range evs {
		if e.Kind == "los_blocked" && e.Phase == "measured" && strings.Contains(e.Detail, "目標 555") {
			seen = true
		}
	}
	if !seen {
		t.Fatalf("應留下含座標的 los_blocked 事件: %+v", evs)
	}
}

func TestWorldPveNoLegalStepIsIdleNotAttempt(t *testing.T) {
	// 東、東北、東南皆為牆：無法靠近 2 格外的怪 → idle（errNoAction），不送任何封包；連續 3 槽後避開該目標
	root := writeTerrainRoot(t, map[[2]int32]bool{{32021, 32020}: true, {32021, 32019}: true, {32021, 32021}: true})
	run, c, obs, st := pveTestRun(t, root)
	defer close(c.packets)
	defer close(obs.packets)
	putMob(c, 555, 32022, 32020)
	ctx := contextWithTimeout(t)
	for i := 0; i < 3; i++ {
		st.lastMove = time.Now().Add(-time.Hour)
		op, executed, err := run.pveStep(ctx, c, st)
		if op != "move" || executed || !errors.Is(err, errNoAction) {
			t.Fatalf("第 %d 槽無合法步應 idle: op=%s executed=%v err=%v", i, op, executed, err)
		}
	}
	if c.sentTotal.Load() != 0 {
		t.Fatal("無合法步不得送出封包")
	}
	if run.losBlocked.Load() != 3 || run.stepBlocked.Load() != 3 {
		t.Fatalf("應記 3 次 LOS 預檢與 3 次無合法步: los=%d step=%d", run.losBlocked.Load(), run.stepBlocked.Load())
	}
	if st.targetID != 0 || st.avoidTargets[555].IsZero() {
		t.Fatalf("連續 3 槽無合法步應避開目標: target=%d avoid=%v", st.targetID, st.avoidTargets)
	}
	// 無怪可打：pve_idle
	if op, executed, _ := run.pveStep(ctx, c, st); op != "pve_idle" || executed {
		t.Fatalf("避開後無其他目標應 pve_idle: %s %v", op, executed)
	}
}

func TestWorldPveReboundNotRetriedBlindly(t *testing.T) {
	// 無地形（伺服器裁決）：怪在東 4 格，第一步朝東被回彈（S_PUT_OBJECT 自身原座標）→ 下一槽不得再送東
	run, c, obs, st := pveTestRun(t, "")
	defer close(c.packets)
	defer close(obs.packets)
	putMob(c, 555, 32024, 32020)
	ctx := contextWithTimeout(t)
	rebound := func() {
		time.Sleep(30 * time.Millisecond)
		c.packets <- buildRaw(opPutObject, func(w *packet.Writer) {
			w.WriteH(32020)
			w.WriteH(32020)
			w.WriteD(1001)
			w.WriteH(0)
			w.WriteC(0)
			w.WriteC(2)
			w.WriteH(0)
			w.WriteH(0)
			w.WriteD(0)
			w.WriteS("t")
		})
	}
	st.lastMove = time.Now().Add(-time.Hour)
	go rebound()
	op, executed, err := run.pveStep(ctx, c, st)
	if op != "move" || !executed || !errors.Is(err, errMoveRejected) {
		t.Fatalf("第一步應被回彈且如實計 rejected: %s %v %v", op, executed, err)
	}
	if st.reboundMask != 1<<2 || st.reboundStreak != 1 {
		t.Fatalf("回彈後應遮罩朝東: mask=%08b streak=%d", st.reboundMask, st.reboundStreak)
	}
	if run.rejected.Load() != 1 {
		t.Fatalf("回彈仍須計 rejected: %d", run.rejected.Load())
	}
	// 第二槽：應改送非東的朝向（東北／東南），observer 確認
	st.lastMove = time.Now().Add(-time.Hour)
	go func() {
		time.Sleep(30 * time.Millisecond)
		obs.packets <- buildRaw(opMoveObject, func(w *packet.Writer) { w.WriteD(1001); w.WriteH(32020); w.WriteH(32020); w.WriteC(1) })
	}()
	op, executed, err = run.pveStep(ctx, c, st)
	if op != "move" || !executed || err != nil {
		t.Fatalf("第二步應改朝向成功: %s %v %v", op, executed, err)
	}
	if _, _, h := c.position(); h == 2 {
		t.Fatal("回彈後不得盲目重送同一朝向")
	}
	if st.reboundMask != 0 || st.reboundStreak != 0 {
		t.Fatalf("成功一步後應清空回彈狀態: mask=%08b streak=%d", st.reboundMask, st.reboundStreak)
	}
	// 連續 3 次回彈 → 避開目標
	c.setPosition(32020, 32020, 2)
	for i := 0; i < 3; i++ {
		st.lastMove = time.Now().Add(-time.Hour)
		go rebound()
		if _, _, err := run.pveStep(ctx, c, st); !errors.Is(err, errMoveRejected) {
			t.Fatalf("第 %d 次回彈: %v", i, err)
		}
	}
	if st.targetID != 0 || st.avoidTargets[555].IsZero() {
		t.Fatalf("連續 3 次回彈應避開目標: target=%d", st.targetID)
	}
	if run.rejected.Load() != 4 {
		t.Fatalf("每次回彈都如實計 rejected: %d", run.rejected.Load())
	}
}

func TestWorldPveTargetMovedAfterCooldownIsNotCast(t *testing.T) {
	// 冷卻等待期間目標從 2 格（有視線）移到 3 格：重讀座標後不施法、不計 attempt，lastCast 不被消耗
	run, c, obs, st := pveTestRun(t, writeTerrainRoot(t, nil))
	defer close(c.packets)
	defer close(obs.packets)
	putMob(c, 555, 32022, 32020)
	st.lastCast = time.Now().Add(-time.Duration(run.m.Pace.CastIntervalMS)*time.Millisecond + 80*time.Millisecond)
	before := st.lastCast
	go func() {
		time.Sleep(20 * time.Millisecond)
		c.packets <- buildRaw(opMoveObject, func(w *packet.Writer) { w.WriteD(555); w.WriteH(32022); w.WriteH(32020); w.WriteC(2) }) // 起點＋朝東 → (32023,32020)
	}()
	op, executed, err := run.pveStep(contextWithTimeout(t), c, st)
	if op != "cast_attack" || executed || err != nil {
		t.Fatalf("目標移出施法距離後不得施法: %s %v %v", op, executed, err)
	}
	if c.sentTotal.Load() != 0 {
		t.Fatal("不得送出施法封包")
	}
	if !st.lastCast.Equal(before) {
		t.Fatal("未施法時不應消耗施法冷卻")
	}
	// 冷卻期間目標移到隔牆的 2 格：同樣擋下並計 LOS 預檢
	run2, c2, obs2, st2 := pveTestRun(t, writeTerrainRoot(t, map[[2]int32]bool{{32021, 32020}: true}))
	defer close(c2.packets)
	defer close(obs2.packets)
	putMob(c2, 555, 32021, 32021) // 原本相鄰
	st2.lastCast = time.Now().Add(-time.Duration(run2.m.Pace.CastIntervalMS)*time.Millisecond + 80*time.Millisecond)
	go func() {
		time.Sleep(20 * time.Millisecond)
		c2.packets <- buildRaw(opMoveObject, func(w *packet.Writer) { w.WriteD(555); w.WriteH(32021); w.WriteH(32021); w.WriteC(1) }) // 起點＋東北 → (32022,32020)
	}()
	op, executed, _ = run2.pveStep(contextWithTimeout(t), c2, st2)
	if op != "cast_attack" || executed || c2.sentTotal.Load() != 0 || run2.losBlocked.Load() != 1 {
		t.Fatalf("冷卻後隔牆目標不得施法且應計 LOS 預檢: %s %v sent=%d los=%d", op, executed, c2.sentTotal.Load(), run2.losBlocked.Load())
	}
}

func TestWorldPveCastRejectedLeavesCoordinateDiagnostic(t *testing.T) {
	// 地形說有視線但伺服器仍回 msg 280：如實計 rejected、避開目標並留下含座標與本地 LOS 的診斷
	run, c, obs, st := pveTestRun(t, writeTerrainRoot(t, nil))
	defer close(c.packets)
	defer close(obs.packets)
	putMob(c, 555, 32022, 32020)
	go func() {
		time.Sleep(30 * time.Millisecond)
		c.packets <- buildRaw(opMessageCode, func(w *packet.Writer) { w.WriteH(msgCastFailWorld); w.WriteC(0) })
	}()
	op, executed, err := run.pveStep(contextWithTimeout(t), c, st)
	if op != "cast_attack" || !executed || !errors.Is(err, errRejected) {
		t.Fatalf("伺服器拒絕應如實計 rejected: %s %v %v", op, executed, err)
	}
	if run.rejected.Load() != 1 || st.avoidTargets[555].IsZero() {
		t.Fatal("拒絕應計 rejected 並避開目標")
	}
	evs, _ := run.events.snapshot()
	var detail string
	for _, e := range evs {
		if e.Kind == "rejected_detail" {
			detail = e.Detail
		}
	}
	if !strings.Contains(detail, "自身(32020,32020) 目標(32022,32020)") || !strings.Contains(detail, "本地LOS=true") {
		t.Fatalf("應留下座標與本地 LOS 診斷: %q (%d events)", detail, len(evs))
	}
}

func TestWorldPveChaseRereadsTargetAfterMoveCooldown(t *testing.T) {
	// 冷卻開始時怪在東 4 格；等待期間怪移到北 3 格 → 重讀後朝北走，而非照舊朝東
	run, c, obs, st := pveTestRun(t, writeTerrainRoot(t, nil))
	defer close(c.packets)
	defer close(obs.packets)
	putMob(c, 555, 32024, 32020)
	st.lastMove = time.Now().Add(-time.Duration(run.m.Pace.MoveStepMS)*time.Millisecond + 80*time.Millisecond)
	go func() {
		time.Sleep(20 * time.Millisecond)
		c.packets <- buildRaw(opMoveObject, func(w *packet.Writer) { w.WriteD(555); w.WriteH(32020); w.WriteH(32018); w.WriteC(0) }) // → (32020,32017)
		time.Sleep(120 * time.Millisecond)
		obs.packets <- buildRaw(opMoveObject, func(w *packet.Writer) { w.WriteD(1001); w.WriteH(32020); w.WriteH(32020); w.WriteC(0) })
	}()
	op, executed, err := run.pveStep(contextWithTimeout(t), c, st)
	if op != "move" || !executed || err != nil {
		t.Fatalf("應以新座標走一步: %s %v %v", op, executed, err)
	}
	if px, py, h := c.position(); h != 0 || px != 32020 || py != 32019 {
		t.Fatalf("冷卻後應朝北（新目標位置）而非舊的東: (%d,%d) heading %d", px, py, h)
	}
	// 冷卻期間怪走到相鄰：不走位、不送封包
	run2, c2, obs2, st2 := pveTestRun(t, "")
	defer close(c2.packets)
	defer close(obs2.packets)
	putMob(c2, 555, 32024, 32020)
	st2.lastMove = time.Now().Add(-time.Duration(run2.m.Pace.MoveStepMS)*time.Millisecond + 80*time.Millisecond)
	go func() {
		time.Sleep(20 * time.Millisecond)
		c2.packets <- buildRaw(opMoveObject, func(w *packet.Writer) { w.WriteD(555); w.WriteH(32022); w.WriteH(32020); w.WriteC(6) }) // → (32021,32020)
	}()
	op, executed, err = run2.pveStep(contextWithTimeout(t), c2, st2)
	if op != "move" || executed || err != nil || c2.sentTotal.Load() != 0 {
		t.Fatalf("怪已相鄰時不應踩無效步: %s %v %v sent=%d", op, executed, err, c2.sentTotal.Load())
	}
}

func TestWorldTerrainDiagnosticsKeepMeasuredRejectionsAfterWarmupFlood(t *testing.T) {
	run, c, obs, _ := pveTestRun(t, "")
	defer close(c.packets)
	defer close(obs.packets)
	run.events = newEventLog(preflightEventCap*4 + 10)
	run.measure = time.Now().Add(time.Hour)
	for i := 0; i <= preflightEventCap; i++ {
		run.countPreflight(c, "cast_attack", "los_blocked", &run.losBlocked, &run.losBlockedWarmup, "warmup wall")
		run.noteCastRejected(c, 555, 32020, 32020, 32022, 32020, errRejected)
	}
	run.measure = time.Now().Add(-time.Hour)
	for i := 0; i <= preflightEventCap; i++ {
		run.countPreflight(c, "cast_attack", "los_blocked", &run.losBlocked, &run.losBlockedWarmup, "measured wall")
	}
	run.noteCastRejected(c, 777, 32020, 32020, 32022, 32020, errRejected)
	events, dropped := run.events.snapshot()
	counts := map[string]int{}
	for _, e := range events {
		counts[e.Phase+":"+e.Kind]++
		if e.Phase == "measured" && e.Kind == "rejected_detail" && !strings.Contains(e.Detail, "777") {
			t.Fatalf("measured rejection lost its target evidence: %+v", e)
		}
	}
	if dropped != 0 || counts["warmup:los_blocked"] != preflightEventCap || counts["warmup:rejected_detail"] != preflightEventCap || counts["measured:los_blocked"] != preflightEventCap || counts["measured:rejected_detail"] != 1 {
		t.Fatalf("warmup or preflight consumed rejection diagnostics: counts=%v dropped=%d", counts, dropped)
	}
	if run.losBlocked.Load() != preflightEventCap+1 || run.losBlockedWarmup.Load() != preflightEventCap+1 {
		t.Fatal("diagnostic limits must not truncate preflight totals")
	}
}

func TestWorldAttackCastRequiresOwnCasterAndTargetProof(t *testing.T) {
	run, c, obs, _ := pveTestRun(t, "")
	defer close(c.packets)
	defer close(obs.packets)
	run.cfg.OpTimeout = time.Second
	done := make(chan error, 1)
	go func() { done <- run.opCastAttack(c, 10, 555, 32022, 32020) }()
	deadline := time.Now().Add(time.Second)
	for c.sentTotal.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if c.sentTotal.Load() == 0 {
		t.Fatal("cast request was not sent")
	}
	c.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(90); w.WriteD(500) })
	// A target-only effect has no caster identity. A second player's action is also not our completion.
	c.packets <- buildRaw(opWorldEffect, func(w *packet.Writer) { w.WriteD(555); w.WriteH(1) })
	c.packets <- buildRaw(opWorldAttack, func(w *packet.Writer) { w.WriteC(18); w.WriteD(1002); w.WriteD(555); w.WriteH(1) })
	select {
	case err := <-done:
		t.Fatalf("unattributed or another caster's effect completed our cast: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	c.packets <- buildRaw(opWorldAttack, func(w *packet.Writer) { w.WriteC(18); w.WriteD(c.charID); w.WriteD(555); w.WriteH(1) })
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("own authoritative attack must complete the cast: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("own authoritative attack was not recognized")
	}
}

func TestWorldPveUnreachableTargetIsAttributedIdleNotStale(t *testing.T) {
	// observer 在 (32022,32020)；怪在 (32040,32020)：離 observer 18 > 14+2 → 不選、不避開、不計 stale，記 no_reachable_target
	run, c, obs, st := pveTestRun(t, "")
	defer close(c.packets)
	defer close(obs.packets)
	putMob(c, 555, 32040, 32020)
	ctx := contextWithTimeout(t)
	for i := 0; i < 3; i++ {
		st.lastMove = time.Now().Add(-time.Hour)
		op, executed, err := run.pveStep(ctx, c, st)
		if op != "pve_idle" || executed || err != nil {
			t.Fatalf("不可達目標應為 pve_idle: %s %v %v", op, executed, err)
		}
	}
	if c.sentTotal.Load() != 0 || st.targetID != 0 || len(st.avoidTargets) != 0 || st.stepBlockedStreak != 0 {
		t.Fatalf("不可達目標不得送封包／鎖定／避開／計無步: sent=%d target=%d avoid=%v streak=%d", c.sentTotal.Load(), st.targetID, st.avoidTargets, st.stepBlockedStreak)
	}
	if run.noReachableTarget.Load() != 3 || run.stepBlocked.Load() != 0 {
		t.Fatalf("應記 3 次 no_reachable_target 且不計 step_blocked: %d %d", run.noReachableTarget.Load(), run.stepBlocked.Load())
	}
	evs, _ := run.events.snapshot()
	var seen int
	for _, e := range evs {
		if e.Kind == "no_reachable_target" {
			seen++
		}
		if e.Kind == "stale_target" {
			t.Fatalf("不可達目標不得記 stale_target: %+v", e)
		}
	}
	if seen != 3 {
		t.Fatalf("應留下 3 筆 no_reachable_target 事件: %d", seen)
	}
	// 怪晃回 observer 範圍內 (32030,32020)：下一槽鎖定並朝東走一步（observer 確認）
	c.packets <- buildRaw(opMoveObject, func(w *packet.Writer) { w.WriteD(555); w.WriteH(32031); w.WriteH(32020); w.WriteC(6) }) // → (32030,32020)
	time.Sleep(20 * time.Millisecond)
	st.lastMove = time.Now().Add(-time.Hour)
	go func() {
		time.Sleep(30 * time.Millisecond)
		obs.packets <- buildRaw(opMoveObject, func(w *packet.Writer) { w.WriteD(1001); w.WriteH(32020); w.WriteH(32020); w.WriteC(2) })
	}()
	op, executed, err := run.pveStep(ctx, c, st)
	if op != "move" || !executed || err != nil || st.targetID != 555 {
		t.Fatalf("目標回到可達範圍應開始追: %s %v %v target=%d", op, executed, err, st.targetID)
	}
}

func TestWorldPveChaseBeyondOldHomeRadiusWhenObserverNear(t *testing.T) {
	// bot 已在出生點東 4 格 (32024,32020)，observer 跟在 (32023,32020)，怪在 (32030,32020)：
	// 舊的 4 格出生點半徑會卡住；現在以 observer 為錨應可再往東走
	run, c, obs, st := pveTestRun(t, writeTerrainRoot(t, nil))
	defer close(c.packets)
	defer close(obs.packets)
	c.setPosition(32024, 32020, 2)
	obs.setPosition(32023, 32020, 2)
	putMob(c, 555, 32030, 32020)
	st.lastMove = time.Now().Add(-time.Hour)
	go func() {
		time.Sleep(30 * time.Millisecond)
		obs.packets <- buildRaw(opMoveObject, func(w *packet.Writer) { w.WriteD(1001); w.WriteH(32024); w.WriteH(32020); w.WriteC(2) })
	}()
	op, executed, err := run.pveStep(contextWithTimeout(t), c, st)
	if op != "move" || !executed || err != nil {
		t.Fatalf("observer 在旁應可越過舊的 4 格半徑追怪: %s %v %v", op, executed, err)
	}
	if px, _, h := c.position(); px != 32025 || h != 2 {
		t.Fatalf("應朝東走一步到 32025: px=%d heading=%d", px, h)
	}
	if st.needsHomeRecovery {
		t.Fatal("不得再因離出生點超過 4 格而排程回家")
	}
	// observer 走遠到 (32010,32020)：怪離 observer 20 > 14+2 → 鎖定解除（不避開）、idle 歸因 no_reachable_target，不送封包
	obs.setPosition(32010, 32020, 6)
	st.lastMove = time.Now().Add(-time.Hour)
	sent := c.sentTotal.Load()
	op, executed, err = run.pveStep(contextWithTimeout(t), c, st)
	if op != "pve_idle" || executed || err != nil || c.sentTotal.Load() != sent {
		t.Fatalf("observer 走遠後目標不可達應 idle 不送: %s %v %v", op, executed, err)
	}
	if st.targetID != 0 || len(st.avoidTargets) != 0 || run.noReachableTarget.Load() != 1 {
		t.Fatalf("應解除鎖定且不避開、記 no_reachable_target: target=%d avoid=%v n=%d", st.targetID, st.avoidTargets, run.noReachableTarget.Load())
	}
}

// sentFrame 是測試端從 net.Pipe 另一端擷取到的一個明文客戶端封包（測試 client 沒有 cipher）。
type sentFrame struct {
	opcode  byte
	payload []byte
}

var sentCaptures sync.Map // *worldClient → *sentCapture

type sentCapture struct {
	mu     sync.Mutex
	frames []sentFrame
}

// newCapturingPipedWorldClient 同 newPipedWorldClient，但保留送出的封包供斷言實際目標 objectID。
func newCapturingPipedWorldClient(t *testing.T, run *worldRun, actor *worldActor) *worldClient {
	t.Helper()
	c := newTestWorldClient(t, nil)
	c.actor = actor
	c.charName = "t"
	server, client := net.Pipe()
	c.conn = client
	rec := &sentCapture{}
	sentCaptures.Store(c, rec)
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := server.Read(buf)
			if err != nil {
				return
			}
			// 每次 Write 是一個完整 frame：[H len][C opcode][payload]
			if n >= 3 {
				f := sentFrame{opcode: buf[2], payload: append([]byte(nil), buf[3:n]...)}
				rec.mu.Lock()
				rec.frames = append(rec.frames, f)
				rec.mu.Unlock()
			}
		}
	}()
	t.Cleanup(func() { server.Close(); client.Close(); sentCaptures.Delete(c) })
	c.stateMu.Lock()
	c.mapID = actor.MapID
	c.stateMu.Unlock()
	c.setPosition(actor.X, actor.Y, actor.Heading)
	return c
}

// sentTargets 回傳指定 opcode 的所有封包第一個 D 欄位（NPC 對話／動作／C_Result 的 objectID）。
func sentTargets(c *worldClient, opcode byte) []int32 {
	v, ok := sentCaptures.Load(c)
	if !ok {
		return nil
	}
	rec := v.(*sentCapture)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	var ids []int32
	for _, f := range rec.frames {
		if f.opcode == opcode && len(f.payload) >= 4 {
			ids = append(ids, int32(binary.LittleEndian.Uint32(f.payload[:4])))
		}
	}
	return ids
}

// restockTestRun：PvE actor 的補給情境（藥水 5 瓶低於門檻、金幣充足），商人 A 在 manifest 座標、B 為鄰近同 gfx 商人。
func restockTestRun(t *testing.T) (*worldRun, *worldClient, *actorState, worldNpc) {
	t.Helper()
	m := exampleWorldManifest()
	m.Items.RestockBelow, m.Items.RestockTo, m.Items.RestockBatch = 20, 60, 20
	a := &m.Actors[0]
	a.ShopNpc = 0 // npcs[0] merchant gfx 118 at (32030,32040)
	run := &worldRun{cfg: &loadConfig{OpTimeout: 300 * time.Millisecond}, m: m, events: newEventLog(50), sched: map[string]*schedStats{}, schedWarmup: map[string]*schedStats{}, actorAchieved: map[int]int64{},
		metrics: map[string]*opMetrics{}, lag: map[string]*opMetrics{}, group: map[string]*opMetrics{}, rejectedLag: map[string]*opMetrics{}, detail: newDetailStats(),
		neutralByOp: map[string]*neutralCounts{}, neutralWarmupByOp: map[string]*neutralCounts{}}
	run.measure = time.Now().Add(-time.Minute)
	c := newCapturingPipedWorldClient(t, run, a)
	run.names = c.names
	run.clients = []*worldClient{c}
	addStack := func(objID int32, count int32, name string) {
		c.packets <- buildRaw(opAddItem, func(w *packet.Writer) {
			w.WriteD(objID)
			w.WriteH(0)
			w.WriteC(0)
			w.WriteC(0)
			w.WriteH(1)
			w.WriteC(1)
			w.WriteD(count)
			w.WriteC(0)
			w.WriteS(name)
		})
	}
	addStack(70, 5, "治癒藥水 (5)")
	addStack(72, 100000, "金幣 (100000)")
	time.Sleep(20 * time.Millisecond)
	c.mu.Lock()
	c.objects[4242] = seenObject{X: 32030, Y: 32040, Gfx: 118, Name: "$1732"} // A：manifest 座標
	c.objects[4343] = seenObject{X: 32036, Y: 32040, Gfx: 118, Name: "$1732"} // B：鄰近同 gfx 商人
	c.mu.Unlock()
	return run, c, run.newActorState(c), m.Npcs[0]
}

func TestWorldResolveNpcUsesExactManifestCoordinates(t *testing.T) {
	run, c, _, npc := restockTestRun(t)
	defer close(c.packets)
	// 舊實作的「最近」是以上一次自身 PutObject 落點（b.x/b.y）算的；把它放到 B 旁邊重現歧義
	c.botClient.x, c.botClient.y = 32036, 32041
	if id := c.nearestNpcByGfx(118); id != 4343 {
		t.Fatalf("前置：最近同 gfx 應是 B=4343，得 %d", id)
	}
	id, err := run.resolveNpc(c, npc)
	if err != nil || id != 4242 {
		t.Fatalf("應以 manifest 座標精確解析到 A=4242: %d %v", id, err)
	}
	// 座標不符就不猜
	npc.X = 32031
	if _, err := run.resolveNpc(c, npc); err == nil {
		t.Fatal("座標不符時不得退回最近者")
	}
}

func TestWorldRestockRevalidatesCachedNpcBeforeBuy(t *testing.T) {
	// 快取的是 B（4343，座標 ≠ manifest）；bot 站在 (32030,32038)，對 manifest 商人 A 的 y 差 2 可補給。
	// 送出前驗證必須把目標換成 A：以實際擷取的 C_DIALOG 目標 objectID 證明，而不是看 st.restock
	// （對話不會有回應 → 真逾時，restockPotions 既有的逾時作廢 st.restock 行為要保留）。
	run, c, st, npc := restockTestRun(t)
	defer close(c.packets)
	c.setPosition(32030, 32038, 0)
	st.restock = &shopState{npcObjID: 4343, opened: true}
	op, done, err := run.restockPotions(c, st)
	if op != "restock" || !done || !errors.Is(err, errTimeout) {
		t.Fatalf("應進入補給並因對話無回應而真逾時: %s %v %v", op, done, err)
	}
	if st.restock != nil {
		t.Fatalf("逾時後既有行為應作廢對話狀態: %+v", st.restock)
	}
	if got := sentTargets(c, packet.C_OPCODE_DIALOG); len(got) != 1 || got[0] != 4242 {
		t.Fatalf("實際送出的對話目標應只有 A=4242，得 %v", got)
	}
	if got := sentTargets(c, packet.C_OPCODE_HACTION); len(got) != 0 {
		t.Fatalf("對話未成功前不得送出 buy 動作: %v", got)
	}
	if run.npcStale.Load() != 1 {
		t.Fatalf("應記一次 npc_stale: %d", run.npcStale.Load())
	}
	if !strings.Contains(err.Error(), "npc objID 4242") {
		t.Fatalf("對話逾時診斷應含實際目標 objID: %v", err)
	}
	evs, _ := run.events.snapshot()
	var stale bool
	for _, e := range evs {
		if e.Kind == "npc_stale" && strings.Contains(e.Detail, "objID 4343") && strings.Contains(e.Detail, "≠ manifest") {
			stale = true
		}
	}
	if !stale {
		t.Fatalf("應留下含 objID 與座標不符的 npc_stale 事件: %+v", evs)
	}
	// 正確 NPC（座標符合）但自身超距：由距離規則拒絕（restockPotions 的 manifest 座標檢查會先攔下同一情況，故直接驗證 verifyNpcTarget）
	c.setPosition(32030, 32034, 0)
	if verr := run.verifyNpcTarget(c, &shopState{npcObjID: 4242}, npc); verr == nil || !errors.Is(verr, errNpcStale) || !strings.Contains(verr.Error(), "超過 5 格") {
		t.Fatalf("正確 NPC 但自身超過 5 格應以距離規則拒絕: %v", verr)
	}
	c.setPosition(32030, 32038, 0)
	if verr := run.verifyNpcTarget(c, &shopState{npcObjID: 4242}, npc); verr != nil {
		t.Fatalf("正確 NPC 且在範圍內應通過: %v", verr)
	}
}

func TestWorldRestockStaleNpcNotVisibleIsIdleNotTimeout(t *testing.T) {
	// S_WORLD 後物件表清空：快取 objID 不在視野、A 也尚未重建 → 不送封包、errNoAction，不產生逾時
	run, c, st, _ := restockTestRun(t)
	defer close(c.packets)
	c.setPosition(32030, 32038, 0)
	st.restock = &shopState{npcObjID: 4343, opened: true}
	c.mu.Lock()
	delete(c.objects, 4242)
	delete(c.objects, 4343)
	c.mu.Unlock()
	sent := c.sentTotal.Load()
	op, done, err := run.restockPotions(c, st)
	if op != "restock" || !done || !errors.Is(err, errNoAction) || c.sentTotal.Load() != sent || st.restock != nil {
		t.Fatalf("商人不在視野應無動作且不送封包: %s %v %v sent=%d restock=%v", op, done, err, c.sentTotal.Load()-sent, st.restock)
	}
	// 地圖不同（同座標）：同樣不送
	run2, c2, st2, _ := restockTestRun(t)
	defer close(c2.packets)
	c2.setPosition(32030, 32038, 0)
	c2.stateMu.Lock()
	c2.mapID = 5
	c2.stateMu.Unlock()
	st2.restock = &shopState{npcObjID: 4242, opened: true}
	sent = c2.sentTotal.Load()
	// manifest 座標檢查先以地圖不同觸發回家流程（既有行為）；若 bot 無卷軸則記資源事件，兩者都不得送 buy
	op, done, _ = run2.restockPotions(c2, st2)
	if op != "restock" || !done || c2.sentTotal.Load() != sent {
		t.Fatalf("地圖不同不得送 buy: %s %v sent=%d", op, done, c2.sentTotal.Load()-sent)
	}
}

func TestWorldRestockDeathDuringWaitIsInterruptedNotTimeout(t *testing.T) {
	// 清單等待中收到自身死亡：即時判 interrupted（不計成功、不計 timeout），帳本不動；
	// 等待結束後才死不會改判：第二段先逾時再死，仍是 timeout。
	run, c, st, _ := restockTestRun(t)
	defer close(c.packets)
	c.setPosition(32030, 32038, 0)
	st.restock = &shopState{npcObjID: 4242, opened: true}
	go func() {
		time.Sleep(60 * time.Millisecond)
		c.packets <- buildRaw(opWorldAction, func(w *packet.Writer) { w.WriteD(1001); w.WriteC(actionCodeDie) })
	}()
	started := time.Now()
	op, done, err := run.restockPotions(c, st)
	if op != "restock" || !done || !errors.Is(err, errInterrupted) {
		t.Fatalf("等待中死亡應為 interrupted: %s %v %v", op, done, err)
	}
	if elapsed := time.Since(started); elapsed > 250*time.Millisecond {
		t.Fatalf("應在觀測到死亡時立刻結束而非等逾時: %v", elapsed)
	}
	if run.interrupted.Load() != 1 || run.restocks.Load() != 0 {
		t.Fatalf("應計 interrupted 且不計補給成功: interrupted=%d restocks=%d", run.interrupted.Load(), run.restocks.Load())
	}
	m, _ := run.neutralSnapshot()
	if m["restock"].Interrupted != 1 {
		t.Fatalf("量測期中性分類應記 restock interrupted: %+v", m["restock"])
	}
	// 第二段：不死、清單不來 → 真逾時，之後才死也不改判
	run2, c2, st2, _ := restockTestRun(t)
	defer close(c2.packets)
	c2.setPosition(32030, 32038, 0)
	st2.restock = &shopState{npcObjID: 4242, opened: true}
	_, _, err = run2.restockPotions(c2, st2)
	if !errors.Is(err, errTimeout) || !strings.Contains(err.Error(), "npc objID 4242") {
		t.Fatalf("清單不來應為真逾時並含目標診斷: %v", err)
	}
	c2.packets <- buildRaw(opWorldAction, func(w *packet.Writer) { w.WriteD(1001); w.WriteC(actionCodeDie) })
	time.Sleep(20 * time.Millisecond)
	if run2.interrupted.Load() != 0 {
		t.Fatal("逾時後才死亡不得改判 interrupted")
	}
}

// groundItemPacket：伺服器 SendDropItem 格式的地面物 S_PUT_OBJECT。
func groundItemPacket(id, x, y int32, name string) *ReceivedPacket {
	return buildRaw(opPutObject, func(w *packet.Writer) {
		w.WriteH(uint16(x))
		w.WriteH(uint16(y))
		w.WriteD(id)
		w.WriteH(0)
		w.WriteC(0)
		w.WriteC(0)
		w.WriteC(0)
		w.WriteC(0)
		w.WriteD(1)
		w.WriteH(0)
		w.WriteS(name)
		w.WriteS("")
		w.WriteC(0)
		w.WriteD(0)
		w.WriteS("")
	})
}

func worldItemCountPacket(objID, count int32, name string) *ReceivedPacket {
	return buildRaw(opItemCount, func(w *packet.Writer) { w.WriteD(objID); w.WriteS(name); w.WriteD(count) })
}

// dropPickupTestRun：PvE actor 持 60 瓶藥水（objID 20），站在 (32020,32020)。
func dropPickupTestRun(t *testing.T) (*worldRun, *worldClient) {
	t.Helper()
	run, c, _, _ := restockTestRun(t)
	c.packets <- buildRaw(opAddItem, func(w *packet.Writer) {
		w.WriteD(20)
		w.WriteH(0)
		w.WriteC(0)
		w.WriteC(0)
		w.WriteH(1)
		w.WriteC(1)
		w.WriteD(60)
		w.WriteC(0)
		w.WriteS("治癒藥水 (60)")
	})
	c.packets <- buildRaw(opRemoveItem, func(w *packet.Writer) { w.WriteD(70) }) // 移除 5 瓶那疊，只剩 objID 20
	time.Sleep(20 * time.Millisecond)
	return run, c
}

func TestWorldDropPickupIgnoresNeighbourGroundBeforeOwnDecrement(t *testing.T) {
	// 兩人同格同時丟：本角色的 handler 排在後面 → 先收到鄰人的地面物 9002，再收到自己 stack 20 的 60→59，最後才是自己的 9001。
	// 必須撿 9001；若誤選 9002（舊實作）就不會有 9001 的移除與數量回復 → 逾時。
	run, c := dropPickupTestRun(t)
	defer close(c.packets)
	go func() {
		time.Sleep(30 * time.Millisecond)
		c.packets <- groundItemPacket(9002, 32020, 32020, "治癒藥水") // 鄰人 load088 的那瓶
		c.packets <- worldItemCountPacket(20, 59, "治癒藥水 (59)")    // 自己的扣除證據
		c.packets <- groundItemPacket(9001, 32020, 32020, "治癒藥水") // 自己的那瓶
		time.Sleep(60 * time.Millisecond)
		// 只回應對 9001 的撿取
		c.packets <- buildRaw(opWorldRemoveObj, func(w *packet.Writer) { w.WriteD(9001) })
		c.packets <- worldItemCountPacket(20, 60, "治癒藥水 (60)")
	}()
	if err := run.opDropPickup(c); err != nil {
		t.Fatalf("應撿回自己的 9001 而非鄰人的 9002: %v", err)
	}
	if run.dropPickups.Load() != 0 { // 計數由 pveStep 加，不在 op 內
		t.Fatal("op 不應自行累加")
	}
	// 鏡像：本角色的 handler 排在前面 → 自己的扣除、自己的地面物、再來鄰人的地面物；同樣選 9001
	run2, c2 := dropPickupTestRun(t)
	defer close(c2.packets)
	go func() {
		time.Sleep(30 * time.Millisecond)
		c2.packets <- worldItemCountPacket(20, 59, "治癒藥水 (59)")
		c2.packets <- groundItemPacket(9001, 32020, 32020, "治癒藥水")
		c2.packets <- groundItemPacket(9002, 32020, 32020, "治癒藥水")
		time.Sleep(60 * time.Millisecond)
		c2.packets <- buildRaw(opWorldRemoveObj, func(w *packet.Writer) { w.WriteD(9001) })
		c2.packets <- worldItemCountPacket(20, 60, "治癒藥水 (60)")
	}()
	if err := run2.opDropPickup(c2); err != nil {
		t.Fatalf("自己先丟時也應撿 9001: %v", err)
	}
}

func TestWorldDropPickupUnrelatedInventoryChangeDoesNotArm(t *testing.T) {
	// 別的 stack（objID 72 金幣）的數量變動、以及同 stack 但不是扣 1 的變動（60→61 撿到）都不是本次丟棄的證據：
	// 之後出現的同格地面物不得被當成自己的；整個等待逾時，且只送了 drop（不送 pickup），診斷標明未收到自身扣除證據。
	run, c := dropPickupTestRun(t)
	defer close(c.packets)
	go func() {
		time.Sleep(30 * time.Millisecond)
		c.packets <- worldItemCountPacket(72, 99999, "金幣 (99999)")
		c.packets <- worldItemCountPacket(20, 61, "治癒藥水 (61)")
		c.packets <- groundItemPacket(9002, 32020, 32020, "治癒藥水")
	}()
	sentBefore := c.sentTotal.Load()
	err := run.opDropPickup(c)
	if !errors.Is(err, errTimeout) || !strings.Contains(err.Error(), "尚未收到自身 stack 扣除證據") {
		t.Fatalf("無自身扣除證據時不得匹配他人地面物，應逾時並說明: %v", err)
	}
	if c.sentTotal.Load()-sentBefore != 1 {
		t.Fatalf("只應送出 drop，不得對他人地面物送 pickup: sent=%d", c.sentTotal.Load()-sentBefore)
	}
	// 收到扣除證據但腳下沒出現對應地面物：同樣逾時，診斷標明已收到扣除
	run2, c2 := dropPickupTestRun(t)
	defer close(c2.packets)
	go func() {
		time.Sleep(30 * time.Millisecond)
		c2.packets <- worldItemCountPacket(20, 59, "治癒藥水 (59)")
		c2.packets <- groundItemPacket(9002, 32021, 32020, "治癒藥水") // 隔壁格
	}()
	err = run2.opDropPickup(c2)
	if !errors.Is(err, errTimeout) || !strings.Contains(err.Error(), "已收到自身扣除但腳下未出現對應地面物") {
		t.Fatalf("隔壁格地面物不得匹配: %v", err)
	}
}

func TestWorldWaitOrStopDeadlineBeatsLateStop(t *testing.T) {
	// 1. stop 只在截止之後才成立（與 deadline 同時就緒的邊界）：不論 select 先選哪個分支都必須是 errTimeout
	c := newTestWorldClient(t, nil)
	defer close(c.packets)
	for i := 0; i < 5; i++ {
		start := time.Now()
		w := c.expect(predOpcode(opHypertext))
		_, err := c.waitOrStop(w, 100*time.Millisecond, func() bool { return time.Since(start) >= 100*time.Millisecond })
		if !errors.Is(err, errTimeout) {
			t.Fatalf("第 %d 次：截止後才成立的 stop 不得改判為 errStopped: %v", i, err)
		}
	}
	// 2. stop() 本身耗時跨過截止再回 true：仍是逾時
	w := c.expect(predOpcode(opHypertext))
	_, err := c.waitOrStop(w, 80*time.Millisecond, func() bool { time.Sleep(120 * time.Millisecond); return true })
	if !errors.Is(err, errTimeout) {
		t.Fatalf("stop 跨過截止後回 true 不得改判: %v", err)
	}
	// 3. 既有語意：截止前 stop 成立 → errStopped，且立即返回
	start := time.Now()
	w = c.expect(predOpcode(opHypertext))
	_, err = c.waitOrStop(w, time.Second, func() bool { return true })
	if !errors.Is(err, errStopped) || time.Since(start) > 300*time.Millisecond {
		t.Fatalf("截止前 stop 成立應立即回 errStopped: %v (%v)", err, time.Since(start))
	}
	// 4. 既有語意：封包先到 → 成功
	w = c.expect(predOpcode(opHypertext))
	go func() {
		time.Sleep(20 * time.Millisecond)
		c.packets <- buildRaw(opHypertext, func(pw *packet.Writer) { pw.WriteD(1); pw.WriteS("x") })
	}()
	if _, err = c.waitOrStop(w, time.Second, func() bool { return false }); err != nil {
		t.Fatalf("封包到達應成功: %v", err)
	}
	c.stateMu.Lock()
	pending := len(c.waiters)
	c.stateMu.Unlock()
	if pending != 0 {
		t.Fatalf("每種結束路徑都應取消等待者: 剩 %d", pending)
	}
}

func TestWorldRestockRejectsSameGfxNpcWithinRangeAtWrongCoordinates(t *testing.T) {
	// bot 站 (32033,32040)：對 A (32030) 與 B (32036) 都是 3 格；快取 B 仍須因座標 ≠ manifest 而失效並重解析為 A
	run, c, st, _ := restockTestRun(t)
	defer close(c.packets)
	c.setPosition(32033, 32040, 0)
	st.restock = &shopState{npcObjID: 4343, opened: true}
	_, _, err := run.restockPotions(c, st)
	if !errors.Is(err, errTimeout) || st.restock != nil {
		t.Fatalf("對話無回應應真逾時並作廢狀態: %v %+v", err, st.restock)
	}
	if got := sentTargets(c, packet.C_OPCODE_DIALOG); len(got) != 1 || got[0] != 4242 || run.npcStale.Load() != 1 {
		t.Fatalf("5 格內的錯誤同 gfx 商人不得沿用，實際對話目標應為 A: %v stale=%d", got, run.npcStale.Load())
	}
	evs, _ := run.events.snapshot()
	var seen bool
	for _, e := range evs {
		if e.Kind == "npc_stale" && strings.Contains(e.Detail, "(32036,32040) ≠ manifest NPC 70008 座標 (32030,32040)") {
			seen = true
		}
	}
	if !seen {
		t.Fatalf("事件應說明座標不符: %+v", evs)
	}
}

func yesNoPacket(msgType uint16, from string) *ReceivedPacket {
	return buildRaw(opYesNo, func(w *packet.Writer) { w.WriteH(0); w.WriteD(1); w.WriteH(msgType); w.WriteS(from) })
}

func globalChatPacket(text string) *ReceivedPacket {
	return buildRaw(opGlobalChat, func(w *packet.Writer) { w.WriteC(9); w.WriteS(text) })
}

func sayPacket(senderID int32, text string) *ReceivedPacket {
	return buildRaw(opWorldSay, func(w *packet.Writer) { w.WriteC(0); w.WriteD(senderID); w.WriteS(text) })
}

func waiterCount(c *worldClient) int {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	return len(c.waiters)
}

// tradeTestRun：trade pair（actors 2/3）＋ 一個疊在 partner 格的第三者 PvE bot。
func tradeTestRun(t *testing.T) (*worldRun, *worldClient, *worldClient, *worldClient) {
	t.Helper()
	m := exampleWorldManifest()
	m.Items.TradeGold, m.Items.TradeCount = 0, 0 // 不需背包即可走到 ASK
	run := &worldRun{cfg: &loadConfig{OpTimeout: 300 * time.Millisecond}, m: m, events: newEventLog(50), sched: map[string]*schedStats{}, schedWarmup: map[string]*schedStats{}, actorAchieved: map[int]int64{},
		metrics: map[string]*opMetrics{}, lag: map[string]*opMetrics{}, group: map[string]*opMetrics{}, rejectedLag: map[string]*opMetrics{}, detail: newDetailStats(),
		neutralByOp: map[string]*neutralCounts{}, neutralWarmupByOp: map[string]*neutralCounts{}}
	run.measure = time.Now().Add(-time.Minute)
	init := newPipedWorldClient(t, run, &m.Actors[2])
	resp := newPipedWorldClient(t, run, &m.Actors[3])
	third := newPipedWorldClient(t, run, &m.Actors[0])
	init.charName, resp.charName, third.charName = "A", "B", "C"
	init.label, resp.label, third.label = "load002", "load003", "load000"
	resp.charID, third.charID = 1002, 1003
	run.names = init.names
	run.clients = []*worldClient{third, nil, init, resp}
	return run, init, resp, third
}

func TestWorldTradeAskTimeoutDiagnosticsNameRecipientReplyAndStacking(t *testing.T) {
	run, init, resp, third := tradeTestRun(t)
	defer close(init.packets)
	defer close(resp.packets)
	defer close(third.packets)
	// 窗口外的歷史邀請：resp 早先收過 A 的 252、third 收過 Z 的 252，都不得混入本次診斷
	resp.packets <- yesNoPacket(252, "A")
	third.packets <- yesNoPacket(252, "Z")
	time.Sleep(30 * time.Millisecond)
	// 疊格第三者：init 的視野裡 partner 格 (32021,32030) 有非 bot 的玩家 C（送出前檢查只認 bot charID，不擋；仍進事後診斷）
	init.mu.Lock()
	init.objects[2003] = seenObject{X: 32021, Y: 32030, Gfx: 1, Name: "C"}
	init.mu.Unlock()
	go func() {
		time.Sleep(40 * time.Millisecond)
		// 本次 ASK 之後：YN 實際發給了第三者 C；init 先收到一則無關 global chat（不得搶走等待者），
		// 再收到真正的交易拒絕回覆；之後 100 個無關封包把 recent 環轉掉
		third.packets <- yesNoPacket(252, "A")
		init.packets <- globalChatPacket("系統公告：無關訊息")
		init.packets <- buildRaw(opGlobalChat, func(w *packet.Writer) { w.WriteC(2); w.WriteS("找不到交易對象。") }) // type 不是 9 也不算
		init.packets <- globalChatPacket("找不到交易對象。")
		for i := 0; i < 100; i++ {
			init.packets <- buildRaw(opWorldHP, func(w *packet.Writer) { w.WriteD(500); w.WriteD(500) })
		}
		// resp 收到別人（X）的交易詢問，不是 A 的
		resp.packets <- yesNoPacket(252, "X")
	}()
	err := run.opTrade(init, resp)
	if !errors.Is(err, errTimeout) {
		t.Fatalf("YN 未到仍須為真逾時: %v", err)
	}
	msg := err.Error()
	for _, want := range []string{"找不到交易對象", "實際收到 252 邀請: load000@", "resp 收到 X 的交易詢問", "C#2003", "dead=false"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("診斷缺少 %q: %s", want, msg)
		}
	}
	if strings.Contains(msg, "(partner)") {
		t.Fatalf("窗口外的歷史邀請不得算成本次 recipient: %s", msg)
	}
	if waiterCount(init) != 0 || waiterCount(resp) != 0 {
		t.Fatalf("失敗路徑不得留下等待者: init=%d resp=%d", waiterCount(init), waiterCount(resp))
	}
	// 無任何回覆、無任何 recipient 的靜默情況也要說清楚
	run2, init2, resp2, third2 := tradeTestRun(t)
	defer close(init2.packets)
	defer close(resp2.packets)
	defer close(third2.packets)
	err = run2.opTrade(init2, resp2)
	if !errors.Is(err, errTimeout) || !strings.Contains(err.Error(), "未捕捉交易拒絕訊息") || !strings.Contains(err.Error(), "本次 ASK 後無任何 client 收到 init 的 252") {
		t.Fatalf("靜默逾時應標明未捕捉拒絕訊息、無 recipient: %v", err)
	}
	// 另一種拒絕回覆（對方交易中）也要被捕捉
	run3, init3, resp3, third3 := tradeTestRun(t)
	defer close(init3.packets)
	defer close(resp3.packets)
	defer close(third3.packets)
	go func() {
		time.Sleep(40 * time.Millisecond)
		init3.packets <- globalChatPacket("B 正在進行交易中。")
	}()
	err = run3.opTrade(init3, resp3)
	if !errors.Is(err, errTimeout) || !strings.Contains(err.Error(), "init 收到交易拒絕「B 正在進行交易中。」") {
		t.Fatalf("對方交易中的回覆應被捕捉: %v", err)
	}
}

func TestWorldTradeAskReplyPredicateMatchesOnlyTradeRejections(t *testing.T) {
	pred := predTradeAskReply()
	if !pred(globalChatPacket("找不到交易對象。")) || !pred(globalChatPacket("B 正在進行交易中。")) {
		t.Fatal("兩種交易拒絕回覆都應命中")
	}
	if pred(globalChatPacket("系統公告")) || pred(buildRaw(opGlobalChat, func(w *packet.Writer) { w.WriteC(2); w.WriteS("找不到交易對象。") })) || pred(sayPacket(1, "找不到交易對象。")) {
		t.Fatal("無關 global chat、非 type 9、非 S_MESSAGE 不得命中")
	}
}

func TestWorldTradeInviteRingIsBoundedAndWindowed(t *testing.T) {
	m := exampleWorldManifest()
	c := newPipedWorldClient(t, nil, &m.Actors[0])
	defer close(c.packets)
	for i := 0; i < 6; i++ {
		c.packets <- yesNoPacket(252, fmt.Sprintf("P%d", i))
	}
	c.packets <- yesNoPacket(partyInviteYN, "A") // 非 252 不入環
	time.Sleep(30 * time.Millisecond)
	c.stateMu.Lock()
	n := len(c.tradeInvites)
	first := c.tradeInvites[0].from
	c.stateMu.Unlock()
	if n != tradeInviteRingMax || first != "P2" {
		t.Fatalf("小環應只保留最近 %d 筆（P2..P5）: n=%d first=%s", tradeInviteRingMax, n, first)
	}
	since := time.Now()
	if hits := c.tradeInvitesFrom("P5", since); len(hits) != 0 {
		t.Fatal("since 之前的邀請不得命中")
	}
	c.packets <- yesNoPacket(252, "P5")
	time.Sleep(20 * time.Millisecond)
	if hits := c.tradeInvitesFrom("P5", since); len(hits) != 1 {
		t.Fatalf("since 之後的同名邀請應命中一次: %d", len(hits))
	}
}

func TestWorldChatTimeoutDiagnosticsReportSelfEcho(t *testing.T) {
	run, c, obs := healTestRun(t)
	defer close(c.packets)
	defer close(obs.packets)
	run.cfg.OpTimeout = 300 * time.Millisecond
	c.actor.Index = 7
	// 1. sender 收到自己的 echo，observer 沒收到 → 仍是真逾時，診斷 self echo=true
	go func() {
		time.Sleep(30 * time.Millisecond)
		c.packets <- sayPacket(1001, "t: wl7-1")
	}()
	started := time.Now()
	err := run.opChat(c, obs, 1)
	if !errors.Is(err, errTimeout) || time.Since(started) < run.cfg.OpTimeout {
		t.Fatalf("self echo 不得取代 observer 證據，必須走完 5 秒級真逾時: %v (%v)", err, time.Since(started))
	}
	if !strings.Contains(err.Error(), "self echo=true") || !strings.Contains(err.Error(), "起始 sender") || !strings.Contains(err.Error(), "逾時時 sender") {
		t.Fatalf("診斷應含 self echo 與起始／逾時快照: %v", err)
	}
	// 2. 連 echo 都沒有 → self echo=false
	err = run.opChat(c, obs, 2)
	if !errors.Is(err, errTimeout) || !strings.Contains(err.Error(), "self echo=false") {
		t.Fatalf("無 echo 應標明 false: %v", err)
	}
	// 3. observer 收到 → 成功，成功判據不變；sender 上不留 self 等待者
	go func() {
		time.Sleep(30 * time.Millisecond)
		obs.packets <- sayPacket(1001, "t: wl7-3")
	}()
	if err := run.opChat(c, obs, 3); err != nil {
		t.Fatalf("observer 收到應成功: %v", err)
	}
	if waiterCount(c) != 0 || waiterCount(obs) != 0 {
		t.Fatalf("成功後不得留下等待者: c=%d obs=%d", waiterCount(c), waiterCount(obs))
	}
}

func TestWorldDropPickupWholeStackRemovalIsNotDecrementEvidence(t *testing.T) {
	// 丟 1 瓶（stack 60 → 預期 59）卻收到整疊移除：不是本次丟棄的證據，之後的同格地面物不得匹配 → 逾時、不送 pickup
	run, c := dropPickupTestRun(t)
	defer close(c.packets)
	go func() {
		time.Sleep(30 * time.Millisecond)
		c.packets <- buildRaw(opRemoveItem, func(w *packet.Writer) { w.WriteD(20) })
		c.packets <- groundItemPacket(9002, 32020, 32020, "治癒藥水")
	}()
	sentBefore := c.sentTotal.Load()
	err := run.opDropPickup(c)
	if !errors.Is(err, errTimeout) || !strings.Contains(err.Error(), "尚未收到自身 stack 扣除證據") {
		t.Fatalf("整疊消失不得當成扣 1 證據: %v", err)
	}
	if c.sentTotal.Load()-sentBefore != 1 {
		t.Fatalf("不得送出 pickup: sent=%d", c.sentTotal.Load()-sentBefore)
	}
	// 狀態機層面：expectCount==0 時整疊移除才是證據
	d := &ownDropTracker{stackObjID: 20, expectCount: 0, selfID: 1001, name: "治癒藥水", x: 32020, y: 32020}
	if d.pred(buildRaw(opRemoveItem, func(w *packet.Writer) { w.WriteD(20) })) {
		t.Fatal("移除封包本身不是地面物，不應回 true")
	}
	if !d.armed.Load() || !d.pred(groundItemPacket(9001, 32020, 32020, "治癒藥水")) {
		t.Fatal("預期扣完時整疊移除應 arm，之後腳下地面物應匹配")
	}
	d2 := &ownDropTracker{stackObjID: 20, expectCount: 59, selfID: 1001, name: "治癒藥水", x: 32020, y: 32020}
	d2.pred(buildRaw(opRemoveItem, func(w *packet.Writer) { w.WriteD(20) }))
	if d2.armed.Load() || d2.pred(groundItemPacket(9001, 32020, 32020, "治癒藥水")) {
		t.Fatal("預期 59 瓶時整疊移除不得 arm")
	}
	d2.pred(worldItemCountPacket(20, 59, "治癒藥水 (59)"))
	if !d2.armed.Load() {
		t.Fatal("正常的 60→59 count update 仍應 arm")
	}
	if !d2.pred(groundItemPacket(9001, 32020, 32020, "治癒藥水")) {
		t.Fatal("arm 後腳下地面物應匹配")
	}
}

func TestWorldPartyInviteErrorCarriesBothSidesState(t *testing.T) {
	// partner 已死並重生在遠處 (33084,33391)：伺服器回 952，錯誤仍是 error（不中立化），但要說明 partner 狀態
	run, c, partner := healTestRun(t)
	defer close(c.packets)
	defer close(partner.packets)
	run.cfg.OpTimeout = 300 * time.Millisecond
	partner.packets <- buildRaw(opWorldAction, func(w *packet.Writer) { w.WriteD(1002); w.WriteC(actionCodeDie) })
	time.Sleep(20 * time.Millisecond)
	partner.setPosition(33084, 33391, 0)
	go func() {
		time.Sleep(30 * time.Millisecond)
		c.packets <- buildRaw(opMessageCode, func(w *packet.Writer) { w.WriteH(952); w.WriteC(0) })
	}()
	err := run.opPartyInvite(c, partner)
	if err == nil || !strings.Contains(err.Error(), "msg#952") {
		t.Fatalf("952 仍須是錯誤: %v", err)
	}
	for _, want := range []string{"partner charID 1002", "(33084,33391)", "dead=true", "起始 inviter", "距離"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("診斷缺少 %q: %v", want, err)
		}
	}
	// 逾時路徑同樣附診斷，且仍為真逾時
	err = run.opPartyInvite(c, partner)
	if !errors.Is(err, errTimeout) || !strings.Contains(err.Error(), "partner charID 1002") {
		t.Fatalf("逾時應保留且附診斷: %v", err)
	}
	if waiterCount(c) != 0 {
		t.Fatalf("不得留下等待者: %d", waiterCount(c))
	}
}

// socialTestRun：actor 6 social，partner／observer 為 actor 7（例 manifest）。
func socialTestRun(t *testing.T) (*worldRun, *worldClient, *worldClient, *actorState) {
	t.Helper()
	m := exampleWorldManifest()
	run := &worldRun{cfg: &loadConfig{OpTimeout: 300 * time.Millisecond}, m: m, events: newEventLog(50), sched: map[string]*schedStats{}, schedWarmup: map[string]*schedStats{}, actorAchieved: map[int]int64{},
		metrics: map[string]*opMetrics{}, lag: map[string]*opMetrics{}, group: map[string]*opMetrics{}, rejectedLag: map[string]*opMetrics{}, detail: newDetailStats(),
		neutralByOp: map[string]*neutralCounts{}, neutralWarmupByOp: map[string]*neutralCounts{}}
	run.measure = time.Now().Add(-time.Minute)
	var social, partner *worldClient
	for i := range m.Actors {
		if m.Actors[i].Index == 6 {
			social = newPipedWorldClient(t, run, &m.Actors[i])
		}
		if m.Actors[i].Index == 7 {
			partner = newPipedWorldClient(t, run, &m.Actors[i])
		}
	}
	if social == nil || partner == nil {
		t.Fatal("範例 manifest 應有 social 6 與 partner 7")
	}
	partner.charID = 1002
	social.label, partner.label = "load006", "load007"
	run.clients = make([]*worldClient, 8)
	run.clients[6], run.clients[7] = social, partner
	return run, social, partner, run.newActorState(social)
}

func TestWorldSocialPreSendChecksIdleWithoutObserverOrPartner(t *testing.T) {
	// partner（也是 observer）死亡並重生在遠處：chat 與 party 都 pre-send idle，不送封包；cycle 照常推進
	run, c, partner, st := socialTestRun(t)
	defer close(c.packets)
	defer close(partner.packets)
	partner.packets <- buildRaw(opWorldAction, func(w *packet.Writer) { w.WriteD(1002); w.WriteC(actionCodeDie) })
	time.Sleep(20 * time.Millisecond)
	partner.setPosition(33084, 33391, 0)
	ctx := contextWithTimeout(t)
	op, executed, err := run.socialStep(ctx, c, st)
	if op != "chat" || executed || !errors.Is(err, errNoAction) || st.cycle != 1 {
		t.Fatalf("無旁觀者的 chat 應 pre-send idle 且 cycle 推進: %s %v %v cycle=%d", op, executed, err, st.cycle)
	}
	op, executed, err = run.socialStep(ctx, c, st)
	if op != "party_invite" || executed || !errors.Is(err, errNoAction) || st.cycle != 2 || st.inParty {
		t.Fatalf("partner 不可用的 party 應 pre-send idle: %s %v %v cycle=%d", op, executed, err, st.cycle)
	}
	op, executed, _ = run.socialStep(ctx, c, st)
	if op != "party_leave" || executed || st.cycle != 3 {
		t.Fatalf("未組隊的 party_leave 維持原本 idle: %s %v cycle=%d", op, executed, st.cycle)
	}
	if c.sentTotal.Load() != 0 || run.socialBlocked.Load() != 2 {
		t.Fatalf("不得送出任何封包，應記 2 次 social_preflight_blocked: sent=%d blocked=%d", c.sentTotal.Load(), run.socialBlocked.Load())
	}
	evs, _ := run.events.snapshot()
	kinds := map[string]int{}
	for _, e := range evs {
		kinds[e.Kind]++
		if (e.Kind == "no_observer" || e.Kind == "partner_unavailable") && !strings.Contains(e.Detail, "pre-send idle") {
			t.Fatalf("事件應標明 pre-send idle: %+v", e)
		}
	}
	if kinds["no_observer"] != 1 || kinds["partner_unavailable"] != 1 {
		t.Fatalf("應各記一筆 no_observer／partner_unavailable: %v", kinds)
	}
	// 統計上是 idle，不是 attempted／completed
	run.recordSlot(c, "chat", time.Now(), time.Now(), false, errNoAction)
	if s := run.stats(roleWorldSocial); s.Idle != 1 || s.Attempted != 0 || s.Completed != 0 {
		t.Fatalf("pre-send idle 不得補記 attempt／completed: %+v", s)
	}
}

func TestWorldSocialPreSendChecksUseServerRanges(t *testing.T) {
	// partner 活著、同圖、距離 10：chat（<=15）照送並以旁觀者為證據，party（>7）pre-send idle
	run, c, partner, st := socialTestRun(t)
	defer close(c.packets)
	defer close(partner.packets)
	cx, cy, _ := c.position()
	partner.setPosition(cx+10, cy, 6)
	ctx := contextWithTimeout(t)
	go func() {
		time.Sleep(30 * time.Millisecond)
		partner.packets <- sayPacket(1001, "t: wl6-1")
	}()
	op, executed, err := run.socialStep(ctx, c, st)
	if op != "chat" || !executed || err != nil {
		t.Fatalf("10 格內有旁觀者的 chat 應送出並成功: %s %v %v", op, executed, err)
	}
	op, executed, err = run.socialStep(ctx, c, st)
	if op != "party_invite" || executed || !errors.Is(err, errNoAction) {
		t.Fatalf("partner 10 格 > 7 的 party 應 pre-send idle: %s %v %v", op, executed, err)
	}
	// partner 走到 3 格：party 照送，伺服器回 424 → 成功
	partner.setPosition(cx+3, cy, 6)
	st.cycle = 1
	go func() {
		time.Sleep(30 * time.Millisecond)
		c.packets <- buildRaw(opMessageCode, func(w *packet.Writer) { w.WriteH(424); w.WriteC(0) })
	}()
	op, executed, err = run.socialStep(ctx, c, st)
	if op != "party_invite" || !executed || err != nil || !st.inParty {
		t.Fatalf("7 格內的 party 應送出並成功: %s %v %v", op, executed, err)
	}
	// 送出後的伺服器錯誤仍照原規則：partner 在 7 格內但伺服器回 952（伺服器座標與客端不同）→ error，不中立化
	st.cycle = 1
	st.inParty = false
	go func() {
		time.Sleep(30 * time.Millisecond)
		c.packets <- buildRaw(opMessageCode, func(w *packet.Writer) { w.WriteH(952); w.WriteC(0) })
	}()
	op, executed, err = run.socialStep(ctx, c, st)
	if op != "party_invite" || !executed || err == nil || !strings.Contains(err.Error(), "msg#952") {
		t.Fatalf("送出後的 952 仍須是 error: %s %v %v", op, executed, err)
	}
	// 不同地圖的 partner：party pre-send idle
	partner.stateMu.Lock()
	partner.mapID = 5
	partner.stateMu.Unlock()
	st.cycle = 1
	if op, executed, err := run.socialStep(ctx, c, st); op != "party_invite" || executed || !errors.Is(err, errNoAction) {
		t.Fatalf("不同地圖的 party 應 pre-send idle: %s %v %v", op, executed, err)
	}
}

func TestWorldObserverInRangeRejectsNilSelfClosedAndPicksLiveAlternate(t *testing.T) {
	m := exampleWorldManifest()
	run := &worldRun{cfg: &loadConfig{}, m: m}
	mk := func(i int, x, y int32) *worldClient {
		c := newTestWorldClient(t, nil)
		c.actor = &m.Actors[i]
		c.setPosition(x, y, 0)
		c.stateMu.Lock()
		c.mapID = 4
		c.stateMu.Unlock()
		return c
	}
	a := mk(0, 100, 100)
	fixed := mk(1, 101, 100) // 固定 observer 就在旁邊，但連線即將關閉
	third := mk(2, 104, 100) // 同圖、存活、連線中的第三者
	run.clients = []*worldClient{a, fixed, third, nil}
	defer close(a.packets) // fixed／third 在測試中途明確關閉
	// nil 與自己都不合格
	if run.observerInRange(a, nil) || run.observerInRange(a, a) {
		t.Fatal("nil／自己不得視為合格旁觀者")
	}
	if !run.observerInRange(a, fixed) {
		t.Fatal("前置：固定 observer 連線中且相鄰應合格")
	}
	// 關閉固定 observer 的連線（dispatcher 結束）
	close(fixed.packets)
	<-fixed.dispatchDone
	if run.observerInRange(a, fixed) {
		t.Fatal("斷線的 observer 不得合格，即使座標仍相鄰")
	}
	got := run.pickObserver(a)
	if got != third {
		t.Fatalf("固定 observer 斷線時應真正選中同圖近距離的在線第三者，得 %v", got)
	}
	if run.alternateObservers.Load() != 1 {
		t.Fatalf("改選第三者應計 alternate_observer: %d", run.alternateObservers.Load())
	}
	// 第三者也斷線 → 沒有合格旁觀者，不得退回斷線的固定 observer
	close(third.packets)
	<-third.dispatchDone
	if got := run.pickObserver(a); got != nil {
		t.Fatalf("全部斷線時應回 nil，得 %v", got)
	}
	// social chat 走同一定義：沒有合格旁觀者 → pre-send idle，不送封包
	run.events, run.sched, run.schedWarmup, run.actorAchieved, run.detail = newEventLog(10), map[string]*schedStats{}, map[string]*schedStats{}, map[int]int64{}, newDetailStats()
	run.measure = time.Now().Add(-time.Minute)
	a.actor = &m.Actors[6] // social，partner／observer index 7
	run.clients = make([]*worldClient, 8)
	run.clients[6], run.clients[7] = a, fixed
	st := run.newActorState(a)
	op, executed, err := run.socialStep(contextWithTimeout(t), a, st)
	if op != "chat" || executed || !errors.Is(err, errNoAction) || a.sentTotal.Load() != 0 {
		t.Fatalf("observer 斷線的 chat 應 pre-send idle: %s %v %v sent=%d", op, executed, err, a.sentTotal.Load())
	}
}

// waitCond 有界等待可觀測條件（取代固定 sleep）。
func waitCond(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("等待 %s 逾時", what)
}

func TestWorldLoginBacklogEvictionKeepsMapEquipAndVitals(t *testing.T) {
	// 模擬熱點登入：S_WORLD／S_OwnCharStatus／0x42 之後湧入 600 個廣播封包，backlog（512）淘汰最早的那些。
	names := newItemNameIndex()
	b := &botClient{label: "t", names: names, inv: map[int32]*invStack{}, objects: map[int32]seenObject{},
		packets: make(chan *ReceivedPacket, botPacketBuffer), done: make(chan struct{})}
	b.charID = 1001
	actor := &worldActor{Index: 0, Role: roleWorldPvE, MapID: 4}
	c := newWorldClient(b, actor, 50, nil)
	b.onEvict = c.trackLoginState
	b.packets <- buildRaw(opWorldMapID, func(w *packet.Writer) { w.WriteH(4) })
	b.packets <- buildRaw(opWorldStatus, func(w *packet.Writer) {
		w.WriteD(1001)
		w.WriteC(50)
		w.WriteD(0)
		for i := 0; i < 6; i++ {
			w.WriteC(10)
		}
		w.WriteD(500)
		w.WriteD(500)
		w.WriteD(400)
		w.WriteD(500)
		w.WriteD(0)
		w.WriteD(0)
		w.WriteC(0)
		w.WriteC(60)
	})
	for _, obj := range []int32{77, 78, 79} {
		b.packets <- buildRaw(opWorldCharSync, func(w *packet.Writer) { w.WriteC(0x42); w.WriteD(obj); w.WriteC(1); w.WriteC(1) })
	}
	for i := 0; i < 600; i++ {
		b.packets <- buildRaw(opMoveObject, func(w *packet.Writer) { w.WriteD(900000 + int32(i)); w.WriteH(33000); w.WriteH(32000); w.WriteC(2) })
	}
	b.packets <- buildRaw(opHypertext, func(w *packet.Writer) { w.WriteD(1); w.WriteS("sentinel") })
	if _, err := b.waitFor(time.Second, predOpcode(opHypertext)); err != nil {
		t.Fatalf("登入等待: %v", err)
	}
	if b.evicted.Load() == 0 {
		t.Fatal("前置：應有封包被淘汰")
	}
	c.startDispatcher()
	defer close(b.packets)
	if c.currentMap() != 4 {
		t.Fatalf("被淘汰的 S_WORLD 仍須保住地圖: map=%d", c.currentMap())
	}
	hp, maxHP, mp, _ := c.vitals()
	if hp != 500 || maxHP != 500 || mp != 400 || c.weightPercent() == 0 {
		t.Fatalf("被淘汰的 S_OwnCharStatus 仍須保住 HP/MP/負重: %d/%d %d w=%d", hp, maxHP, mp, c.weightPercent())
	}
	for _, obj := range []int32{77, 78, 79} {
		if !c.isEquipped(obj) {
			t.Fatalf("被淘汰的 0x42 仍須保住裝備欄: obj %d", obj)
		}
	}
	// 淘汰保住的狀態與事後 0x42 脫裝一致
	c.packets <- buildRaw(opWorldCharSync, func(w *packet.Writer) { w.WriteC(0x42); w.WriteD(78); w.WriteC(1); w.WriteC(0) })
	waitCond(t, "78 脫裝", func() bool { return !c.isEquipped(78) })
	if !c.isEquipped(77) {
		t.Fatal("脫裝封包應只影響該物件")
	}
}

// loginFlood 建立未啟動 dispatcher 的 world client，把 prefix、600 個廣播、tail 依序餵入並完成登入等待與重放。
func loginFlood(t *testing.T, prefix, tail []*ReceivedPacket) (*botClient, *worldClient) {
	t.Helper()
	b := &botClient{label: "t", names: newItemNameIndex(), inv: map[int32]*invStack{}, objects: map[int32]seenObject{},
		packets: make(chan *ReceivedPacket, botPacketBuffer), done: make(chan struct{})}
	b.charID = 1001
	c := newWorldClient(b, &worldActor{Index: 0, Role: roleWorldPvE, MapID: 4}, 50, nil)
	b.onEvict = c.trackLoginState
	for _, rp := range prefix {
		b.packets <- rp
	}
	for i := 0; i < 600; i++ {
		b.packets <- buildRaw(opMoveObject, func(w *packet.Writer) { w.WriteD(900000 + int32(i)); w.WriteH(33000); w.WriteH(32000); w.WriteC(2) })
	}
	for _, rp := range tail {
		b.packets <- rp
	}
	b.packets <- buildRaw(opHypertext, func(w *packet.Writer) { w.WriteD(1); w.WriteS("sentinel") })
	if _, err := b.waitFor(time.Second, predOpcode(opHypertext)); err != nil {
		t.Fatalf("登入等待: %v", err)
	}
	if b.evicted.Load() == 0 {
		t.Fatal("前置：應有封包被淘汰")
	}
	c.startDispatcher()
	return b, c
}

func selfPutObjectPacket(x, y int32) *ReceivedPacket {
	return buildRaw(opPutObject, func(w *packet.Writer) {
		w.WriteH(uint16(x))
		w.WriteH(uint16(y))
		w.WriteD(1001)
		w.WriteH(0)
		w.WriteC(0)
		w.WriteC(2)
		w.WriteH(0)
		w.WriteH(0)
		w.WriteD(0)
		w.WriteS("t")
	})
}

func TestWorldLoginBacklogEvictionPreservesPrefixThenTailOrder(t *testing.T) {
	die := buildRaw(opWorldAction, func(w *packet.Writer) { w.WriteD(1001); w.WriteC(actionCodeDie) })
	weight := buildRaw(packet.S_OPCODE_EVENT, func(w *packet.Writer) { w.WriteC(10); w.WriteC(121) })
	// 1. prefix：本人死亡（被淘汰）；tail：本人 PutObject 復活（重放）→ 最新狀態 alive，座標為 tail 的落點
	b, c := loginFlood(t, []*ReceivedPacket{die, weight}, []*ReceivedPacket{selfPutObjectPacket(33084, 33391)})
	defer close(b.packets)
	if c.isDead() {
		t.Fatal("tail 的本人 PutObject 應覆蓋 prefix 的死亡")
	}
	if x, y, _ := c.position(); x != 33084 || y != 33391 {
		t.Fatalf("tail 座標應勝出: (%d,%d)", x, y)
	}
	if c.weightPercent() != 121*100/242 {
		t.Fatalf("被淘汰的 S_PacketBox(10) 負重條仍須保住: %d%%", c.weightPercent())
	}
	// 2. prefix：本人 PutObject；tail：本人死亡 → 最新狀態 dead
	b2, c2 := loginFlood(t, []*ReceivedPacket{selfPutObjectPacket(32020, 32020)}, []*ReceivedPacket{die})
	defer close(b2.packets)
	if !c2.isDead() {
		t.Fatal("tail 的死亡應覆蓋 prefix 的復活")
	}
	// 3. prefix 死亡、tail 無相關封包 → 保持 dead（淘汰不得讓死亡遺失）
	b3, c3 := loginFlood(t, []*ReceivedPacket{die}, nil)
	defer close(b3.packets)
	if !c3.isDead() {
		t.Fatal("被淘汰的本人死亡不得遺失")
	}
	// 4. 其他物件：prefix 屍體姿態、tail 普通 PutObject → 復活；反向則死亡
	corpse := buildRaw(opPutObject, func(w *packet.Writer) {
		w.WriteH(32020)
		w.WriteH(32020)
		w.WriteD(555)
		w.WriteH(56)
		w.WriteC(actionCodeDie)
		w.WriteC(0)
		w.WriteH(0)
		w.WriteH(0)
		w.WriteD(0)
		w.WriteS("$59")
	})
	alive := buildRaw(opPutObject, func(w *packet.Writer) {
		w.WriteH(32020)
		w.WriteH(32020)
		w.WriteD(555)
		w.WriteH(56)
		w.WriteC(0)
		w.WriteC(0)
		w.WriteH(0)
		w.WriteH(0)
		w.WriteD(0)
		w.WriteS("$59")
	})
	b4, c4 := loginFlood(t, []*ReceivedPacket{corpse}, []*ReceivedPacket{alive})
	defer close(b4.packets)
	if c4.npcDead(555) {
		t.Fatal("tail 的普通 PutObject 應覆蓋 prefix 的屍體姿態")
	}
	b5, c5 := loginFlood(t, []*ReceivedPacket{alive}, []*ReceivedPacket{corpse})
	defer close(b5.packets)
	if !c5.npcDead(555) {
		t.Fatal("tail 的屍體姿態應覆蓋 prefix 的普通 PutObject")
	}
}

func TestWorldOpMoveAbortsOnObserverLossButKeepsRealTimeout(t *testing.T) {
	// 1. 旁觀者在等待中死亡（送出後 ~60ms）：observer_lost，座標不推進且標為不可信，遠早於 5 秒級逾時
	run, c, obs, st := pveTestRun(t, "")
	defer close(c.packets)
	defer close(obs.packets)
	px, py, _ := c.position()
	go func() {
		time.Sleep(60 * time.Millisecond)
		obs.packets <- buildRaw(opWorldAction, func(w *packet.Writer) { w.WriteD(1002); w.WriteC(actionCodeDie) })
	}()
	started := time.Now()
	err := run.opMove(c, obs, 2)
	if !errors.Is(err, errObserverLost) || time.Since(started) > 250*time.Millisecond {
		t.Fatalf("旁觀者死亡應以狀態證據提前中止: %v (%v)", err, time.Since(started))
	}
	if x, y, _ := c.position(); x != px || y != py {
		t.Fatal("未確認的移動不得推進座標")
	}
	run.afterMoveResult(c, st, err)
	if !st.posUnverified || !st.needsHomeRecovery {
		t.Fatal("中止後座標應標為不可信並回家同步")
	}
	run.finishOp(c, "move", started, err)
	m, _ := run.neutralSnapshot()
	if m["move"].ObserverLost != 1 || run.observerLost.Load() != 1 {
		t.Fatalf("應計 observer_lost 中性分類: %+v", m["move"])
	}
	if ops := run.metric(run.metrics, "move").report(0); ops.Success != 0 || ops.Timeouts != 0 {
		t.Fatalf("不得計成功或逾時: %+v", ops)
	}
	// 2. 旁觀者走出 15 格（換位置證據）：同樣 observer_lost
	run2, c2, obs2, _ := pveTestRun(t, "")
	defer close(c2.packets)
	defer close(obs2.packets)
	go func() {
		time.Sleep(60 * time.Millisecond)
		obs2.setPosition(32020+20, 32020, 0)
	}()
	if err := run2.opMove(c2, obs2, 2); !errors.Is(err, errObserverLost) {
		t.Fatalf("旁觀者離開範圍應 observer_lost: %v", err)
	}
	// 3. 旁觀者仍合格、廣播沒來：真逾時，走完整個 OpTimeout
	run3, c3, obs3, _ := pveTestRun(t, "")
	defer close(c3.packets)
	defer close(obs3.packets)
	started = time.Now()
	if err := run3.opMove(c3, obs3, 2); !errors.Is(err, errTimeout) || time.Since(started) < run3.cfg.OpTimeout {
		t.Fatalf("合格旁觀者沒收到廣播必須是真逾時: %v (%v)", err, time.Since(started))
	}
	// 4. 自身在等待中死亡：interrupted
	run4, c4, obs4, _ := pveTestRun(t, "")
	defer close(c4.packets)
	defer close(obs4.packets)
	go func() {
		time.Sleep(60 * time.Millisecond)
		c4.packets <- buildRaw(opWorldAction, func(w *packet.Writer) { w.WriteD(1001); w.WriteC(actionCodeDie) })
	}()
	if err := run4.opMove(c4, obs4, 2); !errors.Is(err, errInterrupted) {
		t.Fatalf("自身死亡應 interrupted: %v", err)
	}
	// 5. 廣播在旁觀者死亡前到達：成功照舊
	run5, c5, obs5, _ := pveTestRun(t, "")
	defer close(c5.packets)
	defer close(obs5.packets)
	go func() {
		time.Sleep(20 * time.Millisecond)
		obs5.packets <- buildRaw(opMoveObject, func(w *packet.Writer) { w.WriteD(1001); w.WriteH(32020); w.WriteH(32020); w.WriteC(2) })
	}()
	if err := run5.opMove(c5, obs5, 2); err != nil {
		t.Fatalf("廣播到達應成功: %v", err)
	}
}

func TestWorldCastAttackStopsOnTargetRemovalOrOwnDeathAndKeepsTimeout(t *testing.T) {
	// 1. MP 已扣後目標被 S_REMOVE_OBJECT 移出視野（伺服器對 nil 目標靜默返回）：target_lost，附移除時間
	run, c, obs, _ := pveTestRun(t, "")
	defer close(c.packets)
	defer close(obs.packets)
	putMob(c, 555, 32022, 32020)
	go func() {
		time.Sleep(30 * time.Millisecond)
		c.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(92); w.WriteD(500) })
		time.Sleep(30 * time.Millisecond)
		c.packets <- buildRaw(opWorldRemoveObj, func(w *packet.Writer) { w.WriteD(555) })
	}()
	started := time.Now()
	err := run.opCastAttack(c, 10, 555, 32022, 32020)
	if !errors.Is(err, errTargetLost) || !strings.Contains(err.Error(), "已從視野移除") || time.Since(started) > 250*time.Millisecond {
		t.Fatalf("目標移除應以封包證據提前判 target_lost: %v (%v)", err, time.Since(started))
	}
	// 2. MP 已扣後自身死亡：interrupted（原本會跑到逾時）
	run2, c2, obs2, _ := pveTestRun(t, "")
	defer close(c2.packets)
	defer close(obs2.packets)
	putMob(c2, 555, 32022, 32020)
	go func() {
		time.Sleep(30 * time.Millisecond)
		c2.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(92); w.WriteD(500) })
		c2.packets <- buildRaw(opWorldAction, func(w *packet.Writer) { w.WriteD(1001); w.WriteC(actionCodeDie) })
	}()
	if err := run2.opCastAttack(c2, 10, 555, 32022, 32020); !errors.Is(err, errInterrupted) {
		t.Fatalf("施法期間死亡應 interrupted: %v", err)
	}
	// 3. 目標仍在、未死、無拒絕、無動作：真逾時，診斷含送出／截止時目標狀態與封包軌跡
	run3, c3, obs3, _ := pveTestRun(t, "")
	defer close(c3.packets)
	defer close(obs3.packets)
	putMob(c3, 555, 32022, 32020)
	go func() {
		time.Sleep(30 * time.Millisecond)
		c3.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(92); w.WriteD(500) })
		c3.packets <- buildRaw(opMoveObject, func(w *packet.Writer) { w.WriteD(555); w.WriteH(32022); w.WriteH(32020); w.WriteC(2) }) // 目標走到 (32023,32020)
	}()
	started = time.Now()
	err = run3.opCastAttack(c3, 10, 555, 32022, 32020)
	if !errors.Is(err, errTimeout) || time.Since(started) < run3.cfg.OpTimeout {
		t.Fatalf("目標仍在時必須保留真逾時: %v", err)
	}
	for _, want := range []string{"送出時 目標 555 在 (32022,32020) 距離 2", "截止時 目標 555 在 (32023,32020) 距離 3 dead=false", "move →(32023,32020)", "caster t "} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("逾時診斷缺少 %q: %v", want, err)
		}
	}
	// 4. 近戰：目標被移除 → target_lost；目標仍在 → 真逾時附診斷
	run4, c4, obs4, _ := pveTestRun(t, "")
	defer close(c4.packets)
	defer close(obs4.packets)
	putMob(c4, 555, 32021, 32020)
	go func() {
		time.Sleep(40 * time.Millisecond)
		c4.packets <- buildRaw(opWorldRemoveObj, func(w *packet.Writer) { w.WriteD(555) })
	}()
	if _, err := run4.opAttack(c4, 555, 32021, 32020); !errors.Is(err, errTargetLost) || !strings.Contains(err.Error(), "已從視野移除") {
		t.Fatalf("近戰目標移除應 target_lost: %v", err)
	}
	putMob(c4, 556, 32021, 32020)
	if _, err := run4.opAttack(c4, 556, 32021, 32020); !errors.Is(err, errTimeout) || !strings.Contains(err.Error(), "截止時 目標 556 在 (32021,32020)") {
		t.Fatalf("近戰目標仍在時保留真逾時並附診斷: %v", err)
	}
}

func TestWorldEvidenceAfterDeadlineStaysTimeout(t *testing.T) {
	// waitActionOrReject：sentAt 已超過 OpTimeout → 即使 stop 會回證據錯誤，也必須是逾時（絕對截止守門）
	run, c, obs, _ := pveTestRun(t, "")
	defer close(c.packets)
	defer close(obs.packets)
	action := c.expect(predAttackBy(1001, 555, 18))
	fail := c.expect(predMessage(msgCastFailWorld))
	sent := time.Now().Add(-run.cfg.OpTimeout)
	_, err := run.waitActionOrReject(c, action, fail, sent, sent.Add(run.cfg.OpTimeout), func() error { return errTargetLost })
	if !errors.Is(err, errTimeout) {
		t.Fatalf("截止後的證據不得改判: %v", err)
	}
	// 截止由送出時間起算：MP 扣除耗掉 200ms 後，剩餘等待只有 100ms，不會重設成完整 OpTimeout
	action = c.expect(predAttackBy(1001, 555, 18))
	fail = c.expect(predMessage(msgCastFailWorld))
	started := time.Now()
	sent = time.Now().Add(-200 * time.Millisecond)
	_, err = run.waitActionOrReject(c, action, fail, sent, sent.Add(run.cfg.OpTimeout), func() error { return nil })
	if !errors.Is(err, errTimeout) || time.Since(started) > 200*time.Millisecond {
		t.Fatalf("截止應由送出時間起算: %v (%v)", err, time.Since(started))
	}
	// opMove：旁觀者死亡晚於截止到達 → 仍是逾時，不是 observer_lost
	run2, c2, obs2, _ := pveTestRun(t, "")
	defer close(c2.packets)
	defer close(obs2.packets)
	go func() {
		time.Sleep(run2.cfg.OpTimeout + 40*time.Millisecond)
		obs2.packets <- buildRaw(opWorldAction, func(w *packet.Writer) { w.WriteD(1002); w.WriteC(actionCodeDie) })
	}()
	if err := run2.opMove(c2, obs2, 2); !errors.Is(err, errTimeout) {
		t.Fatalf("晚到的旁觀者死亡不得改判: %v", err)
	}
	// 證據快速到達（送出後 ~10ms 的 S_REMOVE_OBJECT）：軌跡在送出前註冊，不會漏
	run3, c3, obs3, _ := pveTestRun(t, "")
	defer close(c3.packets)
	defer close(obs3.packets)
	putMob(c3, 555, 32021, 32020)
	go func() {
		time.Sleep(5 * time.Millisecond)
		c3.packets <- buildRaw(opWorldRemoveObj, func(w *packet.Writer) { w.WriteD(555) })
	}()
	started = time.Now()
	if _, err := run3.opAttack(c3, 555, 32021, 32020); !errors.Is(err, errTargetLost) || time.Since(started) > 200*time.Millisecond {
		t.Fatalf("快速到達的移除證據應提前 target_lost: %v (%v)", err, time.Since(started))
	}
	// 從未在視野的 ID：不在表中不算移除證據 → 真逾時
	if _, err := run3.opAttack(c3, 777, 32021, 32020); !errors.Is(err, errTimeout) {
		t.Fatalf("從未在視野的目標不得視為已移除: %v", err)
	}
	// 軌跡上限：超過 8 筆後停止格式化
	tr := &targetTrace{id: 555, sentAt: time.Now()}
	for i := 0; i < 12; i++ {
		tr.pred(buildRaw(opWorldAction, func(w *packet.Writer) { w.WriteD(555); w.WriteC(1) }))
	}
	if !tr.full.Load() || len(tr.lines) != targetTraceMax {
		t.Fatalf("軌跡應在 %d 筆後封頂: full=%v n=%d", targetTraceMax, tr.full.Load(), len(tr.lines))
	}
}

func TestWorldAttackDeadlineCannotBecomeLateDeath(t *testing.T) {
	run, c, obs, _ := pveTestRun(t, "")
	defer close(c.packets)
	defer close(obs.packets)
	run.cfg.OpTimeout = 100 * time.Millisecond
	putMob(c, 555, 32021, 32020)
	done := make(chan error, 1)
	go func() {
		_, err := run.opAttack(c, 555, 32021, 32020)
		done <- err
	}()
	sentDeadline := time.Now().Add(time.Second)
	for c.sentTotal.Load() == 0 {
		if time.Now().After(sentDeadline) {
			t.Fatal("attack was not sent")
		}
		time.Sleep(time.Millisecond)
	}
	// Block state observation across the deadline, then make death visible.
	// Whether the timer or polling branch wins, an expired wait stays timeout.
	c.stateMu.Lock()
	time.Sleep(2 * run.cfg.OpTimeout)
	c.dead = true
	c.stateMu.Unlock()
	select {
	case err := <-done:
		if !errors.Is(err, errTimeout) {
			t.Fatalf("deadline was reclassified after observing late death: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("attack wait did not finish")
	}
}

// 回魔先於扣魔：快照 100，伺服器先送回魔 108 再送扣魔後的 105。兩包都不低於快照，
// 但第二包相對前一包是向下跳變，就是扣魔證據；第二階段仍須 caster／target 的 S_ATTACK 才算成功。
func TestWorldCastAcceptanceSurvivesRegenBeforeDeduction(t *testing.T) {
	run, c, obs, _ := pveTestRun(t, "")
	defer close(c.packets)
	defer close(obs.packets)
	putMob(c, 555, 32022, 32020)
	go func() {
		time.Sleep(30 * time.Millisecond)
		c.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(108); w.WriteD(500) })
		time.Sleep(10 * time.Millisecond)
		c.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(105); w.WriteD(500) })
		time.Sleep(10 * time.Millisecond)
		c.packets <- buildRaw(opWorldAttack, func(w *packet.Writer) { w.WriteC(18); w.WriteD(c.charID); w.WriteD(555); w.WriteH(1) })
	}()
	started := time.Now()
	if err := run.opCastAttack(c, 10, 555, 32022, 32020); err != nil || time.Since(started) > 200*time.Millisecond {
		t.Fatalf("回魔後再扣魔（100→108→105）＋攻擊動作應成功: %v (%v)", err, time.Since(started))
	}
	// 只有向上（回魔）沒有向下：不是受理；第一階段逾時診斷要列出有界 MP 序列
	run2, c2, obs2, _ := pveTestRun(t, "")
	defer close(c2.packets)
	defer close(obs2.packets)
	putMob(c2, 555, 32022, 32020)
	go func() {
		time.Sleep(30 * time.Millisecond)
		c2.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(108); w.WriteD(500) })
		c2.packets <- buildRaw(opWorldAttack, func(w *packet.Writer) { w.WriteC(18); w.WriteD(c2.charID); w.WriteD(555); w.WriteH(1) })
	}()
	started = time.Now()
	err := run2.opCastAttack(c2, 10, 555, 32022, 32020)
	if !errors.Is(err, errTimeout) || time.Since(started) < run2.cfg.OpTimeout {
		t.Fatalf("沒有向下跳變不得受理，須真逾時: %v", err)
	}
	for _, want := range []string{"等待施法受理", "MP 序列 送出前 100", "108(+"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("第一階段逾時診斷缺少 %q: %v", want, err)
		}
	}
	// 回魔後扣魔但沒有攻擊動作：受理了，但第二階段仍是真逾時（不以 MP 下降替代動作證據）
	run3, c3, obs3, _ := pveTestRun(t, "")
	defer close(c3.packets)
	defer close(obs3.packets)
	putMob(c3, 555, 32022, 32020)
	go func() {
		time.Sleep(30 * time.Millisecond)
		c3.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(108); w.WriteD(500) })
		c3.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(105); w.WriteD(500) })
	}()
	started = time.Now()
	err = run3.opCastAttack(c3, 10, 555, 32022, 32020)
	if !errors.Is(err, errTimeout) || time.Since(started) < run3.cfg.OpTimeout || !strings.Contains(err.Error(), "MP 已扣但未收到") {
		t.Fatalf("MP 下降不能取代動作證據: %v", err)
	}
	// 治療共用同一受理規則：100→108→105 ＋ 自身特效 ＋ HP 滿 → 成功
	run4, c4, obs4, _ := pveTestRun(t, "")
	defer close(c4.packets)
	defer close(obs4.packets)
	go func() {
		time.Sleep(30 * time.Millisecond)
		c4.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(108); w.WriteD(500) })
		c4.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(105); w.WriteD(500) })
		c4.packets <- buildRaw(opWorldEffect, func(w *packet.Writer) { w.WriteD(c4.charID); w.WriteH(744) })
	}()
	if err := run4.opCastHeal(c4, nil, 11); err != nil {
		t.Fatalf("治療在回魔後扣魔也應受理: %v", err)
	}
	// 治療只有回魔：逾時診斷同樣列 MP 序列
	run5, c5, obs5, _ := pveTestRun(t, "")
	defer close(c5.packets)
	defer close(obs5.packets)
	go func() {
		time.Sleep(30 * time.Millisecond)
		c5.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(108); w.WriteD(500) })
		c5.packets <- buildRaw(opWorldEffect, func(w *packet.Writer) { w.WriteD(c5.charID); w.WriteH(744) })
	}()
	err = run5.opCastHeal(c5, nil, 11)
	if !errors.Is(err, errTimeout) || !strings.Contains(err.Error(), "MP 扣除=false") || !strings.Contains(err.Error(), "MP 序列 送出前 100") {
		t.Fatalf("治療缺 MP 下降須逾時並附 MP 序列: %v", err)
	}
}

// 交易送出前：partner 格若還站著另一個 bot（伺服器 findFaceToFace 以 AOI 順序取第一個面對面玩家，
// C_ASK_XCHG 不帶目標），就不送出，回 errNoAction 並附第三者；不是成功也不是逾時。
func TestWorldTradePreflightBlocksSharedPartnerTile(t *testing.T) {
	run, init, resp, third := tradeTestRun(t)
	defer close(init.packets)
	defer close(resp.packets)
	defer close(third.packets)
	rx, ry, _ := resp.position()
	init.mu.Lock()
	init.objects[1003] = seenObject{X: rx, Y: ry, Gfx: 1, Name: "C"}
	init.mu.Unlock()
	started := time.Now()
	err := run.opTrade(init, resp)
	if !errors.Is(err, errNoAction) || time.Since(started) > 100*time.Millisecond {
		t.Fatalf("partner 格有另一個 bot 時應送出前 idle: %v (%v)", err, time.Since(started))
	}
	for _, want := range []string{"partner 格", "load000", "#1003"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("歧義說明缺少 %q: %v", want, err)
		}
	}
	if waiterCount(init) != 0 || waiterCount(resp) != 0 {
		t.Fatalf("送出前 idle 不得留下等待者: init=%d resp=%d", waiterCount(init), waiterCount(resp))
	}
	// partner 本人在自己的格上不算歧義；非 bot 物件（怪／未知玩家）也不擋（只能靠事後診斷）
	run2, init2, resp2, third2 := tradeTestRun(t)
	defer close(init2.packets)
	defer close(resp2.packets)
	defer close(third2.packets)
	init2.mu.Lock()
	init2.objects[resp2.charID] = seenObject{X: rx, Y: ry, Gfx: 1, Name: "B"}
	init2.objects[45156] = seenObject{X: rx, Y: ry, Gfx: 56, Name: "$59"}
	init2.mu.Unlock()
	if err := run2.opTrade(init2, resp2); !errors.Is(err, errTimeout) {
		t.Fatalf("只有 partner 與怪時應照常送出並等待: %v", err)
	}
}

// NPC 解析失敗的診斷：自身地圖／座標、精確座標上的物件、同 gfx 的其他可見物件（有界），絕不退回最近者
func TestWorldResolveNpcFailureListsCandidatesWithoutGuessing(t *testing.T) {
	run, c, obs, _ := pveTestRun(t, "")
	defer close(c.packets)
	defer close(obs.packets)
	npc := worldNpc{NpcID: 60001, GfxID: 10669, MapID: 4, X: 34110, Y: 32685}
	c.mu.Lock()
	c.objects[4242] = seenObject{X: 34111, Y: 32685, Gfx: 10669, Name: "商人"}
	c.objects[4343] = seenObject{X: 34110, Y: 32688, Gfx: 10669, Name: "商人"}
	c.objects[4444] = seenObject{X: 34110, Y: 32685, Gfx: 56, Name: "$59"}
	c.mu.Unlock()
	id, err := run.resolveNpc(c, npc)
	if id != 0 || err == nil {
		t.Fatalf("座標不符不得猜最近者: id=%d err=%v", id, err)
	}
	for _, want := range []string{"自身 (32020,32020) map 4", "可見物件 3", "該座標上: $59#4444", "同 gfx 10669 其他位置: 商人#4242(34111,32685) 商人#4343(34110,32688)"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("解析失敗診斷缺少 %q: %v", want, err)
		}
	}
}

// manifest 可選 object_id（root 以 fixture spawn_id 綁定後另存 bound manifest）：有值時只認該 objectID，
// 且必須可見、gfx／座標／地圖相符；錯 ID、同 gfx 其他 ID、不可見都拒絕，不退回精確座標或最近者；0 走原路徑。
func TestWorldResolveNpcPinnedObjectIDNeverFallsBack(t *testing.T) {
	run, c, _, npc := restockTestRun(t)
	defer close(c.packets)
	c.setPosition(32030, 32038, 0) // 對 A 的距離在 5 格內，讓驗證只受 pin 規則影響
	// 正確 pin：A=4242 在 manifest 座標
	npc.ObjectID = 4242
	if id, err := run.resolveNpc(c, npc); err != nil || id != 4242 {
		t.Fatalf("正確 pin 應接受: %d %v", id, err)
	}
	if verr := run.verifyNpcTarget(c, &shopState{npcObjID: 4242}, npc); verr != nil {
		t.Fatalf("正確 pin 的快取應通過驗證: %v", verr)
	}
	// 錯 ID（同 gfx 的 B=4343，座標 ≠ manifest）：拒絕，且不得改回 A
	npc.ObjectID = 4343
	if id, err := run.resolveNpc(c, npc); err == nil || id != 0 || !strings.Contains(err.Error(), "objID 4343") || !strings.Contains(err.Error(), "≠ manifest") {
		t.Fatalf("pin 到同 gfx 其他 ID 須拒絕、不退回精確座標候選: %d %v", id, err)
	}
	// 快取仍是 A 但 manifest pin 是 B：送出前驗證判 stale（不送給 A）
	if verr := run.verifyNpcTarget(c, &shopState{npcObjID: 4242}, npc); verr == nil || !errors.Is(verr, errNpcStale) || !strings.Contains(verr.Error(), "pin") {
		t.Fatalf("快取 objID 與 pin 不同須 stale: %v", verr)
	}
	// 不可見 ID：拒絕並說明不在視野，附解析診斷
	npc.ObjectID = 9999
	if id, err := run.resolveNpc(c, npc); err == nil || id != 0 || !strings.Contains(err.Error(), "objID 9999 不在視野") || !strings.Contains(err.Error(), "該座標上:") {
		t.Fatalf("pin 不可見須拒絕: %d %v", id, err)
	}
	// gfx 不符：拒絕
	c.mu.Lock()
	c.objects[4545] = seenObject{X: npc.X, Y: npc.Y, Gfx: 999, Name: "別的"}
	c.mu.Unlock()
	npc.ObjectID = 4545
	if id, err := run.resolveNpc(c, npc); err == nil || id != 0 || !strings.Contains(err.Error(), "gfx=999") {
		t.Fatalf("pin 的 gfx 不符須拒絕: %d %v", id, err)
	}
	// 地圖不符：拒絕
	npc.ObjectID = 4242
	npc.MapID = 99
	if id, err := run.resolveNpc(c, npc); err == nil || id != 0 || !strings.Contains(err.Error(), "地圖") {
		t.Fatalf("pin 的地圖不符須拒絕: %d %v", id, err)
	}
	npc.MapID = 4
	// ObjectID=0：原精確座標路徑不變（A 在座標上 → 4242）
	npc.ObjectID = 0
	if id, err := run.resolveNpc(c, npc); err != nil || id != 4242 {
		t.Fatalf("object_id 省略時走原精確座標路徑: %d %v", id, err)
	}
}

// 回魔在「vitals 快照之後、等待者登記之前」已被 dispatcher 套用：追蹤器必須以登記當下的 MP 起算，
// 否則 108 已套用、追蹤器仍從 100 起算，後來的 105 又會漏判。攻擊／治療共用 expectManaDrop。
func TestWorldManaTrackerStartsFromMPAtRegistration(t *testing.T) {
	run, c, obs, _ := pveTestRun(t, "")
	defer close(c.packets)
	defer close(obs.packets)
	// 直接驗證臨界區語意：回魔 108 套用後登記，before=108，105 即為下降
	c.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(108); w.WriteD(500) })
	waitCond(t, "108 套用", func() bool { _, _, mp, _ := c.vitals(); return mp == 108 })
	tr, w := c.expectManaDrop()
	if tr.before != 108 {
		t.Fatalf("追蹤器應以登記當下 MP 起算: %d", tr.before)
	}
	c.cancel(w)
	if !tr.pred(buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(105); w.WriteD(500) })) {
		t.Fatal("108 之後的 105 是扣魔")
	}
	// 端對端（攻擊）：回魔先套用，施法只看到 105 ＋ 動作 → 成功
	putMob(c, 555, 32022, 32020)
	go func() {
		time.Sleep(30 * time.Millisecond)
		c.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(105); w.WriteD(500) })
		c.packets <- buildRaw(opWorldAttack, func(w *packet.Writer) { w.WriteC(18); w.WriteD(c.charID); w.WriteD(555); w.WriteH(1) })
	}()
	if err := run.opCastAttack(c, 10, 555, 32022, 32020); err != nil {
		t.Fatalf("回魔先套用後的扣魔應受理: %v", err)
	}
	// 端對端（治療）：同上
	run2, c2, obs2, _ := pveTestRun(t, "")
	defer close(c2.packets)
	defer close(obs2.packets)
	c2.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(108); w.WriteD(500) })
	waitCond(t, "108 套用", func() bool { _, _, mp, _ := c2.vitals(); return mp == 108 })
	go func() {
		time.Sleep(30 * time.Millisecond)
		c2.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(105); w.WriteD(500) })
		c2.packets <- buildRaw(opWorldEffect, func(w *packet.Writer) { w.WriteD(c2.charID); w.WriteH(744) })
	}()
	if err := run2.opCastHeal(c2, nil, 11); err != nil {
		t.Fatalf("治療：回魔先套用後的扣魔應受理: %v", err)
	}
}

// 喝水節奏：伺服器對治癒藥水有 500ms 使用延遲（etcitem 40010 delay_id 2 / delay_time 500；handler/item.go hasItemDelay
// 在 UseConsumable 前靜默 return），延遲以伺服器「處理」時間起算。bot 原本只以「上次送出＋1s」節奏；若上一瓶因伺服器停頓
// 延後 2 秒才被處理並回覆，1s 早已過去，下一瓶立刻送出就撞進冷卻而被靜默拒絕 → 真逾時。
// 修正：not-before = max(上次送出＋interval, 上次成功證據＋delay＋1ms)；正常 30ms 回覆時 1s 間隔仍是主導，不降速。
func TestWorldPotionPaceHonoursServerDelayAfterLateAck(t *testing.T) {
	run, c, obs, st := pveTestRun(t, "")
	defer close(c.packets)
	defer close(obs.packets)
	ctx := contextWithTimeout(t)
	// 1. 正常：上次送出 970ms 前、ack 在送出後 30ms → 只等到 send+1s（約 30ms），不是 ack+501ms
	now := time.Now()
	st.lastPotion = now.Add(-970 * time.Millisecond)
	c.setPotionAckForTest(now.Add(-940 * time.Millisecond))
	started := time.Now()
	if !run.pacePotion(ctx, st, c) {
		t.Fatal("pace 應成功")
	}
	if el := time.Since(started); el > 200*time.Millisecond {
		t.Fatalf("正常 ack 不得額外降速: 等了 %v", el)
	}
	// 2. 延遲 ack：上次送出 2s 前（1s 間隔早已過），ack 在 100ms 前 → 必須等到 ack+501ms（約 400ms）
	now = time.Now()
	st.lastPotion = now.Add(-2 * time.Second)
	c.setPotionAckForTest(now.Add(-100 * time.Millisecond))
	started = time.Now()
	if !run.pacePotion(ctx, st, c) {
		t.Fatal("pace 應成功")
	}
	if el := time.Since(started); el < 395*time.Millisecond || el > 700*time.Millisecond {
		t.Fatalf("延遲 ack 後下一瓶須等到 ack+501ms: 等了 %v", el)
	}
	if time.Since(st.lastPotion) > 50*time.Millisecond {
		t.Fatalf("lastPotion 應更新為本次送出時間: %v", st.lastPotion)
	}
	// 3. 無 ack 記錄（從未成功）：只看送出間隔
	st.lastPotion = time.Now().Add(-2 * time.Second)
	c.setPotionAckForTest(time.Time{})
	started = time.Now()
	run.pacePotion(ctx, st, c)
	if el := time.Since(started); el > 50*time.Millisecond {
		t.Fatalf("沒有 ack 記錄不得等待: %v", el)
	}
	// 4. 等待可取消
	cctx, cancel := context.WithCancel(context.Background())
	st.lastPotion = time.Now().Add(-2 * time.Second)
	c.setPotionAckForTest(time.Now())
	go func() { time.Sleep(20 * time.Millisecond); cancel() }()
	started = time.Now()
	if run.pacePotion(cctx, st, c) || time.Since(started) > 300*time.Millisecond {
		t.Fatalf("取消 ctx 應立刻回 false: %v", time.Since(started))
	}
}

// opPotion 的 ack 只在成功證據到達時記錄：延遲 150ms 的回覆 → latency 含該延遲、ack≈回覆時間；真逾時不記 ack、不改判。
func TestWorldOpPotionRecordsAckOnlyOnEvidence(t *testing.T) {
	run, c, obs, _ := pveTestRun(t, "")
	defer close(c.packets)
	defer close(obs.packets)
	if !c.potionAck().IsZero() {
		t.Fatal("前置：尚無 ack")
	}
	go func() {
		time.Sleep(150 * time.Millisecond)
		c.packets <- worldItemCountPacket(20, 59, "治癒藥水 (59)")
	}()
	started := time.Now()
	if err := run.opPotion(c); err != nil {
		t.Fatalf("喝水應成功: %v", err)
	}
	lat := time.Since(started)
	if lat < 140*time.Millisecond {
		t.Fatalf("latency 必須如實含伺服器延遲: %v", lat)
	}
	ack := c.potionAck()
	if ack.IsZero() || ack.Sub(started) < 140*time.Millisecond {
		t.Fatalf("ack 應為證據到達時間，不是送出時間: %v (started+%v)", ack, ack.Sub(started))
	}
	// 真逾時：無回覆 → errTimeout，ack 不變
	before := c.potionAck()
	if err := run.opPotion(c); !errors.Is(err, errTimeout) {
		t.Fatalf("無回覆應為真逾時: %v", err)
	}
	if !c.potionAck().Equal(before) {
		t.Fatal("失敗不得偽造 ack")
	}
}

// manifest pace.potion_delay_ms：省略 → 500；明示保留；未知欄位仍拒絕
func TestWorldManifestPotionDelayDefault(t *testing.T) {
	m := exampleWorldManifest()
	m.Pace.PotionDelayMS = 0
	loaded, err := loadWorldManifest(writeManifest(t, m))
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Pace.PotionDelayMS != 500 {
		t.Fatalf("省略 potion_delay_ms 應預設 500: %d", loaded.Pace.PotionDelayMS)
	}
	m.Pace.PotionDelayMS = 700
	loaded, err = loadWorldManifest(writeManifest(t, m))
	if err != nil || loaded.Pace.PotionDelayMS != 700 {
		t.Fatalf("明示值應保留: %d %v", loaded.Pace.PotionDelayMS, err)
	}
	path := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(path, []byte(`{"schema_version":1,"actors":[],"pace":{"potion_delay_m":500}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadWorldManifest(path); err == nil || !strings.Contains(err.Error(), "unknown") {
		t.Fatalf("pace 內未知欄位仍應拒絕: %v", err)
	}
}

func (c *worldClient) setPotionAckForTest(at time.Time) {
	c.stateMu.Lock()
	c.potionAckAt = at
	c.stateMu.Unlock()
}

func (c *worldClient) setCastAckForTest(at time.Time, delay time.Duration) {
	c.stateMu.Lock()
	c.castAckAt, c.castAckDelay = at, delay
	c.stateMu.Unlock()
}

// pveStep 找不到目標時：若沒有可用 observer 且已離開出生點，必須走既有 noObserver 排入回家恢復（原本直接 pve_idle，
// 離家又無 observer 的 actor 會每槽 idle 到底，沒有任何恢復）。在出生點時仍只是 idle。
func TestWorldPveNoTargetNoObserverAwayFromHomeQueuesHomeRecovery(t *testing.T) {
	run, c, obs, st := pveTestRun(t, "")
	defer close(c.packets)
	defer close(obs.packets)
	ctx := contextWithTimeout(t)
	// observer 死亡 → 不合格；actor 離家 3 格；視野沒有怪
	obs.stateMu.Lock()
	obs.dead = true
	obs.stateMu.Unlock()
	c.setPosition(c.actor.X+3, c.actor.Y, 0)
	op, executed, err := run.pveStep(ctx, c, st)
	if op != "pve_idle" || executed || err != nil {
		t.Fatalf("仍應是 idle 槽: %s %v %v", op, executed, err)
	}
	if !st.needsHomeRecovery {
		t.Fatal("離家且無 observer 找不到目標時應排入回家恢復")
	}
	evs, _ := run.events.snapshot()
	var resync bool
	for _, e := range evs {
		if e.Kind == "resync" && strings.Contains(e.Detail, "沒有可用 observer") {
			resync = true
		}
	}
	if !resync || c.sentTotal.Load() != 0 {
		t.Fatalf("應留 resync 事件且不送封包: resync=%v sent=%d", resync, c.sentTotal.Load())
	}
	// 在出生點、無 observer：只是 idle，不排恢復
	run2, c2, obs2, st2 := pveTestRun(t, "")
	defer close(c2.packets)
	defer close(obs2.packets)
	obs2.stateMu.Lock()
	obs2.dead = true
	obs2.stateMu.Unlock()
	putMob(c2, 555, 32030, 32020) // 有怪但無 observer 不能追
	if op, executed, err := run2.pveStep(ctx, c2, st2); op != "pve_idle" || executed || err != nil || st2.needsHomeRecovery {
		t.Fatalf("在家無 observer 應只 idle: %s %v %v recovery=%v", op, executed, err, st2.needsHomeRecovery)
	}
	if run2.noReachableTarget.Load() != 1 {
		t.Fatalf("有怪不可達仍記 no_reachable_target: %d", run2.noReachableTarget.Load())
	}
}

// 有可用 observer 但長時間找不到可達目標：只加有界的每 actor 長期 idle 診斷（30 秒後，最多 3 筆），不巡邏、不改世界。
func TestWorldPveLongIdleDiagnosticIsBounded(t *testing.T) {
	run, c, obs, st := pveTestRun(t, "")
	defer close(c.packets)
	defer close(obs.packets)
	ctx := contextWithTimeout(t)
	putMob(c, 555, 32040, 32020) // 離 observer 18 > 可達
	count := func() int {
		evs, _ := run.events.snapshot()
		n := 0
		for _, e := range evs {
			if e.Kind == "long_idle" {
				n++
			}
		}
		return n
	}
	// 未滿 30 秒：不記
	if op, _, _ := run.pveStep(ctx, c, st); op != "pve_idle" || count() != 0 || st.idleSince.IsZero() {
		t.Fatalf("剛開始 idle 不得記 long_idle: %s n=%d since=%v", op, count(), st.idleSince)
	}
	// 連續 idle 超過 30 秒：記一筆，含 observer／自身／可見怪數；之後每再滿 30 秒一筆，上限 3
	for i := 0; i < 6; i++ {
		st.idleSince = time.Now().Add(-31 * time.Second)
		run.pveStep(ctx, c, st)
	}
	if count() != 3 || st.longIdleNotes != 3 {
		t.Fatalf("long_idle 每 actor 上限 3 筆: n=%d notes=%d", count(), st.longIdleNotes)
	}
	evs, _ := run.events.snapshot()
	for _, e := range evs {
		if e.Kind == "long_idle" {
			for _, want := range []string{"observer", "不可達 1", "自身 (32020,32020)"} {
				if !strings.Contains(e.Detail, want) {
					t.Fatalf("long_idle 診斷缺少 %q: %s", want, e.Detail)
				}
			}
			break
		}
	}
	if c.sentTotal.Load() != 0 || st.needsHomeRecovery {
		t.Fatalf("長期 idle 診斷不得送封包或排恢復: sent=%d recovery=%v", c.sentTotal.Load(), st.needsHomeRecovery)
	}
	// 找到目標後 idleSince 歸零
	putMob(c, 556, 32030, 32020)
	st.lastMove = time.Now().Add(-time.Hour)
	run.pveStep(ctx, c, st)
	if !st.idleSince.IsZero() {
		t.Fatalf("找到目標後應重置 idleSince: %v", st.idleSince)
	}
}

// ---- 截止一致性測試共用 ----

// startOpAfterSend 在背景執行操作，等到第一個封包送出後回傳結果通道（之後測試再操控死亡／封包時序）。
func startOpAfterSend(t *testing.T, c *worldClient, op func() error) chan error {
	t.Helper()
	done := make(chan error, 1)
	before := c.sentTotal.Load()
	go func() { done <- op() }()
	waitCond(t, "操作送出", func() bool { return c.sentTotal.Load() > before })
	return done
}

func awaitOp(t *testing.T, done chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(3 * time.Second):
		t.Fatal("操作沒有結束")
		return nil
	}
}

func selfDiePacket(c *worldClient) *ReceivedPacket {
	return buildRaw(opWorldAction, func(w *packet.Writer) { w.WriteD(c.charID); w.WriteC(actionCodeDie) })
}

// teleportTestRun：pveTestRun 加上傳送卷軸與 home 書籤（opTeleport／lifecycle 回家可送）。
func teleportTestRun(t *testing.T) (*worldRun, *worldClient, *worldClient, *actorState) {
	t.Helper()
	run, c, obs, st := pveTestRun(t, "")
	run.m.Items.TeleportScroll = 40100
	c.actor.BookmarkOut, c.actor.BookmarkHome = 1, 2
	c.mu.Lock()
	c.inv[21] = &invStack{ObjectID: 21, ItemID: 40100, Name: "傳送卷軸", Count: 10}
	c.inv[30] = &invStack{ObjectID: 30, ItemID: 1, Name: "武器", Count: 1}
	c.mu.Unlock()
	return run, c, obs, st
}

type deadlineOpCase struct {
	name string
	op   func(run *worldRun, c *worldClient) error
}

func deadlineOpCases() []deadlineOpCase {
	return []deadlineOpCase{
		{"potion", func(run *worldRun, c *worldClient) error { return run.opPotion(c) }},
		{"equip", func(run *worldRun, c *worldClient) error { return run.opEquip(c, 1) }},
		{"teleport", func(run *worldRun, c *worldClient) error { return run.opTeleport(c, 2, nil) }},
	}
}

// 截止後才觀測到死亡：三個單一等待的操作都必須維持 timeout，不得翻案為 interrupted。
// 以持有 stateMu 跨過截止再標記死亡重現（舊 opPotion／opEquip 在 wait 回逾時後才看 isDead，會改判）。
func TestWorldLateDeathAfterDeadlineStaysTimeoutForPotionEquipTeleport(t *testing.T) {
	for _, tc := range deadlineOpCases() {
		run, c, obs, _ := teleportTestRun(t)
		run.cfg.OpTimeout = 100 * time.Millisecond
		done := startOpAfterSend(t, c, func() error { return tc.op(run, c) })
		c.stateMu.Lock()
		time.Sleep(2 * run.cfg.OpTimeout)
		c.dead = true
		c.stateMu.Unlock()
		err := awaitOp(t, done)
		if !errors.Is(err, errTimeout) || errors.Is(err, errInterrupted) {
			t.Fatalf("%s：截止後才看到死亡不得翻案: %v", tc.name, err)
		}
		close(c.packets)
		close(obs.packets)
	}
}

// 截止前觀測到自身死亡：立刻 interrupted，不等滿逾時（舊 opTeleport 沒有死亡監測會等滿 5 秒才回 timeout；
// 舊 opPotion／opEquip 等滿逾時才改判，耗時等於 OpTimeout）。
func TestWorldDeathBeforeDeadlineInterruptsPotionEquipTeleportPromptly(t *testing.T) {
	for _, tc := range deadlineOpCases() {
		run, c, obs, _ := teleportTestRun(t)
		run.cfg.OpTimeout = 300 * time.Millisecond
		started := time.Now()
		done := startOpAfterSend(t, c, func() error { return tc.op(run, c) })
		time.Sleep(30 * time.Millisecond)
		c.packets <- selfDiePacket(c)
		err := awaitOp(t, done)
		if !errors.Is(err, errInterrupted) || time.Since(started) > 200*time.Millisecond {
			t.Fatalf("%s：截止前死亡應立即 interrupted: %v (%v)", tc.name, err, time.Since(started))
		}
		close(c.packets)
		close(obs.packets)
	}
}

// 傳送的兩段等待（S_MapID、自身 PutObject）共用送出前建立的同一截止：S_MapID 於 200ms 到達、PutObject 不來，
// 總耗時必須 < OpTimeout+100ms（舊碼第二段另起 OpTimeout，總耗時約 500ms）。正常兩包齊到仍成功。
func TestWorldTeleportTwoPhasesShareOneDeadline(t *testing.T) {
	run, c, obs, _ := teleportTestRun(t)
	defer close(c.packets)
	defer close(obs.packets)
	run.cfg.OpTimeout = 300 * time.Millisecond
	started := time.Now()
	done := startOpAfterSend(t, c, func() error { return run.opTeleport(c, 2, nil) })
	time.Sleep(200 * time.Millisecond)
	c.packets <- buildRaw(opWorldMapID, func(w *packet.Writer) { w.WriteH(4) })
	err := awaitOp(t, done)
	if !errors.Is(err, errTimeout) || !strings.Contains(err.Error(), "PutObject") || time.Since(started) > run.cfg.OpTimeout+100*time.Millisecond {
		t.Fatalf("第二段不得另起截止: %v (%v)", err, time.Since(started))
	}
	// 正常：兩包齊到 → 成功並比對落點
	done = startOpAfterSend(t, c, func() error {
		return run.opTeleport(c, 2, &worldLoc{MapID: 4, X: c.actor.X, Y: c.actor.Y})
	})
	c.packets <- buildRaw(opWorldMapID, func(w *packet.Writer) { w.WriteH(4) })
	c.packets <- selfPutObjectPacket(c.actor.X, c.actor.Y)
	if err := awaitOp(t, done); err != nil {
		t.Fatalf("正常傳送應成功: %v", err)
	}
}

// 治療三證據中最後一項在截止之後才成立（持 stateMu 跨過截止再加 HP 上升）：必須是 timeout，不得回成功。
func TestWorldHealEvidenceCompletedAfterDeadlineStaysTimeout(t *testing.T) {
	run, c, obs := healTestRun(t)
	defer close(c.packets)
	defer close(obs.packets)
	run.cfg.OpTimeout = 150 * time.Millisecond
	done := startOpAfterSend(t, c, func() error { return run.opCastHeal(c, obs, 1) })
	c.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(96); w.WriteD(500) })
	c.packets <- buildRaw(opWorldEffect, func(w *packet.Writer) { w.WriteD(c.charID); w.WriteH(744) })
	waitCond(t, "MP 套用", func() bool { _, _, mp, _ := c.vitals(); return mp == 96 })
	time.Sleep(20 * time.Millisecond) // 讓等待迴圈進入 tick 分支的狀態讀取
	c.stateMu.Lock()
	time.Sleep(2 * run.cfg.OpTimeout)
	c.hpIncreaseSeq++ // 鎖內跨過截止後才成立的第三項證據
	c.stateMu.Unlock()
	err := awaitOp(t, done)
	if !errors.Is(err, errTimeout) || !strings.Contains(err.Error(), "治療自身證據不足") {
		t.Fatalf("截止後才齊全的證據不得判成功: %v", err)
	}
}

// 施法受理階段（等待 MP 下降）：截止前自身死亡 → 立即 interrupted（舊碼只等 MP／拒絕／計時器，會等滿逾時）。
func TestWorldCastAcceptanceDeathBeforeDeadlineInterrupts(t *testing.T) {
	run, c, obs, _ := pveTestRun(t, "")
	defer close(c.packets)
	defer close(obs.packets)
	run.cfg.OpTimeout = 300 * time.Millisecond
	putMob(c, 555, 32022, 32020)
	started := time.Now()
	done := startOpAfterSend(t, c, func() error { return run.opCastAttack(c, 10, 555, 32022, 32020) })
	time.Sleep(30 * time.Millisecond)
	c.packets <- selfDiePacket(c)
	err := awaitOp(t, done)
	if !errors.Is(err, errInterrupted) || !strings.Contains(err.Error(), "受理前") || time.Since(started) > 200*time.Millisecond {
		t.Fatalf("受理前死亡應立即 interrupted: %v (%v)", err, time.Since(started))
	}
}

// 施法受理階段：截止後才看到死亡仍是 timeout，且未知失敗附既有有界 target／caster 診斷與封包軌跡。
func TestWorldCastAcceptanceLateDeathStaysTimeoutWithTrace(t *testing.T) {
	run, c, obs, _ := pveTestRun(t, "")
	defer close(c.packets)
	defer close(obs.packets)
	run.cfg.OpTimeout = 100 * time.Millisecond
	putMob(c, 555, 32022, 32020)
	done := startOpAfterSend(t, c, func() error { return run.opCastAttack(c, 10, 555, 32022, 32020) })
	c.stateMu.Lock()
	time.Sleep(2 * run.cfg.OpTimeout)
	c.dead = true
	c.stateMu.Unlock()
	err := awaitOp(t, done)
	if !errors.Is(err, errTimeout) || errors.Is(err, errInterrupted) {
		t.Fatalf("截止後死亡不得翻案: %v", err)
	}
	for _, want := range []string{"等待施法受理", "MP 序列", "送出時", "截止時", "封包:"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("第一階段逾時診斷缺少 %q: %s", want, err)
		}
	}
}

// ---- 無目標離家回家恢復 ----

func moveAwayWithObserver(c, obs *worldClient, dist int32) {
	c.setPosition(c.actor.X+dist, c.actor.Y, 0)
	obs.setPosition(c.actor.X+dist+1, c.actor.Y, 0)
}

func countKind(run *worldRun, kind string) int {
	evs, _ := run.events.snapshot()
	n := 0
	for _, e := range evs {
		if e.Kind == kind {
			n++
		}
	}
	return n
}

// 有可用 observer、連續 30 秒找不到可達目標且已離家：排入既有回家恢復（槽位仍 idle、不送封包），
// 與 long_idle 三筆診斷上限無關；未滿 30 秒不排；找到目標重設計時；地圖不同即視為離家。
func TestWorldPveLongIdleAwayFromHomeQueuesHomeRecoveryIndependentOfNoteCap(t *testing.T) {
	run, c, obs, st := pveTestRun(t, "")
	defer close(c.packets)
	defer close(obs.packets)
	ctx := contextWithTimeout(t)
	moveAwayWithObserver(c, obs, 22)
	if op, _, _ := run.pveStep(ctx, c, st); op != "pve_idle" || st.needsHomeRecovery || st.idleSince.IsZero() {
		t.Fatalf("第一次 idle 只起算: %s recovery=%v since=%v", op, st.needsHomeRecovery, st.idleSince)
	}
	st.idleSince = time.Now().Add(-10 * time.Second)
	if run.pveStep(ctx, c, st); st.needsHomeRecovery {
		t.Fatal("未滿 30 秒不得排回家")
	}
	st.idleSince = time.Now().Add(-31 * time.Second)
	if op, executed, err := run.pveStep(ctx, c, st); op != "pve_idle" || executed || err != nil || !st.needsHomeRecovery || st.homeFailed {
		t.Fatalf("離家滿 30 秒應排回家且本槽仍 idle: %s %v %v recovery=%v failed=%v", op, executed, err, st.needsHomeRecovery, st.homeFailed)
	}
	if countKind(run, "resync") != 1 || c.sentTotal.Load() != 0 {
		t.Fatalf("應留 resync 事件且不送封包: resync=%d sent=%d", countKind(run, "resync"), c.sentTotal.Load())
	}
	// 診斷上限已耗盡：回家恢復仍會排入（兩者獨立）
	st.needsHomeRecovery = false
	st.longIdleNotes = longIdleNoteCap
	st.idleSince = time.Now().Add(-31 * time.Second)
	run.pveStep(ctx, c, st)
	if !st.needsHomeRecovery || countKind(run, "long_idle") > longIdleNoteCap || countKind(run, "resync") != 2 {
		t.Fatalf("診斷上限耗盡仍應排回家: recovery=%v long_idle=%d resync=%d", st.needsHomeRecovery, countKind(run, "long_idle"), countKind(run, "resync"))
	}
	// 在家但地圖不同：視為離家
	st.needsHomeRecovery = false
	c.setPosition(c.actor.X, c.actor.Y, 0)
	obs.setPosition(c.actor.X+1, c.actor.Y, 0)
	c.stateMu.Lock()
	c.mapID = 99
	c.stateMu.Unlock()
	obs.stateMu.Lock()
	obs.mapID = 99
	obs.stateMu.Unlock()
	st.idleSince = time.Now().Add(-31 * time.Second)
	run.pveStep(ctx, c, st)
	if !st.needsHomeRecovery {
		t.Fatal("地圖不同但座標相同仍是離家，應排回家")
	}
	// 在家（同圖同座標）：不排，只留診斷
	st.needsHomeRecovery = false
	c.stateMu.Lock()
	c.mapID = c.actor.MapID
	c.stateMu.Unlock()
	obs.stateMu.Lock()
	obs.mapID = c.actor.MapID
	obs.stateMu.Unlock()
	st.longIdleNotes = 0
	st.idleSince = time.Now().Add(-31 * time.Second)
	run.pveStep(ctx, c, st)
	if st.needsHomeRecovery {
		t.Fatal("在家不排回家")
	}
	// 找到目標：idleSince 歸零
	putMob(c, 556, c.actor.X+1, c.actor.Y)
	st.lastMove = time.Now().Add(-time.Hour)
	run.pveStep(ctx, c, st)
	if !st.idleSince.IsZero() {
		t.Fatalf("找到目標後應重置 idleSince: %v", st.idleSince)
	}
}

// 回家恢復只以 30 秒間隔限速、沒有終身上限：四次「離家 → 排回家 → 真實卷軸封包回家成功」循環都要成立；
// 回家失敗（錯落點）後 homeFailed=true，再滿 30 秒仍要重新排入；回家成功以權威 PutObject 落點為準。
func TestWorldPveLongIdleHomeRecoveryRepeatsAndRearmsAfterFailure(t *testing.T) {
	run, c, obs, st := teleportTestRun(t)
	defer close(c.packets)
	defer close(obs.packets)
	ctx := contextWithTimeout(t)
	run.cfg.OpTimeout = 500 * time.Millisecond
	home := func() {
		c.packets <- buildRaw(opWorldMapID, func(w *packet.Writer) { w.WriteH(4) })
		c.packets <- selfPutObjectPacket(c.actor.X, c.actor.Y)
	}
	for i := 1; i <= 4; i++ {
		moveAwayWithObserver(c, obs, 22)
		st.idleSince = time.Now().Add(-31 * time.Second)
		run.pveStep(ctx, c, st)
		if !st.needsHomeRecovery {
			t.Fatalf("第 %d 次離家滿 30 秒應排回家（不得有終身上限）", i)
		}
		sentBefore := c.sentTotal.Load()
		var lop string
		done := startOpAfterSend(t, c, func() error {
			var err error
			lop, _, err = run.lifecycleStep(ctx, c, st)
			return err
		})
		home()
		if err := awaitOp(t, done); err != nil || lop != "teleport" || c.sentTotal.Load() != sentBefore+1 {
			t.Fatalf("第 %d 次回家應以真實卷軸封包成功: op=%s err=%v sent=%d", i, lop, err, c.sentTotal.Load()-sentBefore)
		}
		if px, py, _ := c.position(); st.needsHomeRecovery || px != c.actor.X || py != c.actor.Y || st.targetID != 0 {
			t.Fatalf("第 %d 次回家後狀態: recovery=%v pos=(%d,%d)", i, st.needsHomeRecovery, px, py)
		}
		obs.setPosition(c.actor.X+1, c.actor.Y, 0)
		st.needsPostHome = false
		if countKind(run, "resync") != i {
			t.Fatalf("每次觸發各留一筆 resync: %d != %d", countKind(run, "resync"), i)
		}
	}
	// 失敗：落點不符 → homeFailed，needsHomeRecovery 仍 true；再滿 30 秒 → 重新打開 homeFailed 並再留 resync
	moveAwayWithObserver(c, obs, 22)
	st.idleSince = time.Now().Add(-31 * time.Second)
	run.pveStep(ctx, c, st)
	done := startOpAfterSend(t, c, func() error { _, _, err := run.lifecycleStep(ctx, c, st); return err })
	c.packets <- buildRaw(opWorldMapID, func(w *packet.Writer) { w.WriteH(4) })
	c.packets <- selfPutObjectPacket(c.actor.X+1, c.actor.Y)
	if err := awaitOp(t, done); err == nil || !strings.Contains(err.Error(), "不符預期") || !st.homeFailed || !st.needsHomeRecovery {
		t.Fatalf("錯落點應失敗並標 homeFailed: %v failed=%v recovery=%v", err, st.homeFailed, st.needsHomeRecovery)
	}
	moveAwayWithObserver(c, obs, 22)
	st.idleSince = time.Now().Add(-10 * time.Second)
	run.pveStep(ctx, c, st)
	if !st.homeFailed {
		t.Fatal("未滿 30 秒不得重排")
	}
	st.idleSince = time.Now().Add(-31 * time.Second)
	run.pveStep(ctx, c, st)
	if st.homeFailed || !st.needsHomeRecovery || countKind(run, "resync") != 6 {
		t.Fatalf("失敗後滿 30 秒應重新排入: failed=%v recovery=%v resync=%d", st.homeFailed, st.needsHomeRecovery, countKind(run, "resync"))
	}
}

// MP 受理後伺服器以 msg 280 拒絕（LOS／距離）：第二階段仍須收到拒絕 → rejected，不是逾時。
// 受理階段結束時不得取消拒絕 waiter。
func TestWorldCastRejectedAfterManaThroughOpCastAttack(t *testing.T) {
	run, c, obs, _ := pveTestRun(t, "")
	defer close(c.packets)
	defer close(obs.packets)
	putMob(c, 555, 32022, 32020)
	go func() {
		time.Sleep(30 * time.Millisecond)
		c.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(95); w.WriteD(500) })
		time.Sleep(30 * time.Millisecond)
		c.packets <- buildRaw(opMessageCode, func(w *packet.Writer) { w.WriteH(msgCastFailWorld); w.WriteC(0) })
	}()
	started := time.Now()
	err := run.opCastAttack(c, 10, 555, 32022, 32020)
	if !errors.Is(err, errRejected) || !strings.Contains(err.Error(), "msg 280") || time.Since(started) > 200*time.Millisecond {
		t.Fatalf("MP 已扣後的 msg 280 應為 rejected: %v (%v)", err, time.Since(started))
	}
}

// 截止已過且成功／拒絕封包已在 waiter 通道中（送出本身跨過截止、或計時器與 buffered 封包同時就緒）：
// 每個共用截止的等待器都必須回 errTimeout，不得回成功、rejected 或 interrupted。反覆呼叫以覆蓋 select 的隨機分支。
func TestWorldExpiredDeadlineWithBufferedEvidenceStaysTimeout(t *testing.T) {
	run, c, obs, _ := pveTestRun(t, "")
	defer close(c.packets)
	defer close(obs.packets)
	manaPkt := buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(95); w.WriteD(500) })
	failPkt := buildRaw(opMessageCode, func(w *packet.Writer) { w.WriteH(msgCastFailWorld); w.WriteC(0) })
	actionPkt := buildRaw(opWorldAttack, func(w *packet.Writer) { w.WriteC(18); w.WriteD(c.charID); w.WriteD(555); w.WriteH(1) })
	effectPkt := buildRaw(opWorldEffect, func(w *packet.Writer) { w.WriteD(c.charID); w.WriteH(744) })
	diag := func() string { return " [diag]" }
	for i := 0; i < 20; i++ {
		past := time.Now().Add(-time.Millisecond)
		sent := past.Add(-run.cfg.OpTimeout)
		// waitUntil：成功封包已在通道
		w := c.expect(predOpcode(opWorldMana))
		w.ch <- manaPkt
		if _, err := c.waitUntil(w, past, c.isDead); !errors.Is(err, errTimeout) {
			t.Fatalf("waitUntil #%d：截止後的成功不得回成功: %v", i, err)
		}
		// waitCastOutcome：MP 受理已在通道 ／ 拒絕已在通道
		tr, mana := c.expectManaDrop()
		fail := c.expect(predMessage(msgCastFailWorld))
		mana.ch <- manaPkt
		if err := run.waitCastOutcome(c, mana, fail, tr, past, sent, diag); !errors.Is(err, errTimeout) {
			t.Fatalf("waitCastOutcome #%d：截止後的受理不得回成功: %v", i, err)
		}
		tr, mana = c.expectManaDrop()
		fail = c.expect(predMessage(msgCastFailWorld))
		fail.ch <- failPkt
		if err := run.waitCastOutcome(c, mana, fail, tr, past, sent, diag); !errors.Is(err, errTimeout) || errors.Is(err, errRejected) {
			t.Fatalf("waitCastOutcome #%d：截止後的拒絕不得分類 rejected: %v", i, err)
		}
		// waitActionOrReject：動作已在通道 ／ 拒絕已在通道
		action := c.expect(predAttackBy(c.charID, 555, 18))
		fail = c.expect(predMessage(msgCastFailWorld))
		action.ch <- actionPkt
		if _, err := run.waitActionOrReject(c, action, fail, sent, past, func() error { return nil }); !errors.Is(err, errTimeout) {
			t.Fatalf("waitActionOrReject #%d：截止後的動作不得回成功: %v", i, err)
		}
		action = c.expect(predAttackBy(c.charID, 555, 18))
		fail = c.expect(predMessage(msgCastFailWorld))
		fail.ch <- failPkt
		if _, err := run.waitActionOrReject(c, action, fail, sent, past, func() error { return nil }); !errors.Is(err, errTimeout) || errors.Is(err, errRejected) {
			t.Fatalf("waitActionOrReject #%d：截止後的拒絕不得分類 rejected: %v", i, err)
		}
		// waitHealEvidence：三證據齊備（施法前已滿血）已在通道 ／ 拒絕已在通道
		tr, mana = c.expectManaDrop()
		fail = c.expect(predMessage(msgCastFailWorld))
		self := c.expect(predEffectOn(c.charID))
		mana.ch <- manaPkt
		self.ch <- effectPkt
		if err := run.waitHealEvidence(c, mana, fail, self, sent, past, c.hpIncreases(), true, tr, nil); !errors.Is(err, errTimeout) {
			t.Fatalf("waitHealEvidence #%d：截止後齊備的證據不得回成功: %v", i, err)
		}
		tr, mana = c.expectManaDrop()
		fail = c.expect(predMessage(msgCastFailWorld))
		self = c.expect(predEffectOn(c.charID))
		fail.ch <- failPkt
		if err := run.waitHealEvidence(c, mana, fail, self, sent, past, c.hpIncreases(), true, tr, nil); !errors.Is(err, errTimeout) || errors.Is(err, errRejected) {
			t.Fatalf("waitHealEvidence #%d：截止後的拒絕不得分類 rejected: %v", i, err)
		}
	}
	if c.sentTotal.Load() != 0 {
		t.Fatal("等待器測試不送封包")
	}
}

// ---- 施法受理 ack 合法節奏 ----

// 伺服器全域施法冷卻（PlayerInfo.SkillDelayUntil）自「處理」時間起算：skill_list.yaml 技能 10 reuse_delay=0 →
// system/skill.go 以 1000ms 代入；技能 1（初級治癒術）reuse_delay=10。攻擊與治療共用同一個冷卻。
// 上一次施法的受理（MP 下降）若因伺服器停頓晚到，bot 只看送出間隔（1500ms）會在冷卻未滿時補送，被 handler/skill.go
// 與 processSkill 的 SkillDelayUntil 檢查靜默丟棄而真逾時。此測試在舊碼為紅：治療在攻擊 ack 後 900ms 就送出。
func TestWorldCastPaceHonoursServerCooldownAfterLateAttackAck(t *testing.T) {
	run, c, obs, st := pveTestRun(t, "")
	defer close(c.packets)
	defer close(obs.packets)
	run.cfg.OpTimeout = time.Second
	putMob(c, 555, 32022, 32020)
	go func() {
		time.Sleep(600 * time.Millisecond) // 伺服器停頓：受理晚 600ms
		c.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(95); w.WriteD(500) })
		c.packets <- buildRaw(opWorldAttack, func(w *packet.Writer) { w.WriteC(18); w.WriteD(c.charID); w.WriteD(555); w.WriteH(1) })
	}()
	sentAt := time.Now()
	st.lastCast = sentAt // pveStep 送出施法前以 pace 記下送出時間
	if err := run.opCastAttack(c, 10, 555, 32022, 32020); err != nil {
		t.Fatalf("延遲受理的攻擊施法應成功: %v", err)
	}
	ackAt := time.Now()
	// 接著回血路徑施放治療：合法 not-before 是攻擊 ack＋1000ms＋1ms，不是攻擊送出＋1500ms
	c.packets <- buildRaw(opWorldHP, func(w *packet.Writer) { w.WriteD(300); w.WriteD(800) })
	waitCond(t, "HP 300", func() bool { hp, _, _, _ := c.vitals(); return hp == 300 })
	st.needsHealRecovery = true
	var healSentAt time.Time
	go func() {
		waitCond(t, "治療送出", func() bool { return c.sentTotal.Load() >= 2 })
		healSentAt = time.Now()
		c.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(91); w.WriteD(500) })
		c.packets <- buildRaw(opWorldEffect, func(w *packet.Writer) { w.WriteD(c.charID); w.WriteH(744) })
		c.packets <- buildRaw(opWorldHP, func(w *packet.Writer) { w.WriteD(700); w.WriteD(800) })
	}()
	op, acted, err := run.recoverHP(contextWithTimeout(t), c, st)
	if op != "cast_heal" || !acted || err != nil {
		t.Fatalf("治療應送出並成功: %s %v %v", op, acted, err)
	}
	if gap := healSentAt.Sub(ackAt); gap < 1000*time.Millisecond || gap > 1400*time.Millisecond {
		t.Fatalf("治療須等到攻擊 ack＋1000ms 之後才送（伺服器冷卻自處理時間起算），實際 ack 後 %v（送出後 %v）", gap, healSentAt.Sub(sentAt))
	}
}

// 正常低延遲 ack（30ms）：下一次施法仍由 1500ms 送出間隔主導，不因 ack 下限額外降速。
func TestWorldCastPaceNormalAckKeepsSendInterval(t *testing.T) {
	run, c, obs, st := pveTestRun(t, "")
	defer close(c.packets)
	defer close(obs.packets)
	putMob(c, 555, 32022, 32020)
	go func() {
		time.Sleep(30 * time.Millisecond)
		c.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(95); w.WriteD(500) })
		c.packets <- buildRaw(opWorldAttack, func(w *packet.Writer) { w.WriteC(18); w.WriteD(c.charID); w.WriteD(555); w.WriteH(1) })
	}()
	sentAt := time.Now()
	st.lastCast = sentAt
	if err := run.opCastAttack(c, 10, 555, 32022, 32020); err != nil {
		t.Fatalf("攻擊施法應成功: %v", err)
	}
	// 1500ms 間隔已幾乎過完：把 lastCast 回撥，ack 下限 (ack+1001) 早於送出間隔 → 立刻放行
	st.lastCast = time.Now().Add(-1490 * time.Millisecond)
	c.setCastAckForTest(time.Now().Add(-1200*time.Millisecond), time.Second)
	started := time.Now()
	if !run.paceCast(contextWithTimeout(t), st, c) || time.Since(started) > 200*time.Millisecond {
		t.Fatalf("正常 ack 不得額外降速: 等了 %v", time.Since(started))
	}
}

// paceCast 下限：攻擊（1000ms）與治療（10ms）交錯共用同一個冷卻；無 ack 只看送出間隔；取消 ctx 立即返回。
func TestWorldCastPaceInterleavedSkillsShareCooldown(t *testing.T) {
	run, c, obs, st := pveTestRun(t, "")
	defer close(c.packets)
	defer close(obs.packets)
	ctx := contextWithTimeout(t)
	// 上一筆是治療（冷卻 10ms）ack 在 50ms 前、送出 2s 前 → 攻擊不須等
	st.lastCast = time.Now().Add(-2 * time.Second)
	c.setCastAckForTest(time.Now().Add(-50*time.Millisecond), 10*time.Millisecond)
	started := time.Now()
	if !run.paceCast(ctx, st, c) || time.Since(started) > 100*time.Millisecond {
		t.Fatalf("治療冷卻只有 10ms，不得等待: %v", time.Since(started))
	}
	// 上一筆是攻擊（冷卻 1000ms）ack 在 700ms 前、送出 2s 前 → 下一次（不論攻擊或治療）須等到 ack+1001ms（約 300ms）
	st.lastCast = time.Now().Add(-2 * time.Second)
	c.setCastAckForTest(time.Now().Add(-700*time.Millisecond), time.Second)
	started = time.Now()
	if !run.paceCast(ctx, st, c) {
		t.Fatal("pace 應成功")
	}
	if el := time.Since(started); el < 295*time.Millisecond || el > 600*time.Millisecond {
		t.Fatalf("攻擊 ack 後須等到 ack+1001ms: 等了 %v", el)
	}
	if time.Since(st.lastCast) > 50*time.Millisecond {
		t.Fatalf("lastCast 應更新為本次送出時間: %v", st.lastCast)
	}
	// 無 ack：只看送出間隔
	run2, c2, obs2, st2 := pveTestRun(t, "")
	defer close(c2.packets)
	defer close(obs2.packets)
	st2.lastCast = time.Now().Add(-2 * time.Second)
	started = time.Now()
	if !run2.paceCast(ctx, st2, c2) || time.Since(started) > 100*time.Millisecond {
		t.Fatalf("無 ack 記錄只看送出間隔: %v", time.Since(started))
	}
	// 取消 ctx：立即回 false
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	st2.lastCast = time.Now()
	c2.setCastAckForTest(time.Now(), time.Second)
	started = time.Now()
	if run2.paceCast(cctx, st2, c2) || time.Since(started) > 300*time.Millisecond {
		t.Fatalf("取消 ctx 應立刻回 false: %v", time.Since(started))
	}
}

// ack 只在「MP 下降受理」到達時記錄（不等第二階段成功）：受理後目標失效（target_lost）仍記 ack 與該技能冷卻；
// 未受理逾時不更新；治療受理即記（即使之後證據不足逾時）。
func TestWorldCastAckRecordedOnAcceptanceOnly(t *testing.T) {
	run, c, obs, _ := pveTestRun(t, "")
	defer close(c.packets)
	defer close(obs.packets)
	run.cfg.OpTimeout = 300 * time.Millisecond
	if at, _ := c.castAck(); !at.IsZero() {
		t.Fatal("前置：尚無 ack")
	}
	// 未受理逾時：不記
	putMob(c, 555, 32022, 32020)
	if err := run.opCastAttack(c, 10, 555, 32022, 32020); !errors.Is(err, errTimeout) {
		t.Fatalf("無回應應為逾時: %v", err)
	}
	if at, _ := c.castAck(); !at.IsZero() {
		t.Fatal("未受理不得記 ack")
	}
	// 受理後目標死亡：target_lost，但 ack 已記、冷卻為攻擊技能 1000ms
	go func() {
		time.Sleep(30 * time.Millisecond)
		c.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(95); w.WriteD(500) })
		time.Sleep(20 * time.Millisecond)
		c.packets <- buildRaw(opWorldAction, func(w *packet.Writer) { w.WriteD(555); w.WriteC(actionCodeDie) })
	}()
	started := time.Now()
	if err := run.opCastAttack(c, 10, 555, 32022, 32020); !errors.Is(err, errTargetLost) {
		t.Fatalf("受理後目標死亡應為 target_lost: %v", err)
	}
	at, delay := c.castAck()
	if at.IsZero() || at.Before(started) || delay != time.Second {
		t.Fatalf("受理即記 ack（攻擊冷卻 1000ms）: %v %v", at, delay)
	}
	// 治療：受理（MP 下降）即記為治療冷卻 10ms，之後缺特效／HP 證據逾時也不回改
	run2, c2, obs2 := healTestRun(t)
	defer close(c2.packets)
	defer close(obs2.packets)
	run2.cfg.OpTimeout = 300 * time.Millisecond
	go func() {
		time.Sleep(30 * time.Millisecond)
		c2.packets <- buildRaw(opWorldMana, func(w *packet.Writer) { w.WriteD(96); w.WriteD(500) })
	}()
	started = time.Now()
	if err := run2.opCastHeal(c2, obs2, 1); !errors.Is(err, errTimeout) {
		t.Fatalf("缺特效與 HP 證據應逾時: %v", err)
	}
	at, delay = c2.castAck()
	if at.IsZero() || at.Before(started) || at.Sub(started) > 200*time.Millisecond || delay != 10*time.Millisecond {
		t.Fatalf("治療受理即記 ack（冷卻 10ms），不等第二階段: %v %v", at.Sub(started), delay)
	}
}

// manifest pace.cast_reuse_attack_ms／cast_reuse_heal_ms：省略 → 1000／10（skill_list.yaml 技能 10 reuse_delay=0 → skill.go 代入 1000；技能 1 reuse_delay=10）；
// 明示保留；未知欄位仍拒絕。
func TestWorldManifestCastReuseDefaults(t *testing.T) {
	m := exampleWorldManifest()
	m.Pace.CastReuseAttackMS, m.Pace.CastReuseHealMS = 0, 0
	loaded, err := loadWorldManifest(writeManifest(t, m))
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Pace.CastReuseAttackMS != 1000 || loaded.Pace.CastReuseHealMS != 10 {
		t.Fatalf("省略應預設 1000／10: %d %d", loaded.Pace.CastReuseAttackMS, loaded.Pace.CastReuseHealMS)
	}
	m.Pace.CastReuseAttackMS, m.Pace.CastReuseHealMS = 1200, 30
	loaded, err = loadWorldManifest(writeManifest(t, m))
	if err != nil || loaded.Pace.CastReuseAttackMS != 1200 || loaded.Pace.CastReuseHealMS != 30 {
		t.Fatalf("明示值應保留: %d %d %v", loaded.Pace.CastReuseAttackMS, loaded.Pace.CastReuseHealMS, err)
	}
	path := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(path, []byte(`{"schema_version":1,"actors":[],"pace":{"cast_reuse_ms":1000}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadWorldManifest(path); err == nil || !strings.Contains(err.Error(), "unknown") {
		t.Fatalf("pace 內未知欄位仍應拒絕: %v", err)
	}
}
