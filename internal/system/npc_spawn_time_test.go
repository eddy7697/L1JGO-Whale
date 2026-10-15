package system

import (
	"math/rand"
	"path/filepath"
	"testing"

	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/handler"
	"github.com/l1jgo/server/internal/world"
)

func testSpawnWindow(t *testing.T, deleteAtEnd bool) *data.SpawnTime {
	t.Helper()
	s := &data.SpawnTime{SpawnID: 1, TimeStart: "18:00:00", TimeEnd: "04:00:00", DeleteAtEnd: deleteAtEnd}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	return s
}

func timedTestNpc(t *testing.T, deleteAtEnd bool) *world.NpcInfo {
	return &world.NpcInfo{ID: 2001, NpcID: 45040, Impl: "L1Monster", X: 101, Y: 100, MapID: 900,
		SpawnX: 101, SpawnY: 100, SpawnMapID: 900, HP: 100, MaxHP: 100, MaxMP: 10,
		SpawnTime: testSpawnWindow(t, deleteAtEnd), RespawnRandom: true, RespawnMinDelay: 20, RespawnMaxDelay: 30}
}

func TestTimedSpawnRepeatsWithoutDuplicateSlotsOrCrossShowPackets(t *testing.T) {
	ws := world.NewState()
	same := addNpcTeleportHomeTestPlayer(t, ws, 1, 1001, "same", 100, 3)
	other := addNpcTeleportHomeTestPlayer(t, ws, 2, 1002, "other", 100, 8)
	n := timedTestNpc(t, true)
	n.ShowID = 3
	n.Dead = true
	n.HP = 0
	n.SpawnWaitingForTime = true
	n.SpawnInitialPending = true
	ws.AddPendingNpc(n)
	maps := newSkillLOSTestMap(t)
	now := 12 * 3600
	s := NewNpcRespawnSystem(ws, maps, nil)
	s.gameSeconds = func() int { return now }
	for day := 0; day < 3; day++ {
		now = day*86400 + 12*3600
		s.Update(0)
		if !n.Dead || ws.IsOccupied(101, 100, 900, 0) {
			t.Fatal("off-hours slot visible or occupied")
		}
		now = day*86400 + 18*3600
		s.Update(0)
		if n.Dead || n.HP != 100 || n.SpawnInitialPending || !ws.IsOccupied(n.X, n.Y, 900, 0) {
			t.Fatal("window did not activate slot")
		}
		if !hasPutObjectPacket(drainSkillTestPackets(same.Session), n.ID) || hasPutObjectPacket(drainSkillTestPackets(other.Session), n.ID) {
			t.Fatal("spawn packet crossed ShowID")
		}
		now = (day + 1) * 86400
		s.Update(0)
		if n.Dead {
			t.Fatal("midnight is inside window")
		}
		now = (day+1)*86400 + 4*3600
		s.Update(0)
		if !n.Dead || n.DeleteTimer != 0 || !n.SpawnWaitingForTime || ws.IsOccupied(n.X, n.Y, 900, 0) || !maps.IsPassablePoint(900, n.X, n.Y) {
			t.Fatal("expiry did not remove appearance and release tile")
		}
		if !hasRemoveObjectPacket(drainSkillTestPackets(same.Session), n.ID) || hasRemoveObjectPacket(drainSkillTestPackets(other.Session), n.ID) {
			t.Fatal("expiry packet crossed ShowID")
		}
		s.Update(0)
		if len(drainSkillTestPackets(same.Session)) != 0 || ws.NpcCount() != 1 {
			t.Fatal("expiry repeated or duplicated a slot")
		}
	}
}

