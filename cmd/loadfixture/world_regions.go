package main

import (
	"github.com/l1jgo/server/internal/data"
	"path/filepath"
)

// Pick ordinary activity sites outside the original hostile spawn envelopes.
// The world, AI, spawn density, collision and random respawns remain intact.
// Without this, commerce bots are placed in high-level monster territory and
// their deaths turn an active-player capacity test into an idle-connection test.
type worldHostileRegion struct {
	mapID                    int16
	left, top, right, bottom int32
}

func originalHostileRegions(root string, npcs *data.NpcTable) ([]worldHostileRegion, error) {
	spawns, err := data.LoadStaticSpawnLists(filepath.Join(root, "data/yaml/spawn_list.yaml"), filepath.Join(root, "data/yaml/spawn_extra_list.yaml"))
	if err != nil {
		return nil, err
	}
	var regions []worldHostileRegion
	for _, s := range spawns {
		if s.Count <= 0 || (s.MapID != 0 && s.MapID != 4) {
			continue
		}
		n := npcs.Get(s.NpcID)
		if n == nil || !(n.Agro || n.PoisonAtk != 0 || n.Impl == "L1Guard" || (n.Impl == "L1Monster" && n.Level > 20)) {
			continue
		}
		left, right, top, bottom := s.X-s.RandomX, s.X+s.RandomX, s.Y-s.RandomY, s.Y+s.RandomY
		if s.LocX1 != 0 && s.LocX2 != 0 && s.LocY1 != 0 && s.LocY2 != 0 {
			left, right = min(s.LocX1, s.LocX2), max(s.LocX1, s.LocX2)
			top, bottom = min(s.LocY1, s.LocY2), max(s.LocY1, s.LocY2)
		}
		// Beyond the 20-tile activation view, plus the six-tile actor/NPC patch.
		const margin int32 = 24
		regions = append(regions, worldHostileRegion{s.MapID, left - margin, top - margin, right + margin, bottom + margin})
	}
	return regions, nil
}
func outsideHostileRegions(p fixturePoint, regions []worldHostileRegion) bool {
	for _, r := range regions {
		if r.mapID == p.MapID && p.X+2 >= r.left && p.X <= r.right && p.Y+1 >= r.top && p.Y <= r.bottom {
			return false
		}
	}
	return true
}

func entirePatchSafety(m *data.MapDataTable, p fixturePoint) bool {
	for dx := int32(0); dx < 3; dx++ {
		for dy := int32(0); dy < 2; dy++ {
			if !m.IsSafetyZone(p.MapID, p.X+dx, p.Y+dy) {
				return false
			}
		}
	}
	return true
}
