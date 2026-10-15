package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

func TestTimedSpawnInsideWindowUsesInitialLocation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "maps.yaml")
	if err := os.WriteFile(path, []byte("maps:\n  - map_id: 900\n    start_x: 100\n    end_x: 105\n    start_y: 100\n    end_y: 100\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "900.txt"), []byte("15,15,15,15,15,15\n"), 0600); err != nil {
		t.Fatal(err)
	}
	maps, err := data.LoadMapData(path, dir)
	if err != nil {
		t.Fatal(err)
	}
	schedule := &data.SpawnTime{SpawnID: 1, TimeStart: "18:00:00", TimeEnd: "04:00:00"}
	if err := schedule.Validate(); err != nil {
		t.Fatal(err)
	}
	ws := world.NewState()
	ws.AddPlayer(&world.PlayerInfo{SessionID: 1, CharID: 1, X: 105, Y: 100, MapID: 900})
	templates := data.NewNpcTable(&data.NpcTemplate{NpcID: 42, Impl: "L1Monster", HP: 100})
	spawns := []data.SpawnEntry{{ID: 1, Source: "mob", NpcID: 42, Count: 1, X: 100, Y: 100, MapID: 900, Time: schedule, NearSpawn: 1}}
	if got := spawnNpcsSafeAt(ws, templates, spawns, maps, nil, nil, zap.NewNop(), 18*3600); got != 1 {
		t.Fatalf("initial count=%d", got)
	}
	n := ws.NpcList()[0]
	if n.Dead || n.X != 100 || n.Y != 100 || !n.SpawnNear || !n.RespawnRandom || !ws.IsOccupied(100, 100, 900, 0) {
		t.Fatal("initial placement or policy incorrect")
	}
}

func TestTimedSpawnStartupKeepsInvisibleSlots(t *testing.T) {
	schedule := &data.SpawnTime{SpawnID: 1, TimeStart: "18:00:00", TimeEnd: "04:00:00", DeleteAtEnd: true}
	if err := schedule.Validate(); err != nil {
		t.Fatal(err)
	}
	ws := world.NewState()
	entries := []data.SpawnEntry{{ID: 1, Source: "mob", NpcID: 42, Count: 3, X: 100, Y: 100, MapID: 900, Time: schedule, NearSpawn: 1, MinRespawnDelay: 20, MaxRespawnDelay: 30}}
	templates := data.NewNpcTable(&data.NpcTemplate{NpcID: 42, Impl: "L1Monster", HP: 100})
	if count := spawnNpcsSafeAt(ws, templates, entries, nil, nil, nil, zap.NewNop(), 12*3600); count != 0 {
		t.Fatalf("daytime spawned %d NPCs", count)
	}
	if ws.NpcCount() != 3 || len(ws.GetNearbyNpcs(100, 100, 900)) != 0 || ws.IsOccupied(100, 100, 900, 0) {
		t.Fatal("pending slots were lost, visible or occupied")
	}
	for _, n := range ws.NpcList() {
		if !n.Dead || !n.SpawnInitialPending || !n.SpawnWaitingForTime || !n.SpawnNear || !n.RespawnRandom || n.RespawnMinDelay != 20 || n.RespawnMaxDelay != 30 {
			t.Fatalf("lost slot policy: %+v", n)
		}
	}
}
