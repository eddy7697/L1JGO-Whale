package system

import (
	"testing"

	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/world"
)

// Java 沒有 .undopoly；GM 相關路徑（L1Poly → L1PolyMorph.doPoly、L1PolyMorph.undoPoly 直接呼叫）
// 都沒有覺醒 1384 檢查。GM 解除只還原外觀，覺醒狀態與 MP 消耗照舊。
func TestAwakeGMUndoPolyBypassesGuardAndKeepsAwake(t *testing.T) {
	ws := world.NewState()
	s := newAwakeTestSystem(t, ws)
	p := newAwakeTestPlayer(t, ws, 1, 1001, 185)
	viewer := addSkillTestPlayer(ws, &world.PlayerInfo{
		SessionID: 2, Session: newAwakeTestSession(t, 2), CharID: 1002, Name: "viewer", X: 101, Y: 100, MapID: 4,
	})
	castAwake(s, p, 185)
	drainSkillTestPackets(p.Session)
	drainSkillTestPackets(viewer.Session)
	poly := s.deps.Polymorph
	mpBefore := p.MP

	poly.GMUndoPoly(p)

	if p.TempCharGfx != 0 || p.PolyID != 0 {
		t.Fatalf("GM 解除應還原外觀，得 gfx=%d poly=%d", p.TempCharGfx, p.PolyID)
	}
	if hasServerMessage(drainSkillTestPackets(p.Session), 1384) {
		t.Fatal("GM 解除不應回 1384")
	}
	if !hasVisualShowIDPacket(drainSkillTestPackets(viewer.Session), packet.S_OPCODE_POLY, p.CharID) {
		t.Fatal("存活玩家 GM 解除應廣播 S_ChangeShape")
	}
	if !p.HasBuff(185) || p.AwakeSkillID() != 185 {
		t.Fatal("GM 解除變身不應停止覺醒（Java GM 路徑不呼叫 L1Awake.stop）")
	}
	for i := 0; i < world.AwakeMPDrainTicks; i++ {
		s.tickPlayerBuffs(p)
	}
	if p.MP != mpBefore-world.AwakeMPDrainAmount {
		t.Fatalf("GM 解除外觀後覺醒仍應扣 MP：應 %d，得 %d", mpBefore-world.AwakeMPDrainAmount, p.MP)
	}

	// 外觀已非 6894 時解除覺醒：不再變更外觀，仍還原屬性
	baseMaxHP := p.MaxHP - 127
	castAwake(s, p, 185)
	if p.HasBuff(185) || p.MaxHP != baseMaxHP || p.TempCharGfx != 0 {
		t.Fatalf("解除覺醒應還原屬性且外觀維持 0：awake=%v maxhp=%d gfx=%d", p.HasBuff(185), p.MaxHP, p.TempCharGfx)
	}

	// 一般守衛不受影響：再覺醒後 UndoPoly 仍回 1384 並保留 6894
	castAwake(s, p, 185)
	drainSkillTestPackets(p.Session)
	poly.UndoPoly(p)
	if !hasServerMessage(drainSkillTestPackets(p.Session), 1384) || p.TempCharGfx != world.AwakePolyID {
		t.Fatalf("一般解除路徑仍應回 1384 並保留 6894，得 gfx=%d", p.TempCharGfx)
	}
}

// Java L1PolyMorph.doPoly 沒有覺醒檢查；GM .poly（MORPH_BY_GM）直接呼叫 doPoly，因此可覆蓋覺醒外觀。
func TestAwakeGMPolyBypassesGuardButMagicStillBlocked(t *testing.T) {
	ws := world.NewState()
	s := newAwakeTestSystem(t, ws)
	p := newAwakeTestPlayer(t, ws, 1, 1001, 190)
	castAwake(s, p, 190)
	drainSkillTestPackets(p.Session)
	poly := s.deps.Polymorph

	poly.DoPoly(p, 6400, 7200, data.PolyCauseGM)
	if p.TempCharGfx != 6400 || hasServerMessage(drainSkillTestPackets(p.Session), 1384) {
		t.Fatalf("GM 來源變身不應被覺醒守衛擋下，得 gfx=%d", p.TempCharGfx)
	}
	if !p.HasBuff(190) || p.MR != 50 {
		t.Fatalf("GM 變身不應影響覺醒：awake=%v mr=%d", p.HasBuff(190), p.MR)
	}

	poly.DoPoly(p, 6400, 1800, data.PolyCauseMagic)
	if p.TempCharGfx != 6400 || !hasServerMessage(drainSkillTestPackets(p.Session), 1384) {
		t.Fatalf("非 GM 來源仍應回 1384，得 gfx=%d", p.TempCharGfx)
	}
}

// Java L1Awake.undoPoly：isDead() 時只改 tempCharGfx，不送 S_ChangeShape。
// GM .clearbuff 可對死亡玩家執行，不應對屍體多送外觀封包。
func TestAwakeGMClearOnDeadPlayerSkipsChangeShape(t *testing.T) {
	for _, dead := range []bool{false, true} {
		ws := world.NewState()
		s := newAwakeTestSystem(t, ws)
		p := newAwakeTestPlayer(t, ws, 1, 1001, 195)
		viewer := addSkillTestPlayer(ws, &world.PlayerInfo{
			SessionID: 2, Session: newAwakeTestSession(t, 2), CharID: 1002, Name: "viewer", X: 101, Y: 100, MapID: 4,
		})
		castAwake(s, p, 195)
		baseStr := p.Str - 5
		p.Dead = dead
		drainSkillTestPackets(p.Session)
		drainSkillTestPackets(viewer.Session)

		s.GMClearAllStatuses(p)

		if p.HasBuff(195) || p.Str != baseStr || p.TempCharGfx != 0 || p.PolyID != 0 {
			t.Fatalf("dead=%v GM 清除應還原覺醒與外觀：awake=%v str=%d gfx=%d", dead, p.HasBuff(195), p.Str, p.TempCharGfx)
		}
		selfShape := hasVisualShowIDPacket(drainSkillTestPackets(p.Session), packet.S_OPCODE_POLY, p.CharID)
		viewerShape := hasVisualShowIDPacket(drainSkillTestPackets(viewer.Session), packet.S_OPCODE_POLY, p.CharID)
		if dead && (selfShape || viewerShape) {
			t.Fatalf("死亡時解除覺醒不應送 S_ChangeShape：self=%v viewer=%v", selfShape, viewerShape)
		}
		if !dead && (!selfShape || !viewerShape) {
			t.Fatalf("存活時解除覺醒應送 S_ChangeShape：self=%v viewer=%v", selfShape, viewerShape)
		}
	}
}
