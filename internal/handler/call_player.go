package handler

import (
	"math/rand"
	"strings"

	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/net"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/world"
)

// callPlayerIntn is replaced by tests. Production uses the global generator.
var callPlayerIntn = rand.Intn

// HandleCallPlayer is Eddy C_CallPlayer (opcode 185). A GM is moved beside the
// named online player. The search is L1Location.randomLocation(min=1, max=2, false):
// Chebyshev distance 1 or 2, then the GM's own heading, with no teleport effect.
// The destination uses the target's instance, same as .goto.
func HandleCallPlayer(sess *net.Session, r *packet.Reader, deps *Deps) {
	if sess == nil || deps == nil || deps.World == nil {
		return
	}
	player := deps.World.GetBySession(sess.ID)
	if player == nil || !player.IsGM() {
		return
	}
	if r == nil {
		return
	}
	name := r.ReadS()
	if name == "" {
		return
	}
	target := playerByNameFold(deps.World, name)
	if target == nil {
		return
	}
	var maps callMap
	if deps.MapData != nil {
		maps = deps.MapData
	}
	x, y := callPlayerDestination(target.X, target.Y, target.MapID, maps)
	teleportPlayerInShow(sess, player, x, y, target.MapID, player.Heading, target.ShowID, deps)
}

func playerByNameFold(ws *world.State, name string) *world.PlayerInfo {
	if ws == nil || name == "" {
		return nil
	}
	if p := ws.GetByName(name); p != nil {
		return p
	}
	var found *world.PlayerInfo
	ws.AllPlayers(func(p *world.PlayerInfo) {
		if found == nil && p != nil && strings.EqualFold(p.Name, name) {
			found = p
		}
	})
	return found
}

type callMap interface {
	IsInMap(mapID int16, x, y int32) bool
	IsPassablePoint(mapID int16, x, y int32) bool
}

// callPlayerDestination matches L1Location.randomLocation for min 1 and max 2.
// Java clips the box to the map rectangle first. Go rejects an off-map tile and
// tries again, which is the same rule already used for spawn randomLocation.
func callPlayerDestination(baseX, baseY int32, mapID int16, maps callMap) (int32, int32) {
	const minDist int32 = 1
	const maxDist int32 = 2
	amax := int((1 + maxDist*2) * (1 + maxDist*2))
	amin := int((1 + (minDist-1)*2) * (1 + (minDist-1)*2))
	trialLimit := 40 * amax / (amax - amin)
	span := int(maxDist*2 + 1)
	for trial := 0; trial < trialLimit; trial++ {
		x := baseX - maxDist + int32(callPlayerIntn(span))
		y := baseY - maxDist + int32(callPlayerIntn(span))
		if tileLineDistance(x, y, baseX, baseY) < minDist {
			continue
		}
		if maps == nil || (maps.IsInMap(mapID, x, y) && maps.IsPassablePoint(mapID, x, y)) {
			return x, y
		}
	}
	return baseX, baseY
}

func tileLineDistance(x, y, baseX, baseY int32) int32 {
	dx := x - baseX
	if dx < 0 {
		dx = -dx
	}
	dy := y - baseY
	if dy < 0 {
		dy = -dy
	}
	if dx > dy {
		return dx
	}
	return dy
}

// Ensure *data.MapDataTable satisfies the search without a conversion helper.
var _ callMap = (*data.MapDataTable)(nil)
