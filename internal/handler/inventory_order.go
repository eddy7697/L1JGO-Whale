package handler

import (
	"slices"
	"time"

	"github.com/l1jgo/server/internal/net"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/world"
)

// HandleInventoryOrder handles Godot's C(240) H(n) n*D(object ID). No reply:
// the client already displays this order. Keep all database work in the
// existing autosave / economic checkpoint / logout paths.
func HandleInventoryOrder(sess *net.Session, r *packet.Reader, deps *Deps) {
	p := deps.World.GetBySession(sess.ID)
	n := int(r.ReadH())
	if p == nil || p.Inv == nil || n == 0 || n > world.MaxInventorySize || r.Remaining() < n*4 {
		return
	}
	now := time.Now()
	if now.Sub(p.LastInventoryOrder) < time.Second {
		return
	}
	p.LastInventoryOrder = now
	// Map only the player's live objects. Consume each object once, then
	// append items omitted by the client (e.g. a concurrent pickup) in order.
	items := p.Inv.Items
	byID := make(map[int32]*world.InvItem, len(items))
	for _, item := range items {
		byID[item.ObjectID] = item
	}
	ordered := make([]*world.InvItem, 0, len(items))
	for i := 0; i < n; i++ {
		id := r.ReadD()
		if item := byID[id]; item != nil {
			ordered = append(ordered, item)
			delete(byID, id)
		}
	}
	for _, item := range items {
		if byID[item.ObjectID] != nil {
			ordered = append(ordered, item)
		}
	}
	// Never shrink a malformed inventory containing duplicate object IDs.
	if len(ordered) == len(items) && !slices.Equal(ordered, items) {
		p.Inv.Items = ordered
		p.Dirty = true
	}
}
