package system

import (
	stdnet "net"
	"testing"
	"time"

	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/handler"
	l1net "github.com/l1jgo/server/internal/net"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

// 覺醒回歸：對照 Java L1JTW-Eddy model/L1Awake.java、MpReductionByAwake.java、
// L1SkillUse.java:463-469 / 1419-1426、C_ItemUSe.usePolyScroll、L1ArmorSet.PolymorphEffect。

const awakeTestBookItemID = 49157 // 龍騎士書板（skill_list.yaml item_consume_id）

func newAwakeTestSystem(t *testing.T, ws *world.State) *SkillSystem {
	t.Helper()
	s := newSkillBuffTestSystem(t, ws)
	polys, err := data.LoadPolymorphTable("../../data/yaml/polymorph_list.yaml")
	if err != nil {
		t.Fatalf("載入變身資料失敗: %v", err)
	}
	s.deps.Polys = polys
	s.deps.Polymorph = NewPolymorphSystem(s.deps)
	return s
}

// newAwakeTestSession 覺醒一次施放會送出十餘個封包（狀態、HP、抗性、變身、動作、效果），
// 預設 8 格輸出佇列會觸發 FlushOutput 背壓關閉 session，故放大佇列。
func newAwakeTestSession(t *testing.T, id uint64) *l1net.Session {
	t.Helper()
	client, server := stdnet.Pipe()
	t.Cleanup(func() {
		_ = client.Close()
	})
	sess := l1net.NewSession(server, id, 64, 64, 0, zap.NewNop())
	t.Cleanup(sess.Close)
	return sess
}

func newAwakeTestPlayer(t *testing.T, ws *world.State, sessionID uint64, charID int32, spells ...int32) *world.PlayerInfo {
	t.Helper()
	p := addSkillTestPlayer(ws, &world.PlayerInfo{
		SessionID: sessionID, Session: newAwakeTestSession(t, sessionID), CharID: charID, Name: "awake",
		X: 100, Y: 100, MapID: 4, HP: 300, MaxHP: 300, MP: 100, MaxMP: 100, Level: 60,
		ClassID: 6671, ClassType: 5,
		Str: 18, Dex: 18, Con: 18, Wis: 18, Intel: 18, Cha: 18, AC: -10, MR: 20,
		KnownSpells: spells,
	})
	p.Inv.AddItem(awakeTestBookItemID, 50, "龍騎士書板", 0, 0, true, 1)
	return p
}

func castAwake(s *SkillSystem, p *world.PlayerInfo, skillID int32) {
	p.SkillDelayUntil = time.Time{} // 略過全域施法冷卻，聚焦覺醒本身的規則
	s.processSkill(handler.SkillRequest{SessionID: p.SessionID, SkillID: skillID, TargetID: p.CharID})
}

func TestAwakeAntharasAppliesJavaStatsPolyAndRecastRemoves(t *testing.T) {
	ws := world.NewState()
	s := newAwakeTestSystem(t, ws)
	p := newAwakeTestPlayer(t, ws, 1, 1001, 185)
	viewer := addSkillTestPlayer(ws, &world.PlayerInfo{
		SessionID: 2, Session: newAwakeTestSession(t, 2), CharID: 1002, Name: "viewer", X: 101, Y: 100, MapID: 4,
	})
	baseMaxHP, baseAC, baseMP := p.MaxHP, p.AC, p.MP

	castAwake(s, p, 185)

	if !p.HasBuff(185) {
		t.Fatal("施放 185 後應有覺醒狀態")
	}
	if got := p.AwakeSkillID(); got != 185 {
		t.Fatalf("AwakeSkillID 應為 185，得 %d", got)
	}
	if p.MaxHP != baseMaxHP+127 {
		t.Fatalf("Java addMaxHp(127)：MaxHP 應 %d，得 %d", baseMaxHP+127, p.MaxHP)
	}
	if p.AC != baseAC-12 {
		t.Fatalf("Java addAc(-12)：AC 應 %d，得 %d", baseAC-12, p.AC)
	}
	if buff := p.GetBuff(185); buff.TicksLeft != 0 || !buff.ExpiresAt.IsZero() {
		t.Fatalf("Java 覺醒不走 setSkillEffect，應為永久 buff，得 ticks=%d expires=%v", buff.TicksLeft, buff.ExpiresAt)
	}
	if p.TempCharGfx != world.AwakePolyID || p.PolyID != world.AwakePolyID {
		t.Fatalf("Java L1Awake.doPoly 固定 6894，得 gfx=%d poly=%d", p.TempCharGfx, p.PolyID)
	}
	if p.MP != baseMP-1 {
		t.Fatalf("Java useConsume 扣 mpConsume=1，MP 應 %d，得 %d", baseMP-1, p.MP)
	}
	if !hasSkillEffectPacket(drainSkillTestPackets(viewer.Session), p.CharID, 6975) {
		t.Fatal("Java sendGrfx：啟動覺醒應廣播技能效果 6975")
	}

	// 再次施放 → 解除（Java L1Awake.start: skillId == getAwakeSkillId → stop），不播放效果
	castAwake(s, p, 185)
	if p.HasBuff(185) || p.AwakeSkillID() != 0 {
		t.Fatal("再次施放同一覺醒應解除")
	}
	if p.MaxHP != baseMaxHP || p.AC != baseAC {
		t.Fatalf("解除後應還原：MaxHP=%d AC=%d", p.MaxHP, p.AC)
	}
	if p.TempCharGfx != 0 || p.PolyID != 0 {
		t.Fatalf("Java undoPoly 應還原外觀，得 gfx=%d poly=%d", p.TempCharGfx, p.PolyID)
	}
	if hasSkillEffectPacket(drainSkillTestPackets(viewer.Session), p.CharID, 6975) {
		t.Fatal("Java sendGrfx：再施放解除時 awakeSkillId 已為 0，不應播放效果")
	}
	if p.MP != baseMP-2 {
		t.Fatalf("Java 解除同樣經過 useConsume，MP 應 %d，得 %d", baseMP-2, p.MP)
	}
}

func TestAwakeFafurionAndValakasJavaStats(t *testing.T) {
	ws := world.NewState()
	s := newAwakeTestSystem(t, ws)
	p := newAwakeTestPlayer(t, ws, 1, 1001, 190, 195)
	base := *p

	castAwake(s, p, 190)
	if p.MR != base.MR+30 {
		t.Fatalf("Java addMr(30)：MR 應 %d，得 %d", base.MR+30, p.MR)
	}
	for name, got := range map[string][2]int16{
		"fire": {p.FireRes, base.FireRes}, "water": {p.WaterRes, base.WaterRes},
		"wind": {p.WindRes, base.WindRes}, "earth": {p.EarthRes, base.EarthRes},
	} {
		if got[0] != got[1]+30 {
			t.Fatalf("Java 四屬性 +30：%s 應 %d，得 %d", name, got[1]+30, got[0])
		}
	}
	if p.HasBuff(169) {
		t.Fatal("Java L1Awake 不設定 169，法利昂覺醒不應連帶套用 Physical Power")
	}
	castAwake(s, p, 190) // 解除
	if p.MR != base.MR || p.FireRes != base.FireRes || p.AwakeSkillID() != 0 {
		t.Fatalf("法利昂解除後應還原：MR=%d fire=%d awake=%d", p.MR, p.FireRes, p.AwakeSkillID())
	}

	castAwake(s, p, 195)
	if p.Str != base.Str+5 || p.Con != base.Con+5 || p.Dex != base.Dex+5 ||
		p.Cha != base.Cha+5 || p.Intel != base.Intel+5 || p.Wis != base.Wis+5 {
		t.Fatalf("Java 六屬性 +5：str=%d con=%d dex=%d cha=%d int=%d wis=%d",
			p.Str, p.Con, p.Dex, p.Cha, p.Intel, p.Wis)
	}
	castAwake(s, p, 195)
	if p.Str != base.Str || p.Wis != base.Wis || p.AwakeSkillID() != 0 {
		t.Fatalf("巴拉卡斯解除後應還原：str=%d wis=%d awake=%d", p.Str, p.Wis, p.AwakeSkillID())
	}
}

func TestAwakeBlocksOtherSkillsWithMessage1385(t *testing.T) {
	ws := world.NewState()
	s := newAwakeTestSystem(t, ws)
	p := newAwakeTestPlayer(t, ws, 1, 1001, 185, 190, 9)
	castAwake(s, p, 185)
	drainSkillTestPackets(p.Session)
	mpBefore := p.MP

	// 其他覺醒：Java L1SkillUse:463 → 1385，不扣資源、原覺醒保留
	castAwake(s, p, 190)
	if !hasServerMessage(drainSkillTestPackets(p.Session), 1385) {
		t.Fatal("覺醒中施放其他覺醒應回 1385")
	}
	if p.HasBuff(190) || !p.HasBuff(185) {
		t.Fatal("覺醒互斥：190 不應套用，185 應保留")
	}
	if p.MP != mpBefore {
		t.Fatalf("1385 拒絕在消耗前，MP 不應變動（%d → %d）", mpBefore, p.MP)
	}

	// 一般技能（解毒術 9）
	p.PoisonType = 1
	castAwake(s, p, 9)
	if !hasServerMessage(drainSkillTestPackets(p.Session), 1385) || p.PoisonType != 1 {
		t.Fatal("覺醒中施放非覺醒技能應回 1385 且無效果")
	}
}

func TestAwakeBlocksSkillLikeJavaValakasExceptions(t *testing.T) {
	p := &world.PlayerInfo{}
	p.AddBuff(&world.ActiveBuff{SkillID: 195})
	for _, id := range []int32{184, 189, 194, 195} {
		if awakeBlocksSkillLikeJava(p, id) {
			t.Fatalf("Java 巴拉卡斯覺醒放行 %d", id)
		}
	}
	for _, id := range []int32{185, 190, 9, 67} {
		if !awakeBlocksSkillLikeJava(p, id) {
			t.Fatalf("巴拉卡斯覺醒應擋下 %d", id)
		}
	}
	p = &world.PlayerInfo{}
	p.AddBuff(&world.ActiveBuff{SkillID: 185})
	if awakeBlocksSkillLikeJava(p, 185) || !awakeBlocksSkillLikeJava(p, 184) {
		t.Fatal("安塔瑞斯覺醒只放行 185 本身")
	}
	if awakeBlocksSkillLikeJava(&world.PlayerInfo{}, 9) {
		t.Fatal("未覺醒不應擋技能")
	}
}

func TestAwakeMPDrainEveryFourSecondsAndStopsWhenExhausted(t *testing.T) {
	ws := world.NewState()
	s := newAwakeTestSystem(t, ws)
	p := newAwakeTestPlayer(t, ws, 1, 1001, 185)
	castAwake(s, p, 185)
	p.MP = 20

	for i := 0; i < world.AwakeMPDrainTicks-1; i++ {
		s.tickPlayerBuffs(p)
	}
	if p.MP != 20 {
		t.Fatalf("Java INTERVAL_BY_AWAKE 4000ms：未滿 20 tick 不應扣 MP，得 %d", p.MP)
	}
	s.tickPlayerBuffs(p)
	if p.MP != 12 {
		t.Fatalf("Java decreaseMp 每週期扣 8：應 12，得 %d", p.MP)
	}
	for i := 0; i < world.AwakeMPDrainTicks; i++ {
		s.tickPlayerBuffs(p)
	}
	if p.MP != 4 || !p.HasBuff(185) {
		t.Fatalf("MP 4 仍 >= 0，覺醒應持續：mp=%d awake=%v", p.MP, p.HasBuff(185))
	}
	for i := 0; i < world.AwakeMPDrainTicks; i++ {
		s.tickPlayerBuffs(p)
	}
	if p.MP != 0 {
		t.Fatalf("Java newMp < 0 → 0，得 %d", p.MP)
	}
	if p.HasBuff(185) || p.TempCharGfx != 0 || p.MaxHP != 300 {
		t.Fatalf("MP 耗盡應 L1Awake.stop：awake=%v gfx=%d maxhp=%d", p.HasBuff(185), p.TempCharGfx, p.MaxHP)
	}
}

func TestAwakeSurvivesDeathAndPausesDrainWhileDead(t *testing.T) {
	ws := world.NewState()
	s := newAwakeTestSystem(t, ws)
	p := newAwakeTestPlayer(t, ws, 1, 1001, 185)
	castAwake(s, p, 185)
	p.MP = 50

	// Java L1PcInstance.Death 不呼叫 L1Awake.stop：死亡清 buff 時保留覺醒
	p.Dead = true
	s.ClearAllBuffsOnDeath(p)
	if !p.HasBuff(185) || p.MaxHP != 427 || p.TempCharGfx != world.AwakePolyID {
		t.Fatalf("死亡不應解除覺醒：awake=%v maxhp=%d gfx=%d", p.HasBuff(185), p.MaxHP, p.TempCharGfx)
	}
	// Java MpReductionByAwake.run: isDead → return
	for i := 0; i < world.AwakeMPDrainTicks*3; i++ {
		s.tickPlayerBuffs(p)
	}
	if p.MP != 50 {
		t.Fatalf("死亡期間不應扣 MP，得 %d", p.MP)
	}
	// 復活後繼續消耗
	p.Dead = false
	for i := 0; i < world.AwakeMPDrainTicks; i++ {
		s.tickPlayerBuffs(p)
	}
	if p.MP != 42 {
		t.Fatalf("復活後應恢復扣 MP：應 42，得 %d", p.MP)
	}
}

func TestAwakeNotCancellableButGMClearRemovesAndRestores(t *testing.T) {
	ws := world.NewState()
	s := newAwakeTestSystem(t, ws)
	p := newAwakeTestPlayer(t, ws, 1, 1001, 195)
	castAwake(s, p, 195)
	baseStr := p.Str - 5

	// Java L1BuffUtil.isNotCancelable 含三覺醒：相消術不解除
	s.cancelAllBuffs(p)
	if !p.HasBuff(195) || p.Str != baseStr+5 {
		t.Fatalf("相消術不應解除覺醒：awake=%v str=%d", p.HasBuff(195), p.Str)
	}

	// GM 清除：還原屬性、解除 6894 外觀
	s.GMClearAllStatuses(p)
	if p.HasBuff(195) || p.Str != baseStr || p.TempCharGfx != 0 || p.AwakeMPTicks != 0 {
		t.Fatalf("GM 清除應完整還原：awake=%v str=%d gfx=%d ticks=%d",
			p.HasBuff(195), p.Str, p.TempCharGfx, p.AwakeMPTicks)
	}
}

func TestAwakeBlocksPolymorphWithMessage1384(t *testing.T) {
	ws := world.NewState()
	s := newAwakeTestSystem(t, ws)
	p := newAwakeTestPlayer(t, ws, 1, 1001, 185)
	castAwake(s, p, 185)
	drainSkillTestPackets(p.Session)
	poly := s.deps.Polymorph

	// 卷軸／NPC／套裝變身 → 1384 且外觀保留 6894
	poly.DoPoly(p, 6400, 1800, data.PolyCauseMagic)
	if !hasServerMessage(drainSkillTestPackets(p.Session), 1384) || p.TempCharGfx != world.AwakePolyID {
		t.Fatalf("覺醒中變身應回 1384 並保留 6894，得 gfx=%d", p.TempCharGfx)
	}

	// 套裝解除／其他 undoPoly 路徑（Java PolymorphEffect.cancelEffect → 1384）
	poly.UndoPoly(p)
	if !hasServerMessage(drainSkillTestPackets(p.Session), 1384) || p.TempCharGfx != world.AwakePolyID {
		t.Fatalf("覺醒中外部解除變身應回 1384 並保留 6894，得 gfx=%d", p.TempCharGfx)
	}

	// 變身卷軸（含取消變身）不消耗、回 1384
	scroll := p.Inv.AddItem(40088, 1, "變形卷軸", 0, 0, true, 1)
	poly.UsePolyScroll(p.Session, p, scroll, "")
	if !hasServerMessage(drainSkillTestPackets(p.Session), 1384) || p.Inv.FindByItemID(40088) == nil {
		t.Fatal("Java usePolyScroll 覺醒中回 1384 且 return false（不消耗卷軸）")
	}

	// 覺醒解除後才可變身
	castAwake(s, p, 185)
	poly.DoPoly(p, 6400, 1800, data.PolyCauseMagic)
	if p.TempCharGfx != 6400 {
		t.Fatalf("解除覺醒後應可變身，得 gfx=%d", p.TempCharGfx)
	}
}

func TestAwakeKillsExistingShapeChangeAndIsNotPersisted(t *testing.T) {
	ws := world.NewState()
	s := newAwakeTestSystem(t, ws)
	p := newAwakeTestPlayer(t, ws, 1, 1001, 185)
	s.deps.Polymorph.DoPoly(p, 6400, 1800, data.PolyCauseMagic)
	if !p.HasBuff(handler.SkillShapeChange) {
		t.Fatal("前置：應有變形術 buff")
	}

	castAwake(s, p, 185)
	// Java L1Awake.doPoly: killSkillEffectTimer(SHAPE_CHANGE) 後固定 6894
	if p.HasBuff(handler.SkillShapeChange) || p.TempCharGfx != world.AwakePolyID {
		t.Fatalf("覺醒應清除既有變形術並改為 6894：shape=%v gfx=%d", p.HasBuff(handler.SkillShapeChange), p.TempCharGfx)
	}

	// Java 覺醒只存在記憶體（重登歸零）：Go 不寫入 buff 存檔列
	for _, row := range handler.BuffRowsFromPlayer(p) {
		if world.IsAwakeSkill(row.SkillID) {
			t.Fatalf("覺醒不應持久化，得 skill=%d", row.SkillID)
		}
	}
}

// 實際 YAML 的 6894（Java polymorphs 列 '6894','awake',1,751,4095,1,7）：
// cause=7 所有來源皆可、weapon_equip=751 排除矛(16)/弓(256)/鎖鏈劍(1024)、armor 4095 全可。
func TestAwakePolyTemplateMatchesJavaRow(t *testing.T) {
	polys, err := data.LoadPolymorphTable("../../data/yaml/polymorph_list.yaml")
	if err != nil {
		t.Fatalf("載入變身資料失敗: %v", err)
	}
	poly := polys.GetByID(world.AwakePolyID)
	if poly == nil {
		t.Fatal("polymorph_list.yaml 應含 6894")
	}
	for _, cause := range []int{data.PolyCauseMagic, data.PolyCauseGM, data.PolyCauseNPC} {
		if !poly.IsMatchCause(cause) {
			t.Fatalf("6894 cause=7 應接受 cause %d", cause)
		}
	}
	for _, w := range []string{"dagger", "sword", "two_hand_sword", "axe", "staff", "edoryu", "claw", "kiringku"} {
		if !poly.IsWeaponEquipable(w) {
			t.Fatalf("6894 weapon_equip=751 應允許 %s", w)
		}
	}
	for _, w := range []string{"spear", "bow", "chainsword"} {
		if poly.IsWeaponEquipable(w) {
			t.Fatalf("6894 weapon_equip=751 不應允許 %s", w)
		}
	}
	if !poly.CanUseSkill {
		t.Fatal("6894 isSkillUse=1：變身中應可施法（否則連解除覺醒都會被 285 擋下）")
	}
}

// 邊界：玩家已透過一般變身／GM 變成 6894 且仍有 67 計時。
// Java L1Awake.doPoly 無條件 killSkillEffectTimer(67)；Go 若未先清 67，applyPoly→UndoPoly 會被覺醒守衛擋下，
// 殘留的 67 到期後會誤解除覺醒外觀。
func TestAwakeStartClearsExistingShapeChangeTimerWhenAlreadyPoly6894(t *testing.T) {
	ws := world.NewState()
	s := newAwakeTestSystem(t, ws)
	p := newAwakeTestPlayer(t, ws, 1, 1001, 185)
	s.deps.Polymorph.DoPoly(p, world.AwakePolyID, 1800, data.PolyCauseGM)
	if !p.HasBuff(handler.SkillShapeChange) || p.TempCharGfx != world.AwakePolyID {
		t.Fatal("前置：應為 6894 且帶 67 計時")
	}
	drainSkillTestPackets(p.Session)

	castAwake(s, p, 185)
	if p.HasBuff(handler.SkillShapeChange) {
		t.Fatal("啟動覺醒應清除既有 67 計時")
	}
	if !p.HasBuff(185) || p.TempCharGfx != world.AwakePolyID || p.MaxHP != 427 {
		t.Fatalf("覺醒應正常啟動：awake=%v gfx=%d maxhp=%d", p.HasBuff(185), p.TempCharGfx, p.MaxHP)
	}
	if hasServerMessage(drainSkillTestPackets(p.Session), 1384) {
		t.Fatal("啟動覺醒不應對自己送出 1384")
	}

	// 舊 67 若未清除，9000 tick 後到期會走 UndoPoly；此處確認長時間 tick 不影響覺醒外觀
	p.MP = 1_000_000
	for i := 0; i < 1800*5+5; i++ {
		s.tickPlayerBuffs(p)
	}
	if !p.HasBuff(185) || p.TempCharGfx != world.AwakePolyID {
		t.Fatalf("長時間後覺醒與 6894 應仍在：awake=%v gfx=%d", p.HasBuff(185), p.TempCharGfx)
	}

	castAwake(s, p, 185)
	if p.TempCharGfx != 0 || p.HasBuff(185) {
		t.Fatalf("解除覺醒應回原外觀：gfx=%d", p.TempCharGfx)
	}
}
