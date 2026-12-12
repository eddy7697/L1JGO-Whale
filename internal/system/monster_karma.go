package system

import (
	"github.com/l1jgo/server/internal/handler"
	"github.com/l1jgo/server/internal/world"
)

// Eddy L1Karma：絕對值達 10,000 才有陣營等級。
const (
	firstKarmaLevel = 10000
	maxKarma        = 15500000
)

func monsterKarma(npc *world.NpcInfo, deps *handler.Deps) int32 {
	if deps.Npcs != nil {
		if tmpl := deps.Npcs.Get(npc.NpcID); tmpl != nil {
			return tmpl.Karma
		}
	}
	return 0
}

// 只在主動索敵時判斷友好。已有仇恨的怪物仍可反擊。
func friendlyToMonster(p *world.PlayerInfo, npcID, karma int32) bool {
	return karma < 0 && (p.Karma >= firstKarmaLevel || p.TempCharGfx == 6034) ||
		karma > 0 && p.Karma <= -firstKarmaLevel ||
		p.TempCharGfx == 6035 && (karma > 0 || npcID == 46070 || npcID == 46072)
}

// L1MonsterInstance.giveKarma：只給最後一擊的玩家或寵物、召喚獸主人。
func awardMonsterKarma(p *world.PlayerInfo, npc *world.NpcInfo, deps *handler.Deps) {
	karma := monsterKarma(npc, deps)
	if karma == 0 || p == nil {
		return
	}
	rate := deps.Config.Rates.KarmaRate
	if karma < 0 && p.Karma >= firstKarmaLevel || karma > 0 && p.Karma <= -firstKarmaLevel {
		rate *= 5
	}
	delta := int32(max(-2*maxKarma, min(2*maxKarma, float64(karma)*rate)))
	if delta != 0 {
		p.Karma = int32(max(-maxKarma, min(maxKarma, int64(p.Karma)+int64(delta))))
		p.Dirty = true
	}
}
