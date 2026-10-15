package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l1jgo/server/internal/data"
)

const javaSpawnFixture = "INSERT INTO `spawnlist` VALUES ('1','frog','2','45005','7','33067','33392','3','4','33000','33300','33100','33400','7','60','120','4','0','100','1','1');\n" +
	"INSERT INTO `spawnlist` VALUES ('2','disabled','0','99999','0','33000','33000','0','0','0','0','0','0','0','0','0','4','0','0','0','0');\n" +
	"INSERT INTO `spawnlist_npc` VALUES ('1','merchant','1','70014','32645','32951','0','0','3','0','0','10');\n" +
	"INSERT INTO `spawnlist_npc` VALUES ('2','duplicate position','1','70014','32645','32951','0','0','3','0','0','10');\n" +
	"INSERT INTO `spawnlist_npc` VALUES ('3','monster in NPC table','1','45005','32645','32951','0','0','0','30','0','10');\n"

func spawnFixtureDirs(t *testing.T, sql string) (string, string) {
	t.Helper()
	source, output := t.TempDir(), t.TempDir()
	for path, value := range map[string]string{
		filepath.Join(source, "l1jtw_InnoDB.sql"): sql,
		filepath.Join(output, "npc_list.yaml"):    "npcs:\n  - npc_id: 45005\n    impl: L1Monster\n  - npc_id: 70014\n    impl: L1Merchant\n",
		filepath.Join(output, "spawn_list.yaml"):  "spawns:\n  - npc_id: 999999\n    count: 50\n",
	} {
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return source, output
}

func TestJavaSpawnImportReplacesStaleRowsAndKeepsSourceIdentity(t *testing.T) {
	source, output := spawnFixtureDirs(t, javaSpawnFixture)
	if err := convertJavaSpawn(source, output); err != nil {
		t.Fatal(err)
	}
	entries, err := data.LoadSpawnList(filepath.Join(output, "spawn_list.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 4 {
		t.Fatalf("enabled rows = %d, want 4 (including coincident NPCs)", len(entries))
	}
	byKey := make(map[string]map[int32]data.SpawnEntry)
	for _, e := range entries {
		if byKey[e.Source] == nil {
			byKey[e.Source] = make(map[int32]data.SpawnEntry)
		}
		byKey[e.Source][e.ID] = e
	}
	mob := byKey["mob"][1]
	want := data.SpawnEntry{
		ID: 1, Source: "mob", NpcID: 45005, Count: 2, MapID: 4,
		X: 33067, Y: 33392, RandomX: 3, RandomY: 4,
		LocX1: 33000, LocY1: 33300, LocX2: 33100, LocY2: 33400,
		Heading: 7, RespawnDelay: 120, MinRespawnDelay: 60, MaxRespawnDelay: 120,
		MobGroupID: 7, MovementDist: 100, Rest: true, NearSpawn: 1, AvoidPC: true,
	}
	if mob != want {
		t.Fatalf("monster mapping = %+v, want %+v", mob, want)
	}
	npc := byKey["npc"][1]
	if npc.NpcID != 70014 || npc.AvoidPC || npc.X != 32645 || npc.Y != 32951 || npc.Heading != 3 || npc.MovementDist != 10 {
		t.Fatalf("NPC mapping = %+v", npc)
	}
	if byKey["npc"][2].NpcID != 70014 || byKey["npc"][3].NpcID != 45005 || !byKey["npc"][3].AvoidPC {
		t.Fatal("NPC table identity must survive duplicate coordinates and monster templates")
	}
	path := filepath.Join(output, "spawn_list.yaml")
	first, _ := os.ReadFile(path)
	if err := convertJavaSpawn(source, output); err != nil {
		t.Fatal(err)
	}
	second, _ := os.ReadFile(path)
	if !bytes.Equal(first, second) {
		t.Fatal("reimport changed output or duplicated rows")
	}
}

func TestJavaSpawnRejectsInvalidInputWithoutReplacingOutput(t *testing.T) {
	for name, sql := range map[string]string{
		"missing template":     strings.Replace(javaSpawnFixture, "'45005'", "'99998'", 1),
		"bad count":            strings.Replace(javaSpawnFixture, "'frog','2'", "'frog','bad'", 1),
		"duplicate id":         strings.Replace(javaSpawnFixture, "('2','disabled'", "('1','disabled'", 1),
		"missing NPC table":    strings.Split(javaSpawnFixture, "INSERT INTO `spawnlist_npc`")[0],
		"column list":          strings.Replace(javaSpawnFixture, "`spawnlist` VALUES", "`spawnlist` (id) VALUES", 1),
		"adjacent column list": strings.Replace(javaSpawnFixture, "`spawnlist` VALUES", "`spawnlist`(id) VALUES", 1),
		"extra column":         strings.Replace(javaSpawnFixture, "'1');", "'1','2');", 1),
		"map overflow":         strings.Replace(javaSpawnFixture, "'120','4'", "'120','65536'", 1),
		"negative count":       strings.Replace(javaSpawnFixture, "'frog','2'", "'frog','-1'", 1),
	} {
		t.Run(name, func(t *testing.T) {
			source, output := spawnFixtureDirs(t, sql)
			path := filepath.Join(output, "spawn_list.yaml")
			before, _ := os.ReadFile(path)
			if err := convertJavaSpawn(source, output); err == nil {
				t.Fatal("invalid snapshot accepted")
			}
			after, _ := os.ReadFile(path)
			if !bytes.Equal(before, after) {
				t.Fatal("invalid source overwrote existing spawn file")
			}
		})
	}
}

func TestJavaSpawnNearSpawnIsNotAvoidPC(t *testing.T) {
	sql := strings.Replace(javaSpawnFixture, "'4','0','100','1','1'", "'4','1','100','1','1'", 1)
	source, output := spawnFixtureDirs(t, sql)
	if err := convertJavaSpawn(source, output); err != nil {
		t.Fatal(err)
	}
	entries, _ := data.LoadSpawnList(filepath.Join(output, "spawn_list.yaml"))
	for _, e := range entries {
		if e.Source == "mob" && (e.AvoidPC || !e.RespawnScreen || e.NearSpawn != 1) {
			t.Fatalf("near_spawn incorrectly used as visibility flag: %+v", e)
		}
	}
}

func TestJavaSpawnSplitSnapshotMustBeComplete(t *testing.T) {
	source, output := spawnFixtureDirs(t, javaSpawnFixture)
	parts := strings.SplitN(javaSpawnFixture, "INSERT INTO `spawnlist_npc`", 2)
	if err := os.WriteFile(filepath.Join(source, "spawnlist.sql"), []byte(parts[0]), 0600); err != nil {
		t.Fatal(err)
	}
	if err := convertJavaSpawn(source, output); err == nil {
		t.Fatal("mixed split/dump snapshots accepted")
	}
	if err := os.WriteFile(filepath.Join(source, "spawnlist_npc.sql"), []byte("INSERT INTO `spawnlist_npc`"+parts[1]), 0600); err != nil {
		t.Fatal(err)
	}
	if err := convertJavaSpawn(source, output); err != nil {
		t.Fatal(err)
	}
}
