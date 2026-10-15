package world

import "github.com/l1jgo/server/internal/data"

func (n *NpcInfo) ApplyRespawnEntry(e data.SpawnEntry) {
	n.RespawnDelay = e.RespawnDelay
	n.RespawnRandom = e.Source == "mob" || e.Source == "npc" || e.MinRespawnDelay > 0 || e.MaxRespawnDelay > 0
	n.RespawnMinDelay, n.RespawnMaxDelay = e.MinRespawnDelay, e.MaxRespawnDelay
	if e.MinRespawnDelay == 0 && e.MaxRespawnDelay == 0 && e.RespawnDelay > 0 {
		n.RespawnMinDelay, n.RespawnMaxDelay = e.RespawnDelay, e.RespawnDelay
	}
	n.SpawnTime = e.Time
}

// QueueRespawn is called by death paths, never by forced removal commands.
// Delay selection belongs to corpse cleanup so an expired window waits for
// its next opening instead of adding the ordinary delay to that opening.
func (n *NpcInfo) QueueRespawn() {
	n.RespawnTimer = 0
	n.RespawnPending = !n.IsMinion && (n.RespawnRandom || n.RespawnDelay > 0)
}
