package system

import (
	"testing"
	"time"

	"github.com/l1jgo/server/internal/config"
	"github.com/l1jgo/server/internal/handler"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

func TestDoorKeySystemClosesWhenTheDeadlineArrives(t *testing.T) {
	ws := world.NewState()
	due := &world.DoorInfo{ID: 1, DoorID: 6006, X: 10, Y: 10, MapID: 2, OpenStatus: world.DoorActionClose}
	waiting := &world.DoorInfo{ID: 2, DoorID: 6007, X: 12, Y: 10, MapID: 2, OpenStatus: world.DoorActionClose}
	already := &world.DoorInfo{ID: 3, DoorID: 6006, X: 14, Y: 10, MapID: 2, OpenStatus: world.DoorActionClose}
	ws.AddDoor(due)
	ws.AddDoor(waiting)
	ws.AddDoor(already)
	due.Open()
	waiting.Open()
	fixed := time.Date(2026, 1, 1, 0, 0, 10, 0, time.UTC)
	due.KeyCloseAt = fixed
	waiting.KeyCloseAt = fixed.Add(time.Second)
	already.KeyCloseAt = fixed.Add(-time.Second)

	sys := NewDoorKeySystem(ws, &handler.Deps{World: ws})
	sys.now = func() time.Time { return fixed }
	sys.Update(0)

	if due.OpenStatus != world.DoorActionClose || !due.KeyCloseAt.IsZero() {
		t.Fatal("a due key door should close and clear its deadline")
	}
	if waiting.OpenStatus != world.DoorActionOpen || waiting.KeyCloseAt.IsZero() {
		t.Fatal("a future deadline closed the door")
	}
	if already.OpenStatus != world.DoorActionClose || !already.KeyCloseAt.IsZero() {
		t.Fatal("a closed door should only clear a past deadline")
	}
}

func TestHandleNpcDeathOpensTheCrystalCaveDoor(t *testing.T) {
	ws := world.NewState()
	match := &world.DoorInfo{ID: 1, DoorID: 5001, X: 1, Y: 1, MapID: 72, OpenStatus: world.DoorActionClose}
	other := &world.DoorInfo{ID: 2, DoorID: 5002, X: 2, Y: 2, MapID: 72, OpenStatus: world.DoorActionClose}
	ws.AddDoor(match)
	ws.AddDoor(other)
	deps := &handler.Deps{World: ws, Log: zap.NewNop(), Config: &config.Config{}}
	npc := &world.NpcInfo{ID: 9, NpcID: 46143, Name: "crystal", X: 1, Y: 1, MapID: 72}
	killer := &world.PlayerInfo{Name: "hunter", CharID: 1}

	handleNpcDeath(npc, killer, nil, deps)

	if !npc.Dead || match.OpenStatus != world.DoorActionOpen || other.OpenStatus != world.DoorActionClose {
		t.Fatalf("death of 46143 should open only door 5001, dead=%v match=%d other=%d", npc.Dead, match.OpenStatus, other.OpenStatus)
	}

	quiet := &world.NpcInfo{ID: 10, NpcID: 45001, Name: "mob", X: 3, Y: 3, MapID: 72}
	handleNpcDeath(quiet, killer, nil, deps)
	if other.OpenStatus != world.DoorActionClose {
		t.Fatal("an unrelated NPC opened a crystal door")
	}
}
