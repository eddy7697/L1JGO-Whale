package handler

import (
	"bytes"
	"testing"

	l1net "github.com/l1jgo/server/internal/net"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

func locationRequest(name string, mapID, x, y uint16, msgID byte) *packet.Reader {
	w := packet.NewWriterWithOpcode(packet.C_OPCODE_WINDOWS)
	w.WriteC(0x0b)
	w.WriteS(name)
	w.WriteH(mapID)
	w.WriteH(x)
	w.WriteH(y)
	w.WriteC(msgID)
	return packet.NewReader(w.Bytes())
}

func expectedLocationPin(sender string, mapID, x, y uint16, msgID byte) []byte {
	w := packet.NewWriterWithOpcode(packet.S_OPCODE_EVENT)
	w.WriteC(0x6f)
	w.WriteS(sender)
	w.WriteH(mapID)
	w.WriteH(x)
	w.WriteH(y)
	w.WriteC(msgID)
	return w.Bytes()
}

func expectedLocationReply(name string) []byte {
	w := packet.NewWriterWithOpcode(packet.S_OPCODE_MESSAGE_CODE)
	w.WriteH(1783)
	w.WriteC(1)
	w.WriteS(name)
	return w.Bytes()
}

func addLocationPlayer(ws *world.State, id uint64, name string, sess *l1net.Session) *world.PlayerInfo {
	p := &world.PlayerInfo{
		CharID: int32(id), Name: name, SessionID: sess.ID, Session: sess,
		X: 10, Y: 20, MapID: 4, Level: 20, HP: 100, MaxHP: 100,
		Inv: world.NewInventory(),
	}
	ws.AddPlayer(p)
	return p
}

func packetsContain(packets [][]byte, want []byte) bool {
	for _, pkt := range packets {
		if bytes.Equal(pkt, want) {
			return true
		}
	}
	return false
}

func TestSendLocationForwardsTheClientCoordinates(t *testing.T) {
	ws := world.NewState()
	ada := newRecallSession(t, 1)
	bea := newRecallSession(t, 2)
	addLocationPlayer(ws, 1, "Ada", ada)
	addLocationPlayer(ws, 2, "Bea", bea)
	deps := &Deps{World: ws, Log: zap.NewNop()}

	HandleWindows(ada, locationRequest("bea", 15, 200, 300, 7), deps)

	if !packetsContain(drainHandlerTestPackets(bea), expectedLocationPin("Ada", 15, 200, 300, 7)) {
		t.Fatal("target did not receive the location pin")
	}
	if !packetsContain(drainHandlerTestPackets(ada), expectedLocationReply("bea")) {
		t.Fatal("sender did not receive message 1783")
	}
}

func TestSendLocationIgnoresAnEmptyOrMissingName(t *testing.T) {
	ws := world.NewState()
	ada := newRecallSession(t, 1)
	addLocationPlayer(ws, 1, "Ada", ada)
	deps := &Deps{World: ws, Log: zap.NewNop()}

	HandleWindows(ada, locationRequest("", 15, 1, 2, 3), deps)
	HandleWindows(ada, locationRequest("Nobody", 15, 1, 2, 3), deps)

	if pkts := drainHandlerTestPackets(ada); len(pkts) != 0 {
		t.Fatalf("unexpected packets: %d", len(pkts))
	}
}
