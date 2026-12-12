package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/l1jgo/server/internal/data"
)

type serviceSpawnEvidence struct {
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

func bindWorldNPCs(o options) error {
	if o.runtime == "" || o.spawnSnapshot == "" {
		return fmt.Errorf("bind-world-npcs requires runtime and spawn-snapshot")
	}
	raw, err := os.ReadFile(filepath.Join(o.runtime, "world-manifest.json"))
	if err != nil {
		return err
	}
	var manifest fixtureManifest
	if err = json.Unmarshal(raw, &manifest); err != nil {
		return err
	}
	if manifest.Schema != 1 || len(manifest.Actors) != o.clients {
		return fmt.Errorf("unexpected world manifest schema or actor count")
	}
	raw, err = os.ReadFile(o.spawnSnapshot)
	if err != nil {
		return err
	}
	var snapshot struct {
		Schema int                    `json:"schema"`
		NPCs   []serviceSpawnEvidence `json:"npcs"`
	}
	if err = json.Unmarshal(raw, &snapshot); err != nil {
		return err
	}
	if snapshot.Schema != 1 {
		return fmt.Errorf("unsupported spawn snapshot schema")
	}
	castles, err := data.LoadCastleTable(filepath.Join(o.source, "data/yaml/castles.yaml"))
	if err != nil {
		return err
	}
	if err = bindManifestServices(&manifest, snapshot.NPCs, func(x, y int32, m int16) int32 {
		if castles.GetCastleIDByArea(x, y, m) > 0 {
			return 10
		}
		return 0
	}); err != nil {
		return err
	}
	out, err := os.OpenFile(filepath.Join(o.runtime, "world-manifest.bound.json"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	err = json.NewEncoder(out).Encode(manifest)
	closeErr := out.Close()
	if err != nil {
		return err
	}
	return closeErr
}

// Bind by source/spawn ID, then verify every identifying field. A displaced
// service retains its exact runtime ID; a nearby same-gfx NPC is never guessed.
func bindManifestServices(f *fixtureManifest, rows []serviceSpawnEvidence, taxAt func(int32, int32, int16) int32) error {
	bySpawn := map[int32][]serviceSpawnEvidence{}
	for _, r := range rows {
		if r.Source == "npc" {
			bySpawn[r.SpawnID] = append(bySpawn[r.SpawnID], r)
		}
	}
	bound := append([]fixtureNPC(nil), f.NPCs...)
	seenObjects := map[int32]bool{}
	for i, n := range bound {
		if n.SpawnID == 0 {
			continue
		}
		matches := bySpawn[n.SpawnID]
		if len(matches) != 1 {
			return fmt.Errorf("service spawn%d expected one identity, got %d", n.SpawnID, len(matches))
		}
		r := matches[0]
		if !r.Active || r.ObjectID <= 0 || seenObjects[r.ObjectID] || r.NpcID != n.NpcID || r.GfxID != n.Gfx || r.MapID != n.MapID || r.PlannedX != n.X || r.PlannedY != n.Y {
			return fmt.Errorf("service spawn%d identity/active state mismatch", n.SpawnID)
		}
		if absCoord(r.X-n.X) > 3 || absCoord(r.Y-n.Y) > 3 {
			return fmt.Errorf("service spawn%d relocated beyond point-spawn collision radius", n.SpawnID)
		}
		seenObjects[r.ObjectID] = true
		bound[i].ObjectID, bound[i].X, bound[i].Y = r.ObjectID, r.X, r.Y
		bound[i].CastleTaxRate = taxAt(r.X, r.Y, r.MapID)
		if n.NpcID == 70008 {
			bound[i].CastleTaxRate = 0
		}
	}
	for _, a := range f.Actors {
		var required []int
		switch a.Role {
		case "pve":
			required = []int{a.Shop}
		case "npc":
			required = []int{a.Shop}
			if a.Sell >= 0 {
				required = append(required, a.Sell)
			}
		case "warehouse":
			required = []int{a.Warehouse}
		}
		for _, i := range required {
			if i < 0 || i >= len(bound) {
				return fmt.Errorf("actor%d invalid required service index", a.Index)
			}
			n := bound[i]
			if n.SpawnID == 0 || n.ObjectID <= 0 || n.MapID != a.MapID || absCoord(n.X-a.X) > 5 || absCoord(n.Y-a.Y) > 5 {
				return fmt.Errorf("actor%d service%d is unbound or outside legal action range", a.Index, i)
			}
		}
	}
	f.NPCs = bound
	return nil
}
