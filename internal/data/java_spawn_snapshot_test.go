package data

import (
	"os"
	"path/filepath"
	"testing"
)

// Protect the checked-in data, not just the converter: a legacy reimport used
// to drop frogs, lose source IDs, and retain unrelated monster placements.
func TestJavaSpawnSnapshot(t *testing.T) {
	spawns, err := LoadSpawnList("../../data/yaml/spawn_list.yaml")
	if err != nil {
		t.Fatal(err)
	}
	npcs, err := LoadNpcTable("../../data/yaml/npc_list.yaml")
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	type key struct {
		source string
		id     int32
	}
	seen := map[key]bool{}
	frogRows, frogAmount, map13Rows := 0, 0, 0
	for _, e := range spawns {
		k := key{e.Source, e.ID}
		if e.ID <= 0 || seen[k] || e.Count <= 0 || npcs.Get(e.NpcID) == nil {
			t.Fatalf("invalid or duplicate source row: %+v", e)
		}
		seen[k] = true
		counts[e.Source]++
		if e.Source == "mob" && e.NpcID == 45005 {
			frogRows++
			frogAmount += e.Count
		}
		if e.Source == "mob" && e.ID >= 1300001 && e.ID <= 1300007 {
			map13Rows++
			if e.MapID != 13 || e.MinRespawnDelay != 20 || e.MaxRespawnDelay != 30 || e.RespawnDelay != 30 || !e.RespawnScreen || e.AvoidPC {
				t.Fatalf("live Java map 13 correction lost: %+v", e)
			}
		}
	}
	if len(counts) != 2 || counts["mob"] != 6744 || counts["npc"] != 2349 || frogRows != 46 || frogAmount != 95 || map13Rows != 7 {
		t.Fatalf("snapshot counts = %v, frogs = %d/%d, map13 = %d", counts, frogRows, frogAmount, map13Rows)
	}
}

func TestJavaSpawnSnapshotKeepsGoDungeonEntrances(t *testing.T) {
	entries, err := LoadStaticSpawnLists("../../data/yaml/spawn_list.yaml", "../../data/yaml/spawn_extra_list.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 9093+54 {
		t.Fatalf("combined rows = %d", len(entries))
	}
	npcs, err := LoadNpcTable("../../data/yaml/npc_list.yaml")
	if err != nil {
		t.Fatal(err)
	}
	store, err := LoadGMSpawnStore(entries, filepath.Join(t.TempDir(), "gm_spawn_list.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	entrances := map[int32][2]int32{46180: {33694, 32520}, 46181: {33625, 32363}}
	extraAmount, dungeonRows := 0, 0
	for _, e := range entries {
		if e.Source != "extra" {
			continue
		}
		if npcs.Get(e.NpcID) == nil {
			t.Fatalf("missing extra template %d", e.NpcID)
		}
		extraAmount += e.Count
		if e.MapID == 7785 {
			dungeonRows++
		}
		found, ok, legacy := store.Lookup(e.ID)
		if !ok || legacy || found != e {
			t.Fatalf("extra spawn is not addressable: %+v", e)
		}
		if xy, ok := entrances[e.NpcID]; ok {
			if e.MapID != 4 || e.X != xy[0] || e.Y != xy[1] || e.Spread != "point" {
				t.Fatalf("dungeon entrance moved: %+v", e)
			}
			delete(entrances, e.NpcID)
		}
	}
	if len(entrances) != 0 || extraAmount != 675 || dungeonRows != 16 {
		t.Fatalf("missing entrances %v, extra amount %d, dungeon rows %d", entrances, extraAmount, dungeonRows)
	}
}

func TestStaticSpawnListsRejectConflictingExtras(t *testing.T) {
	dir := t.TempDir()
	base, extra := filepath.Join(dir, "base.yaml"), filepath.Join(dir, "extra.yaml")
	if err := os.WriteFile(base, []byte("spawns:\n- {id: 1, source: mob, npc_id: 45005, count: 1}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{
		"spawns:\n- {id: 900000001, source: extra, npc_id: 45005, count: 1}\n",
		"spawns:\n- {id: 900000001, source: mob, npc_id: 46180, count: 1}\n",
		"spawns:\n- {id: 900000001, source: extra, npc_id: 46180, count: 1}\n- {id: 900000001, source: extra, npc_id: 46181, count: 1}\n",
	} {
		if err := os.WriteFile(extra, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadStaticSpawnLists(base, extra); err == nil {
			t.Fatal("invalid extra source accepted")
		}
	}
}