func TestRespawnDelaySelectedAfterCorpseDecay(t *testing.T) {
	ws := world.NewState()
	n := timedTestNpc(t, true)
	n.Dead = true
	n.DeleteTimer = 2
	n.QueueRespawn()
	ws.AddNpc(n)
	s := NewNpcRespawnSystem(ws, newSkillLOSTestMap(t), nil)
	s.gameSeconds = func() int { return 20 * 3600 }
	s.rng = rand.New(rand.NewSource(8))
	s.Update(0)
	if n.RespawnTimer != 0 || !n.RespawnPending {
		t.Fatal("delay sampled before decay")
	}
	s.Update(0)
	if n.RespawnPending || n.RespawnTimer < 100 || n.RespawnTimer >= 150 {
		t.Fatalf("bad sampled delay %d", n.RespawnTimer)
	}
	for n.RespawnTimer > 1 {
		s.Update(0)
		if !n.Dead {
			t.Fatal("respawned early")
		}
	}
	s.Update(0)
	if n.Dead {
		t.Fatal("delay expired without respawn")
	}
}

func TestRespawnRandomBoundsAndLegacyPolicy(t *testing.T) {
	s := &NpcRespawnSystem{rng: rand.New(rand.NewSource(91))}
	n := &world.NpcInfo{RespawnRandom: true, RespawnMinDelay: 20, RespawnMaxDelay: 30}
	seen := map[int]bool{}
	for i := 0; i < 300; i++ {
		s.prepareRespawn(n, 0)
		if n.RespawnTimer < 100 || n.RespawnTimer >= 150 || n.RespawnTimer%5 != 0 {
			t.Fatalf("outside [min,max): %d", n.RespawnTimer)
		}
		seen[n.RespawnTimer] = true
	}
	if len(seen) != 10 {
		t.Fatalf("delay did not vary across integer seconds: %v", seen)
	}
	for _, tc := range []struct{ min, max, want int }{{0, 0, 1}, {30, 30, 150}, {30, 20, 150}} {
		n.RespawnMinDelay, n.RespawnMaxDelay = tc.min, tc.max
		s.prepareRespawn(n, 0)
		if n.RespawnTimer != tc.want {
			t.Fatalf("range %d/%d = %d", tc.min, tc.max, n.RespawnTimer)
		}
	}
	legacy := &world.NpcInfo{RespawnDelay: 40}
	legacy.QueueRespawn()
	s.prepareRespawn(legacy, 0)
	if legacy.RespawnTimer != 200 {
		t.Fatal("legacy fixed delay changed")
	}
	for _, n := range []*world.NpcInfo{{}, {RespawnRandom: true, IsMinion: true}} {
		n.QueueRespawn()
		if n.RespawnPending {
			t.Fatal("temporary NPC or minion was scheduled")
		}
	}
}

func TestJavaZeroDelayRespawnsAfterDecay(t *testing.T) {
	ws := world.NewState()
	n := timedTestNpc(t, true)
	n.RespawnMinDelay, n.RespawnMaxDelay = 0, 0
	n.Dead = true
	n.DeleteTimer = 1
	n.QueueRespawn()
	ws.AddNpc(n)
	s := NewNpcRespawnSystem(ws, newSkillLOSTestMap(t), nil)
	s.gameSeconds = func() int { return 18 * 3600 }
	s.Update(0)
	if !n.Dead || n.RespawnTimer != 1 {
		t.Fatal("zero-delay bypassed corpse decay or was disabled")
	}
	s.Update(0)
	if n.Dead {
		t.Fatal("Java 0/0 slot failed to respawn")
	}
}

