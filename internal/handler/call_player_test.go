package handler

import (
	"testing"

	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/world"
)

func TestCallPlayerDestinationSkipsTheTargetTile(t *testing.T) {
	prev := callPlayerIntn
	t.Cleanup(func() { callPlayerIntn = prev })
	n := 0
	callPlayerIntn = func(span int) int {
		n++
		if span != 5 {
			t.Fatalf("span=%d", span)
		}
		return 2 // the center of the 5x5 box
	}
	x, y := callPlayerDestination(120, 80, 4, nil)
	if x != 120 || y != 80 || n != 41*2 {
		t.Fatalf("center-only rolls must fall back after 41 trials, got (%d,%d) calls=%d", x, y, n)
	}

	callPlayerIntn = func(int) int { return 0 }
	x, y = callPlayerDestination(120, 80, 4, nil)
	if x != 118 || y != 78 || tileLineDistance(x, y, 120, 80) != 2 {
		t.Fatalf("first corner should be accepted, got (%d,%d)", x, y)
	}
}

func TestCallPlayerDestinationRejectsBlockedTiles(t *testing.T) {
	prev := callPlayerIntn
	t.Cleanup(func() { callPlayerIntn = prev })
	callPlayerIntn = func(int) int { return 4 }
	x, y := callPlayerDestination(10, 10, 4, rejectCallMap{})
	if x != 10 || y != 10 {
		t.Fatalf("blocked map should land on the target, got (%d,%d)", x, y)
	}
	x, y = callPlayerDestination(10, 10, 4, onlyCallTile{x: 12, y: 12})
	if x != 12 || y != 12 {
		t.Fatalf("only the passable corner should be used, got (%d,%d)", x, y)
	}
}

func TestHandleCallPlayerMovesAGMBesideTheTarget(t *testing.T) {
	prev := callPlayerIntn
	t.Cleanup(func() { callPlayerIntn = prev })
	callPlayerIntn = func(int) int { return 0 }

	ws := world.NewState()
	gm := addNpcActionShowIDPlayer(ws, &world.PlayerInfo{
		Session: newHandlerTestSession(t, 1), SessionID: 1, CharID: 1, Name: "gm",
		AccessLevel: world.AccessLevelGM, X: 100, Y: 100, MapID: 4, ShowID: 10, Heading: 3,
		Inv: world.NewInventory(),
	})
	target := addNpcActionShowIDPlayer(ws, &world.PlayerInfo{
		Session: newHandlerTestSession(t, 2), SessionID: 2, CharID: 2, Name: "Target",
		X: 120, Y: 130, MapID: 7, ShowID: 20, Heading: 1, Inv: world.NewInventory(),
	})
	deps := &Deps{World: ws}

	HandleCallPlayer(gm.Session, callPlayerReader("missing"), deps)
	if gm.X != 100 || gm.ShowID != 10 {
		t.Fatal("unknown name moved the GM")
	}
	HandleCallPlayer(gm.Session, callPlayerReader(""), deps)
	HandleCallPlayer(gm.Session, packet.NewReader([]byte{packet.C_OPCODE_CALL}), deps)
	if gm.X != 100 || gm.Y != 100 {
		t.Fatal("empty name moved the GM")
	}

	plain := addNpcActionShowIDPlayer(ws, &world.PlayerInfo{
		Session: newHandlerTestSession(t, 3), SessionID: 3, CharID: 3, Name: "plain",
		AccessLevel: 0, X: 50, Y: 50, MapID: 4, Inv: world.NewInventory(),
	})
	HandleCallPlayer(plain.Session, callPlayerReader("Target"), deps)
	if plain.X != 50 {
		t.Fatal("a normal player was teleported")
	}
	gm.GMModeOff = true
	HandleCallPlayer(gm.Session, callPlayerReader("target"), deps)
	if gm.X != 100 {
		t.Fatal("gm off still teleported")
	}
	gm.GMModeOff = false

	HandleCallPlayer(gm.Session, callPlayerReader("target"), deps)
	if gm.MapID != target.MapID || gm.ShowID != target.ShowID || gm.Heading != 3 || gm.X != 118 || gm.Y != 128 {
		t.Fatalf("GM landed at (%d,%d) map %d show %d heading %d", gm.X, gm.Y, gm.MapID, gm.ShowID, gm.Heading)
	}
	if target.X != 120 || target.Y != 130 || target.ShowID != 20 {
		t.Fatal("the target was moved")
	}
}

type rejectCallMap struct{}

func (rejectCallMap) IsInMap(int16, int32, int32) bool         { return false }
func (rejectCallMap) IsPassablePoint(int16, int32, int32) bool { return false }

type onlyCallTile struct{ x, y int32 }

func (onlyCallTile) IsInMap(int16, int32, int32) bool { return true }
func (m onlyCallTile) IsPassablePoint(_ int16, x, y int32) bool {
	return x == m.x && y == m.y
}

func callPlayerReader(name string) *packet.Reader {
	w := packet.NewWriterWithOpcode(packet.C_OPCODE_CALL)
	w.WriteS(name)
	return packet.NewReader(w.Bytes())
}
