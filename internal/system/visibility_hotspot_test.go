package system

import (
	"testing"

	"github.com/l1jgo/server/internal/handler"
	"github.com/l1jgo/server/internal/world"
)

// BenchmarkVisibilityHotspot measures the two busiest diffs in a stable view.
// Prepopulate Known so no session or packet I/O is required. This measures
// one viewer among 300 players and 450 NPCs in a 40x40 area, not TCP latency.
func BenchmarkVisibilityHotspot(b *testing.B) {
	ws := world.NewState()
	viewer := &world.PlayerInfo{SessionID: 1, CharID: 1, X: 32020, Y: 32020, MapID: 4, Known: world.NewKnownEntities()}
	ws.AddPlayer(viewer)
	for i := int32(2); i <= 300; i++ {
		p := &world.PlayerInfo{SessionID: uint64(i), CharID: i, X: 32000 + i%40, Y: 32000 + (i*17+i/40)%40, MapID: 4}
		ws.AddPlayer(p)
		viewer.Known.Players[p.CharID] = world.KnownPos{X: p.X, Y: p.Y}
	}
	for i := int32(1); i <= 450; i++ {
		npc := &world.NpcInfo{ID: 10000 + i, X: 32000 + i%40, Y: 32000 + (i*19+i/40)%40, MapID: 4}
		ws.AddNpc(npc)
		viewer.Known.Npcs[npc.ID] = world.KnownPos{X: npc.X, Y: npc.Y}
	}
	vis := NewVisibilitySystem(ws, &handler.Deps{})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		vis.updatePlayerVisibility(viewer)
		vis.updateNpcVisibility(viewer)
	}
	if len(viewer.Known.Players) != 299 || len(viewer.Known.Npcs) != 450 {
		b.Fatal("visibility count changed")
	}
}

// Empty regions dominate aggro scans when most maps have no nearby players.
func BenchmarkNpcIdleScan(b *testing.B) {
	ws := world.NewState()
	for i := int32(1); i <= 1000; i++ {
		ws.AddPlayer(&world.PlayerInfo{SessionID: uint64(i), CharID: i, X: 32000 + (i%50)*25, Y: 32000 + (i/50)*25, MapID: 4})
	}
	ai := NewNpcAISystem(ws, &handler.Deps{})
	mobs := make([]world.NpcInfo, 4096)
	for i := range mobs {
		x, y := int32(30000+i%64*20), int32(30000+i/64*20)
		mobs[i] = world.NpcInfo{ID: int32(i + 2000), MapID: 4, X: x, Y: y, SpawnX: x, SpawnY: y, Agro: i%2 == 0}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ai.tickMonsterAI(&mobs[i%len(mobs)])
	}
}

func TestVisibilityHotspotChangesReuseBuffers(t *testing.T) {
	ws := world.NewState()
	viewer := addSkillTestPlayer(ws, &world.PlayerInfo{CharID: 1, Name: "viewer", SessionID: 1, Session: newSkillTestSession(t, 1), Known: world.NewKnownEntities(), X: 100, Y: 100, MapID: 4})
	other := addSkillTestPlayer(ws, &world.PlayerInfo{CharID: 2, Name: "other", SessionID: 2, Session: newSkillTestSession(t, 2), X: 120, Y: 100, MapID: 4})
	swap := addSkillTestPlayer(ws, &world.PlayerInfo{CharID: 3, Name: "swap", SessionID: 3, Session: newSkillTestSession(t, 3), X: 121, Y: 100, MapID: 4})
	npc := &world.NpcInfo{ID: 100, Name: "npc", X: 100, Y: 120, MapID: 4}
	next := &world.NpcInfo{ID: 101, Name: "next", X: 100, Y: 121, MapID: 4}
	ws.AddNpc(npc)
	ws.AddNpc(next)
	vis := NewVisibilitySystem(ws, &handler.Deps{})
	update := func() [][]byte {
		vis.updatePlayerVisibility(viewer)
		vis.updateNpcVisibility(viewer)
		return drainSkillTestPackets(viewer.Session)
	}
	packets := update()
	if !hasPutObjectPacket(packets, other.CharID) || !hasPutObjectPacket(packets, npc.ID) {
		t.Fatal("first visible pair missing")
	}
	ws.UpdatePosition(2, 119, 100, 4, 0)
	ws.UpdateNpcPosition(npc.ID, 100, 119, 0)
	if len(update()) != 0 || viewer.Known.Players[2].X != 119 || viewer.Known.Npcs[npc.ID].Y != 119 {
		t.Fatal("known movement must refresh coordinates without appearance packets")
	}
	// Both sets stay the same size, but different objects are visible.
	ws.UpdatePosition(2, 121, 100, 4, 0)
	ws.UpdatePosition(3, 120, 100, 4, 0)
	ws.UpdateNpcPosition(npc.ID, 100, 121, 0)
	ws.UpdateNpcPosition(next.ID, 100, 120, 0)
	packets = update()
	if !hasRemoveObjectPacket(packets, other.CharID) || !hasRemoveObjectPacket(packets, npc.ID) ||
		!hasPutObjectPacket(packets, swap.CharID) || !hasPutObjectPacket(packets, next.ID) {
		t.Fatal("equal-count replacement failed")
	}
	swap.Invisible = true
	next.Dead = true
	next.DeleteTimer = 1
	packets = update()
	if !hasRemoveObjectPacket(packets, swap.CharID) || hasRemoveObjectPacket(packets, next.ID) {
		t.Fatal("invisible player should disappear but corpse should remain")
	}
	next.DeleteTimer = 0
	if !hasRemoveObjectPacket(update(), next.ID) || len(viewer.Known.Npcs) != 0 || len(viewer.Known.Players) != 0 || len(update()) != 0 {
		t.Fatal("last departure was missed or repeated")
	}
}
