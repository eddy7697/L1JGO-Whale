package world

import (
	"math/rand"
	"slices"
	"testing"
)

// Compare the neighborhood index to a fresh scan of the physical cells,
// including overlap, last departure, cell boundaries, map changes and logout.
func TestPlayerNeighborhoodMatchesRangeDuringMoves(t *testing.T) {
	ws := NewState()
	rng := rand.New(rand.NewSource(27))
	const count = 80
	for sid := uint64(1); sid <= count; sid++ {
		p := makePlayer(sid, int32(sid), 0, 0, 4, int32(sid%2))
		p.Dead = sid%3 == 0
		p.Invisible = sid%4 == 0
		ws.AddPlayer(p)
	}
	compare := func(x, y int32, m int16) {
		t.Helper()
		ids := ws.aoi.GetNearby(x, y, m)
		expected := ws.aoi.GetNearbyIntoRange(x, y, m, 20, nil)
		slices.Sort(ids)
		slices.Sort(expected)
		if !slices.Equal(ids, expected) {
			t.Fatalf("near (%d,%d,%d): IDs %v want %v", x, y, m, ids, expected)
		}
		for show := int32(0); show <= 1; show++ {
			full := ws.GetNearbyPlayersInShowRange(x, y, m, 0, show, 20)
			got := ws.GetNearbyPlayersInShow(x, y, m, 0, show)
			if len(got) != len(full) || ws.HasNearbyPlayerInShow(x, y, m, show) != (len(full) > 0) {
				t.Fatalf("near (%d,%d,%d), show %d: full=%d indexed=%d", x, y, m, show, len(full), len(got))
			}
		}
	}
	for i := 0; i < 1200; i++ {
		sid := uint64(1 + rng.Intn(count))
		p := ws.GetBySession(sid)
		oldX, oldY, oldMap := p.X, p.Y, p.MapID
		x, y, m := int32(rng.Intn(201)-100), int32(rng.Intn(201)-100), int16(4+rng.Intn(3))
		ws.UpdatePosition(sid, x, y, m, 0)
		compare(oldX, oldY, oldMap)
		compare(x, y, m)
		compare(x-20, y+20, m)
		compare(x+21, y-21, m)
	}
	for sid := uint64(1); sid <= count; sid++ {
		p := ws.RemovePlayer(sid)
		compare(p.X, p.Y, p.MapID)
	}
	if len(ws.aoi.nearby) != 0 || len(ws.aoi.cells) != 0 {
		t.Fatal("empty neighborhood retained after all logouts")
	}
}

func TestPassiveMonsterPresenceKeepsVisibilityBoundary(t *testing.T) {
	ws := NewState()
	p := makePlayer(1, 20, 20, -20, 4, 7)
	p.Dead = true
	p.Invisible = true
	ws.AddPlayer(p)
	if !ws.HasNearbyPlayerInShow(0, 0, 4, 7) || ws.HasNearbyPlayerInShow(-1, 0, 4, 7) ||
		ws.HasNearbyPlayerInShow(0, 1, 4, 7) || ws.HasNearbyPlayerInShow(0, 0, 4, 0) ||
		ws.HasNearbyPlayerInShow(0, 0, 0, 7) {
		t.Fatal("presence must include invisible/dead players within 20 tiles of the same map and show")
	}
	// Same-cell movement must be visible without rebuilding the index.
	ws.UpdatePosition(1, 21, -20, 4, 0)
	if ws.HasNearbyPlayerInShow(0, 0, 4, 7) {
		t.Fatal("position cached across movement")
	}
}
