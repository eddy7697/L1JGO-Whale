package system

import (
	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/handler"
	"github.com/l1jgo/server/internal/world"
)

// 龍騎士覺醒（185 安塔瑞斯／190 法利昂／195 巴拉卡斯）。
//
// 對照 Java L1JTW-Eddy：
//   - model/L1Awake.java start()/stop()/doPoly()/undoPoly()
//   - model/MpReductionByAwake.java（每 4000ms 扣 8 MP，低於 0 歸零並 stop）
//   - model/skill/L1SkillUse.java:463-469（覺醒中非覺醒技能回 1385）
//   - model/skill/L1SkillUse.java:1179（覺醒不走 setSkillEffect，無到期時間）
//   - model/skill/L1SkillUse.java:1419-1426 sendGrfx（啟動播放效果，再施放解除不播放）
//   - model/skill/L1BuffUtil.java isNotCancelable（覺醒不被相消術解除）
//
// Go 以 ActiveBuff（TicksLeft=0 永久）承載覺醒狀態，使屬性還原、GM 清除、存檔剝除
// 共用既有 buff 機制；pc.getAwakeSkillId() 對應 PlayerInfo.AwakeSkillID()。

const (
	skillMsgAwakeNoSkill  uint16 = 1385 // 目前狀態中無法使用覺醒魔法。
	skillMsgAwakeNoPoly   uint16 = 1384 // 目前狀態中無法變身。
	awakeSkillMagmaBreath int32  = 184  // MAGMA_BREATH
	awakeSkillShockSkin   int32  = 189  // SHOCK_SKIN
	awakeSkillFreezing    int32  = 194  // FREEZING_BREATH
)

// awakeBlocksSkillLikeJava 對齊 Java L1SkillUse.java:463-469：
// 覺醒中只能施放目前的覺醒技能本身；巴拉卡斯另放行 184/189/194。
func awakeBlocksSkillLikeJava(player *world.PlayerInfo, skillID int32) bool {
	awake := player.AwakeSkillID()
	if awake == 0 || skillID == awake {
		return false
	}
	if awake == world.AwakeSkillValakas &&
		(skillID == awakeSkillMagmaBreath || skillID == awakeSkillShockSkin || skillID == awakeSkillFreezing) {
		return false
	}
	return true
}

// handleAwakeCast 處理覺醒技能的施放（資源已在 processSkill 消耗，與 Java useConsume 一致）。
func (s *SkillSystem) handleAwakeCast(player *world.PlayerInfo, skill *data.SkillInfo) {
	switch {
	case player.HasBuff(skill.SkillID):
		// Java L1Awake.start: 再次詠唱同一覺醒 → stop；sendGrfx 時 awakeSkillId 已為 0，不播放效果。
		s.stopAwake(player)
	case player.AwakeSkillID() != 0:
		// Java L1Awake.start: 無法與其他覺醒並存（正常情況已被 1385 先擋下）。
		return
	default:
		s.startAwake(player, skill)
		if skill.CastGfx > 0 && s.deps.World != nil {
			nearby := s.deps.World.GetNearbyPlayersInShow(player.X, player.Y, player.MapID, 0, player.ShowID)
			handler.BroadcastToPlayers(nearby, handler.BuildSkillEffect(player.CharID, skill.CastGfx))
		}
	}
}

