package system

import (
	"time"

	coresys "github.com/l1jgo/server/internal/core/system"
	"github.com/l1jgo/server/internal/handler"
	"github.com/l1jgo/server/internal/world"
)

// DoorKeySystem closes gold and silver key doors when their deadline arrives.
// Eddy uses a java.util.Timer; this server stays on the game loop so the door
// is not mutated from another goroutine. The handler records KeyCloseAt.
type DoorKeySystem struct {
	ws   *world.State
	deps *handler.Deps
	now  func() time.Time
}

// NewDoorKeySystem builds the key-door closer.
func NewDoorKeySystem(ws *world.State, deps *handler.Deps) *DoorKeySystem {
	return &DoorKeySystem{ws: ws, deps: deps}
}

func (s *DoorKeySystem) Phase() coresys.Phase { return coresys.PhasePostUpdate }

// Update closes every key door whose deadline is due and clears that deadline.
// A door that is already closed or destroyed is left as it is.
func (s *DoorKeySystem) Update(dt time.Duration) {
	if s == nil || s.ws == nil {
		return
	}
	now := time.Now()
	if s.now != nil {
		now = s.now()
	}
	s.ws.EachDoor(func(door *world.DoorInfo) {
		if door == nil || door.KeyCloseAt.IsZero() || now.Before(door.KeyCloseAt) {
			return
		}
		door.KeyCloseAt = time.Time{}
		if door.Close() && s.deps != nil && s.deps.World != nil {
			handler.BroadcastDoorClose(door, s.deps)
		}
	})
}
