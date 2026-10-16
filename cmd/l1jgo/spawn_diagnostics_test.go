package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

func TestSpawnDiagnosticsTracksActualServiceIdentity(t *testing.T) {
	npcs, err := data.LoadNpcTable("../../data/yaml/npc_list.yaml")
	if err != nil {
		t.Fatal(err)
	}
	maps, err := data.LoadMapData("../../data/yaml/map_list.yaml", "../../map")
	if err != nil {
		t.Fatal(err)
	}
	ws := world.NewState()
	ws.AddNpc(&world.NpcInfo{ID: world.NextNpcID(), MapID: 4, X: 34110, Y: 32685})
	d := newSpawnDiagnostics(filepath.Join(t.TempDir(), "spawn.json"))
	row := data.SpawnEntry{ID: 1000007, Source: "npc", NpcID: 60001, MapID: 4, X: 34110, Y: 32685, Count: 1}
	if n := spawnNpcsSafeAt(ws, npcs, []data.SpawnEntry{row}, maps, nil, nil, zap.NewNop(), 0, d.observe); n != 1 {
		t.Fatalf("spawned %d", n)
	}
	if len(d.rows) != 1 {
		t.Fatalf("rows=%v", d.rows)
	}
	r := d.rows[0]
	actual := ws.GetNpc(r.ObjectID)
	if r.SpawnID != row.ID || r.NpcID != 60001 || !r.Active || actual == nil || r.X != actual.X || r.Y != actual.Y || (r.X == 34110 && r.Y == 32685) || r.PlannedX != 34110 || r.PlannedY != 32685 {
		t.Fatalf("incorrect identity evidence %+v", r)
	}
	d.observe(data.SpawnEntry{Source: "mob"}, actual)
	if len(d.rows) != 1 {
		t.Fatal("monster rows must not be captured")
	}
	if err := d.write(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(d.path)
	if err != nil {
		t.Fatal(err)
	}
	var snapshot struct {
		Schema int                  `json:"schema"`
		NPCs   []spawnDiagnosticRow `json:"npcs"`
	}
	if err := json.Unmarshal(raw, &snapshot); err != nil || snapshot.Schema != 1 || len(snapshot.NPCs) != 1 {
		t.Fatalf("invalid snapshot: %v %s", err, raw)
	}
	if err := d.write(); err == nil {
		t.Fatal("must not overwrite evidence")
	}
	disabled := newSpawnDiagnostics("")
	disabled.observe(row, actual)
	if err := disabled.write(); err != nil {
		t.Fatal(err)
	}
}