func TestTimedRespawnUsesWindowAtDecayAndAllowsNonDeletingCarryover(t *testing.T) {
	for _, deleteAtEnd := range []bool{false, true} {
		ws := world.NewState()
		n := timedTestNpc(t, deleteAtEnd)
		n.RespawnMinDelay, n.RespawnMaxDelay = 1, 1
		n.Dead = true
		n.DeleteTimer = 1
		n.QueueRespawn()
		ws.AddNpc(n)
		now := 4*3600 - 1
		s := NewNpcRespawnSystem(ws, newSkillLOSTestMap(t), nil)
		s.gameSeconds = func() int { return now }
		s.Update(0)
		now = 4 * 3600
		for i := 0; i < 5; i++ {
			s.Update(0)
		}
		if n.Dead != deleteAtEnd {
			t.Fatalf("carryover dead=%v, delete=%v", n.Dead, deleteAtEnd)
		}
		if !deleteAtEnd { // Live monsters survive end; subsequent off-hours decay waits until start.
			s.Update(0)
			if n.Dead {
				t.Fatal("delete_at_endtime=false removed live monster")
			}
			n.Dead = true
			n.DeleteTimer = 1
			n.QueueRespawn()
			s.Update(0)
		}
		if !n.SpawnWaitingForTime || n.RespawnTimer != 0 {
			t.Fatal("off-hours decay must wait for opening, without extra random delay")
		}
		now = 18 * 3600
		s.Update(0)
		if n.Dead {
			t.Fatal("opening added ordinary respawn delay")
		}
	}
}

func TestNearSpawnRetryAndDeferredFirstAppearance(t *testing.T) {
	ws := world.NewState()
	addNpcTeleportHomeTestPlayer(t, ws, 1, 1001, "visible", 100, 0)
	n := timedTestNpc(t, true)
	n.Dead = true
	n.SpawnNear = true
	n.SpawnAvoidPC = true
	n.SpawnInitialPending = true
	n.SpawnWaitingForTime = true
	ws.AddPendingNpc(n)
	s := NewNpcRespawnSystem(ws, newSkillLOSTestMap(t), nil)
	s.gameSeconds = func() int { return 18 * 3600 }
	s.rng = rand.New(rand.NewSource(4))
	s.Update(0)
	if !n.Dead || n.RespawnTimer != 15 || ws.NpcCount() != 1 {
		t.Fatalf("near spawn should defer 3s without adding a slot: timer=%d dead=%v", n.RespawnTimer, n.Dead)
	}
}

func TestCorpseCleanupDoesNotUnblockAnotherNpc(t *testing.T) {
	ws := world.NewState()
	maps := newSkillLOSTestMap(t)
	n := timedTestNpc(t, true)
	n.Dead = true
	n.DeleteTimer = 1
	ws.AddPendingNpc(n)
	other := &world.NpcInfo{ID: 3000, X: n.X, Y: n.Y, MapID: n.MapID}
	ws.AddNpc(other)
	maps.SetImpassable(other.MapID, other.X, other.Y, true)
	s := NewNpcRespawnSystem(ws, maps, nil)
	s.gameSeconds = func() int { return 18 * 3600 }
	s.Update(0)
	if maps.IsPassablePoint(other.MapID, other.X, other.Y) || !ws.IsOccupied(other.X, other.Y, other.MapID, 0) {
		t.Fatal("decayed corpse unblocked the tile's new occupant")
	}
}

func TestGMInsertedSpawnPersistsRandomDelay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spawns.yaml")
	store, err := data.LoadGMSpawnStore(nil, path)
	if err != nil {
		t.Fatal(err)
	}
	ws := world.NewState()
	deps := &handler.Deps{World: ws, Npcs: gmWorldNpcTable(t), GMSpawns: store}
	id, err := NewGMCommandSystem(deps).InsertGMSpawn(&world.PlayerInfo{X: 100, Y: 100, MapID: 4}, "mob", 45001)
	if err != nil {
		t.Fatal(err)
	}
	n := ws.NpcList()[0]
	if !n.RespawnRandom || n.RespawnMinDelay != 60 || n.RespawnMaxDelay != 120 {
		t.Fatal("runtime GM spawn did not receive Java delay range")
	}
	reloaded, err := data.LoadGMSpawnStore(nil, path)
	if err != nil {
		t.Fatal(err)
	}
	e, ok, _ := reloaded.Lookup(id)
	if !ok || e.MinRespawnDelay != 60 || e.MaxRespawnDelay != 120 {
		t.Fatalf("range lost on restart: %+v", e)
	}
}
