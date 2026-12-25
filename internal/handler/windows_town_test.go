package handler

import (
	"testing"

	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

func expectedTownBox(x, y int32) []byte {
	w := packet.NewWriterWithOpcode(packet.S_OPCODE_EVENT)
	w.WriteC(176)
	w.WriteC(1)
	w.WriteH(uint16(x))
	w.WriteH(uint16(y))
	return w.Bytes()
}

func TestTownTeleportRectsMatchEddy(t *testing.T) {
	prev := townTeleportRoll
	t.Cleanup(func() { townTeleportRoll = prev })

	townTeleportRoll = func(int) int { return 0 }
	near := []struct {
		index, point int
		x, y         int32
	}{
		{1, 0, 34079, 33136},
		{1, 1, 33970, 33243},
		{1, 2, 33925, 33351},
		{2, 0, 32615, 32719},
		{2, 1, 32621, 32788},
		{3, 0, 33501, 32765},
		{3, 1, 33440, 32784},
	}
	for _, spot := range near {
		x, y := townTeleportXY(spot.index, spot.point)
		if x != spot.x || y != spot.y {
			t.Fatalf("index %d point %d = %d,%d", spot.index, spot.point, x, y)
		}
	}

	townTeleportRoll = func(n int) int { return n - 1 }
	far := []struct {
		index, point int
		x, y         int32
	}{
		{1, 0, 34090, 33150},
		{1, 1, 33979, 33256},
		{1, 2, 33938, 33359},
		{2, 0, 32625, 32725},
		{2, 1, 32629, 32800},
		{3, 0, 33511, 32773},
		{3, 1, 33450, 32794},
	}
	for _, spot := range far {
		x, y := townTeleportXY(spot.index, spot.point)
		if x != spot.x || y != spot.y {
			t.Fatalf("far index %d point %d = %d,%d", spot.index, spot.point, x, y)
		}
	}

	if x, y := townTeleportXY(9, 4); x != 0 || y != 0 {
		t.Fatalf("unknown spot = %d,%d", x, y)
	}
}

func TestTownTeleportStaysOnTheSameMap(t *testing.T) {
	prev := townTeleportRoll
	t.Cleanup(func() { townTeleportRoll = prev })
	townTeleportRoll = func(int) int { return 0 }

	ws := world.NewState()
	sess := newRecallSession(t, 1)
	player := &world.PlayerInfo{
		CharID: 1, Name: "Ada", SessionID: sess.ID, Session: sess,
		X: 100, Y: 200, MapID: 4, Heading: 3, Level: 10, HP: 10, MaxHP: 10,
		Inv: world.NewInventory(),
	}
	ws.AddPlayer(player)
	deps := &Deps{World: ws, Log: zap.NewNop()}

	HandleWindows(sess, packet.NewReader([]byte{packet.C_OPCODE_WINDOWS, 0x30, 1, 0, 0, 0}), deps)
	if player.X != 34079 || player.Y != 33136 || player.MapID != 4 || player.Heading != 3 {
		t.Fatalf("moved to %d,%d map %d heading %d", player.X, player.Y, player.MapID, player.Heading)
	}
	if !packetsContain(drainHandlerTestPackets(sess), expectedTownBox(34079, 33136)) {
		t.Fatal("missing town teleport box")
	}

	HandleWindows(sess, packet.NewReader([]byte{packet.C_OPCODE_WINDOWS, 0x30, 9, 0, 0, 0}), deps)
	if player.X != 0 || player.Y != 0 || player.MapID != 4 || player.Heading != 3 {
		t.Fatalf("unknown index landed at %d,%d map %d heading %d", player.X, player.Y, player.MapID, player.Heading)
	}
}
