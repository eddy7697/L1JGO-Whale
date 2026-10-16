package main

import (
	"encoding/json"
	"os"

	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/world"
)

type spawnDiagnosticRow struct {
	Source   string `json:"source"`
	SpawnID  int32  `json:"spawn_id"`
	NpcID    int32  `json:"npc_id"`
	ObjectID int32  `json:"object_id"`
	GfxID    int32  `json:"gfx_id"`
	MapID    int16  `json:"map_id"`
	PlannedX int32  `json:"planned_x"`
	PlannedY int32  `json:"planned_y"`
	X        int32  `json:"x"`
	Y        int32  `json:"y"`
	Active   bool   `json:"active"`
}

// Startup-only opt-in identity evidence. No players, credentials or live-loop
// hooks are collected. A disabled recorder does not allocate or access files.
type spawnDiagnostics struct {
	path string
	rows []spawnDiagnosticRow
}

func newSpawnDiagnostics(path string) *spawnDiagnostics {
	if path == "" {
		return nil
	}
	return &spawnDiagnostics{path: path}
}

func (d *spawnDiagnostics) observe(s data.SpawnEntry, n *world.NpcInfo) {
	if d == nil || s.Source != "npc" {
		return
	}
	d.rows = append(d.rows, spawnDiagnosticRow{Source: s.Source, SpawnID: s.ID, NpcID: n.NpcID, ObjectID: n.ID, GfxID: n.GfxID, MapID: n.MapID, PlannedX: s.X, PlannedY: s.Y, X: n.X, Y: n.Y, Active: !n.Dead && !n.SpawnInitialPending})
}

func (d *spawnDiagnostics) write() error {
	if d == nil {
		return nil
	}
	f, err := os.OpenFile(d.path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	err = json.NewEncoder(f).Encode(struct {
		Schema int                  `json:"schema"`
		NPCs   []spawnDiagnosticRow `json:"npcs"`
	}{1, d.rows})
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}