// startAwake 對齊 Java L1Awake.start 的啟動分支：套用屬性 → 記錄覺醒 → 變身 6894 → 啟動 MP 消耗。
func (s *SkillSystem) startAwake(player *world.PlayerInfo, skill *data.SkillInfo) {
	buff := &world.ActiveBuff{SkillID: skill.SkillID} // TicksLeft=0：Java 覺醒無 setSkillEffect，直到解除
	if eff := s.deps.Scripting.GetBuffEffect(int(skill.SkillID), int(player.Level)); eff != nil {
		buff.DeltaAC = int16(eff.AC)
		buff.DeltaStr = int16(eff.Str)
		buff.DeltaDex = int16(eff.Dex)
		buff.DeltaCon = int16(eff.Con)
		buff.DeltaWis = int16(eff.Wis)
		buff.DeltaIntel = int16(eff.Intel)
		buff.DeltaCha = int16(eff.Cha)
		buff.DeltaMaxHP = int32(eff.MaxHP)
		buff.DeltaMaxMP = int32(eff.MaxMP)
		buff.DeltaMR = int16(eff.MR)
		buff.DeltaFireRes = int16(eff.FireRes)
		buff.DeltaWaterRes = int16(eff.WaterRes)
		buff.DeltaWindRes = int16(eff.WindRes)
		buff.DeltaEarthRes = int16(eff.EarthRes)
	}
	// Java L1Awake.doPoly 無條件 killSkillEffectTimer(SHAPE_CHANGE)：先清掉既有變形術計時與圖示。
	// 必須在登記覺醒之前處理——玩家若已是 6894（一般變身／GM），之後 applyPoly→UndoPoly 會被覺醒守衛擋下，
	// 舊 67 計時就會殘留並在到期時誤解除覺醒外觀。
	alreadyAwakeGfx := player.TempCharGfx == world.AwakePolyID
	if player.HasBuff(handler.SkillShapeChange) {
		s.removeBuffAndRevert(player, handler.SkillShapeChange)
		if player.Session != nil {
			handler.SendPolyIcon(player.Session, 0)
		}
	}

	if old := player.AddBuff(buff); old != nil {
		s.revertBuffStats(player, old)
	}
	s.ApplyBuffStats(player, buff)
	player.AwakeMPTicks = 0 // Java startMpReductionByAwake：首次扣 MP 在 4000ms 後
	s.sendAwakeStatPackets(player, skill.SkillID)

	// Java L1Awake.doPoly：固定 6894，不設變身計時與圖示。外觀已是 6894 時狀態等價，不重複變身。
	if s.deps.Polymorph != nil && !alreadyAwakeGfx {
		s.deps.Polymorph.DoPoly(player, world.AwakePolyID, 0, data.PolyCauseMagic)
	}
}

// stopAwake 對齊 Java L1Awake.stop：還原屬性、清除覺醒、解除變身、停止 MP 消耗。
// 實際還原與變身解除由 removeBuffAndRevert → onAwakeRemoved 完成，與 GM 清除共用。
func (s *SkillSystem) stopAwake(player *world.PlayerInfo) {
	if awake := player.AwakeSkillID(); awake != 0 {
		s.removeBuffAndRevert(player, awake)
	}
}

// onAwakeRemoved 在覺醒 buff 已自 ActiveBuffs 移除且屬性已還原後呼叫：
// 對齊 Java L1Awake.stop 的 undoPoly()/stopMpReductionByAwake() 與狀態封包。
func (s *SkillSystem) onAwakeRemoved(player *world.PlayerInfo, skillID int32) {
	player.AwakeMPTicks = 0
	if s.deps.Polymorph != nil && player.TempCharGfx == world.AwakePolyID {
		// Java L1Awake.undoPoly：死亡時只改 tempCharGfx，不送 S_ChangeShape
		s.deps.Polymorph.UndoAwakePoly(player)
	}
	s.sendAwakeStatPackets(player, skillID)
}

// sendAwakeStatPackets 對齊 Java L1Awake.start/stop 各覺醒送出的狀態封包。
func (s *SkillSystem) sendAwakeStatPackets(player *world.PlayerInfo, skillID int32) {
	if player.Session == nil {
		return
	}
	switch skillID {
	case world.AwakeSkillAntharas:
		// S_HPUpdate + 組隊 updateMiniHP + S_OwnCharStatus2（start）／S_OwnCharAttrDef（stop）
		sendHPUpdatePacket(player.Session, player.HP, player.MaxHP)
		handler.UpdatePartyMiniHP(player, s.deps)
		handler.SendPlayerStatus(player.Session, player)
		handler.SendAbilityScores(player.Session, player)
	case world.AwakeSkillFafurion:
		// S_SPMR + S_OwnCharAttrDef
		handler.SendMagicStatus(player.Session, byte(calcPlayerSPLikeJava(player)), int32(player.MR))
		handler.SendAbilityScores(player.Session, player)
	case world.AwakeSkillValakas:
		// S_OwnCharStatus2
		handler.SendPlayerStatus(player.Session, player)
	}
}

// tickAwakeMP 對齊 Java MpReductionByAwake：覺醒中每 4 秒扣 8 MP；死亡時跳過（計時器不停）；
// 扣到低於 0 時 MP 歸零並解除覺醒。
func (s *SkillSystem) tickAwakeMP(p *world.PlayerInfo) {
	if p.AwakeSkillID() == 0 {
		p.AwakeMPTicks = 0
		return
	}
	if p.Dead {
		return
	}
	p.AwakeMPTicks++
	if p.AwakeMPTicks < world.AwakeMPDrainTicks {
		return
	}
	p.AwakeMPTicks = 0
	newMP := p.MP - world.AwakeMPDrainAmount
	if newMP < 0 {
		newMP = 0
		s.stopAwake(p)
	}
	p.MP = newMP
	p.Dirty = true
	if p.Session != nil {
		sendMPUpdatePacket(p.Session, p.MP, p.MaxMP)
	}
}
