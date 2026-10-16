package main

import (
	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/system"
	"github.com/l1jgo/server/internal/world"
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
