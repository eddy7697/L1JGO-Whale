package system

import (
	"math/rand"

	"github.com/l1jgo/server/internal/handler"
	"github.com/l1jgo/server/internal/world"
)

func (s *NpcRespawnSystem) currentGameSeconds() int {
	if s.gameSeconds != nil {
		return s.gameSeconds()
	}
	return world.GameTimeNow().Seconds()
}

func (s *NpcRespawnSystem) prepareRespawn(npc *world.NpcInfo, now int) {
	npc.RespawnPending = false
	if !npc.SpawnTime.Includes(now) {
		npc.SpawnWaitingForTime = true
		npc.RespawnTimer = 0
		return
	}
	delay := npc.RespawnDelay
	if npc.RespawnRandom {
		delay = npc.RespawnMinDelay
		if width := npc.RespawnMaxDelay - npc.RespawnMinDelay; width > 0 {
			if s.rng != nil {
				delay += s.rng.Intn(width)
			} else {
				delay += rand.Intn(width)
			}
		}
	}
	npc.RespawnTimer = max(1, delay*5) // Java permits zero delay; advance at the next 200ms tick.
}

func (s *NpcRespawnSystem) removeNpcAppearance(npc *world.NpcInfo) {
	s.world.NpcDied(npc)
	s.world.NpcCorpseCleanup(npc)
	if s.maps != nil && !s.world.IsOccupied(npc.X, npc.Y, npc.MapID, npc.ID) {
		s.maps.SetImpassable(npc.MapID, npc.X, npc.Y, false)
	}
	nearby := s.world.GetNearbyPlayersInShow(npc.X, npc.Y, npc.MapID, 0, npc.ShowID)
	handler.BroadcastToPlayers(nearby, handler.BuildRemoveObject(npc.ID))
}

// Time expiry is deletion, not combat: no drops, exp, quest kills or death chats.
// Java tracks the root in L1Spawn._mobs; group members keep their own lifetime.
func (s *NpcRespawnSystem) expireTimedNpc(npc *world.NpcInfo) {
	s.removeNpcAppearance(npc)
	npc.Dead, npc.HP = true, 0
	npc.DeleteTimer, npc.RespawnTimer = 0, 0
	npc.RespawnPending = false
	npc.SpawnWaitingForTime = true
	handleMobGroupDeath(npc)
	ClearHateList(npc)
	StopNpcChat(npc)
}
