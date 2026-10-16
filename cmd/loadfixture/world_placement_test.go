package main

import (
	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/system"
	"github.com/l1jgo/server/internal/world"
	"math/rand"
	"path/filepath"
	"slices"
	"testing"
)

func TestWorldServicePlacementBeforeAndAfterOrdering(t *testing.T) {
	root := filepath.Join("..", "..")
	_, ordered, err := makeWorldManifest(options{clients: 1000, prefix: "load", worldLayout: "hotspot", source: root})
	if err != nil {
		t.Fatal(err)
	}
	maps, err := data.LoadMapData(filepath.Join(root, "data/yaml/map_list.yaml"), filepath.Join(root, "map"))
	if err != nil {
		t.Fatal(err)
	}
	original := slices.Clone(ordered)
	slices.SortFunc(original, func(a, b data.SpawnEntry) int { return int(a.ID - b.ID) })
	place := func(entries []data.SpawnEntry) int {
		ws := world.NewState()
		moved := 0
		for _, entry := range entries {
			rule := system.NpcSpawnRule{MapID: entry.MapID, X: entry.X, Y: entry.Y, Count: entry.Count}
			if entry.Spread == "point" {
				rule.Count = 1
			}
			for member := 0; member < entry.Count; member++ {
				x, y, ok := system.FindNpcSpawnPoint(rule, ws, maps, 0, nil)
				if !ok {
					t.Fatalf("cannot place %d", entry.ID)
				}
				if entry.Source == "npc" && (x != entry.X || y != entry.Y) {
					moved++
					if moved <= 6 {
						t.Logf("service %d map%d planned(%d,%d) actual(%d,%d)", entry.ID, entry.MapID, entry.X, entry.Y, x, y)
					}
				}
				ws.AddNpc(&world.NpcInfo{ID: world.NextNpcID(), MapID: entry.MapID, X: x, Y: y})
			}
		}
		return moved
	}
	before, after := place(original), place(ordered)
	t.Logf("relocated service NPCs: original=%d static-first=%d", before, after)
	if after != 0 {
		t.Fatal("static service NPC relocated by an added monster")
	}
}

func TestWorldNeutralMonsterCanDisplaceWarehouseAtOldSite(t *testing.T) {
	root := filepath.Join("..", "..")
	maps, err := data.LoadMapData(filepath.Join(root, "data/yaml/map_list.yaml"), filepath.Join(root, "map"))
	if err != nil {
		t.Fatal(err)
	}
	ws := world.NewState()
	// Original row2601: a neutral husky, which the old hostile-only filter allowed.
	rule := system.NpcSpawnRule{MapID: 4, X: 34111, Y: 32682, Count: 1, RandomX: 10, RandomY: 10}
	rng := rand.New(rand.NewSource(42))
	found := false
	for i := 0; i < 20000; i++ {
		x, y, ok := system.FindNpcSpawnPoint(rule, ws, maps, 0, rng)
		if ok && x == 34110 && y == 32685 {
			ws.AddNpc(&world.NpcInfo{ID: world.NextNpcID(), MapID: 4, X: x, Y: y})
			found = true
			break
		}
	}
	if !found {
		t.Fatal("failed to reproduce original husky occupying warehouse tile")
	}
	x, y, ok := system.FindNpcSpawnPoint(system.NpcSpawnRule{MapID: 4, X: 34110, Y: 32685, Count: 1}, ws, maps, 0, rng)
	if !ok || (x == 34110 && y == 32685) {
		t.Fatalf("warehouse should be displaced by original spawn: (%d,%d) ok=%v", x, y, ok)
	}
	t.Logf("old warehouse tile (34110,32685) displaced to (%d,%d)", x, y)
}
