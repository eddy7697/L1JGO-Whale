package handler

import (
	"encoding/binary"
	"testing"
	"time"

	l1net "github.com/l1jgo/server/internal/net"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/world"
)

func TestDragonKeyBlockedWindow(t *testing.T) {
	day := time.Date(2026, 12, 26, 0, 30, 0, 0, time.Local)
	for hour := 0; hour < 24; hour++ {
		blocked := dragonKeyBlocked(day.Add(time.Duration(hour) * time.Hour))
		want := hour >= 8 && hour < 12
		if blocked != want {
			t.Fatalf("hour %d blocked=%v want %v", hour, blocked, want)
		}
	}
}

func TestDragonKeyHoursBlockDoorsWithoutConsuming(t *testing.T) {
	for _, hour := range []int{8, 11} {
		for _, door := range []int32{0, 1, 2, 3} {
			sess, player, key, doorStub, npcStub := newDragonKeySelectFixture(t, 99)
			setDragonKeyHour(t, hour)
			HandleDragonDoorSelect(sess, player, dragonKeySelectReader(key.ObjectID, door), &Deps{
				DragonDoor: doorStub,
				NpcSvc:     npcStub,
			})
			if key.Count != 1 || npcStub.consumedCount != 0 || doorStub.spawned != 0 {
				t.Fatalf("hour %d door %d 不應消耗或生成，count=%d consumed=%d spawned=%d",
					hour, door, key.Count, npcStub.consumedCount, doorStub.spawned)
			}
			pkts := drainHandlerTestPackets(sess)
			if !dragonKeyHasMessage(pkts, 1643) {
				t.Fatalf("hour %d door %d 應回 1643", hour, door)
			}
			if hasSystemMessage(pkts) {
				t.Fatalf("hour %d door %d 不應再顯示尚未實裝", hour, door)
			}
		}
	}
}

func TestDragonKeyHoursIgnoreTheItemDuringTheBan(t *testing.T) {
	sess, player, _, doorStub, npcStub := newDragonKeySelectFixture(t, 40308)
	setDragonKeyHour(t, 9)
	HandleDragonDoorSelect(sess, player, dragonKeySelectReader(1, 0), &Deps{
		DragonDoor: doorStub,
		NpcSvc:     npcStub,
	})
	if npcStub.consumedCount != 0 || doorStub.spawned != 0 {
		t.Fatal("禁用時段不應看物品內容")
	}
	if !dragonKeyHasMessage(drainHandlerTestPackets(sess), 1643) {
		t.Fatal("不是鑰匙也應回 1643")
	}
}

func TestDragonKeyHoursLeaveOtherDoorsAndLaterHoursAlone(t *testing.T) {
	sess, player, key, doorStub, npcStub := newDragonKeySelectFixture(t, dragonKeyItemID)
	setDragonKeyHour(t, 8)
	HandleDragonDoorSelect(sess, player, dragonKeySelectReader(key.ObjectID, 4), &Deps{
		DragonDoor: doorStub,
		NpcSvc:     npcStub,
	})
	if dragonKeyHasMessage(drainHandlerTestPackets(sess), 1643) || npcStub.consumedCount != 0 {
		t.Fatal("門 4 不在 Eddy 的 0–3，8 點也不應回 1643")
	}

	for _, hour := range []int{7, 12} {
		sess, player, key, doorStub, npcStub = newDragonKeySelectFixture(t, dragonKeyItemID)
		setDragonKeyHour(t, hour)
		HandleDragonDoorSelect(sess, player, dragonKeySelectReader(key.ObjectID, 0), &Deps{})
		if key.Count != 1 {
			t.Fatalf("hour %d 沒有龍門管理器時不應消耗鑰匙", hour)
		}
		if dragonKeyHasMessage(drainHandlerTestPackets(sess), 1643) {
			t.Fatalf("hour %d 不應回 1643", hour)
		}

		sess, player, key, doorStub, npcStub = newDragonKeySelectFixture(t, dragonKeyItemID)
		setDragonKeyHour(t, hour)
		HandleDragonDoorSelect(sess, player, dragonKeySelectReader(key.ObjectID, 3), &Deps{
			DragonDoor: doorStub,
			NpcSvc:     npcStub,
		})
		pkts := drainHandlerTestPackets(sess)
		if dragonKeyHasMessage(pkts, 1643) || !hasSystemMessage(pkts) || npcStub.consumedCount != 0 || doorStub.spawned != 0 {
			t.Fatalf("hour %d 第四門仍應顯示尚未實裝且不消耗", hour)
		}
	}

	wantNPC := []int32{keeperAntharas, keeperFafurion, keeperLindvior}
	for door, npcID := range wantNPC {
		sess, player, key, doorStub, npcStub = newDragonKeySelectFixture(t, dragonKeyItemID)
		setDragonKeyHour(t, 12)
		HandleDragonDoorSelect(sess, player, dragonKeySelectReader(key.ObjectID, int32(door)), &Deps{
			DragonDoor: doorStub,
			NpcSvc:     npcStub,
		})
		if npcStub.consumedObjectID != key.ObjectID || npcStub.consumedCount != 1 || doorStub.spawned != npcID {
			t.Fatalf("12 點門 %d 應消耗鑰匙並生成 %d，consumed=%d count=%d spawned=%d",
				door, npcID, npcStub.consumedObjectID, npcStub.consumedCount, doorStub.spawned)
		}
		if dragonKeyHasMessage(drainHandlerTestPackets(sess), 1643) {
			t.Fatalf("12 點門 %d 不應回 1643", door)
		}
	}
}

func TestDragonKeyHoursThroughWindowsPacket(t *testing.T) {
	ws := world.NewState()
	sess := newRecallSession(t, 41)
	player := &world.PlayerInfo{
		Session: sess, SessionID: sess.ID, CharID: 41, Name: "Key",
		Inv: world.NewInventory(),
	}
	key := player.Inv.AddItem(dragonKeyItemID, 1, "key", 0, 0, false, 1)
	ws.AddPlayer(player)
	setDragonKeyHour(t, 10)

	w := packet.NewWriter()
	w.WriteC(packet.C_OPCODE_WINDOWS)
	w.WriteC(6)
	w.WriteD(key.ObjectID)
	w.WriteD(3)
	HandleWindows(sess, packet.NewReader(w.RawBytes()), &Deps{World: ws})

	if key.Count != 1 {
		t.Fatal("視窗封包在禁用時段不應消耗鑰匙")
	}
	pkts := drainHandlerTestPackets(sess)
	if !dragonKeyHasMessage(pkts, 1643) || hasSystemMessage(pkts) {
		t.Fatal("type 6 在 10 點應只回 1643")
	}
}

func setDragonKeyHour(t *testing.T, hour int) {
	t.Helper()
	prev := dragonKeyNow
	dragonKeyNow = func() time.Time {
		return time.Date(2026, 12, 26, hour, 15, 0, 0, time.Local)
	}
	t.Cleanup(func() { dragonKeyNow = prev })
}

func newDragonKeySelectFixture(t *testing.T, itemID int32) (*l1net.Session, *world.PlayerInfo, *world.InvItem, *dragonKeyDoorStub, *cookingNpcServiceStub) {
	t.Helper()
	sess := newRecallSession(t, 1)
	player := &world.PlayerInfo{
		Session: sess, SessionID: sess.ID, CharID: 1, Name: "Key",
		Inv: world.NewInventory(),
	}
	item := player.Inv.AddItem(itemID, 1, "key", 0, 0, false, 1)
	return sess, player, item, &dragonKeyDoorStub{}, &cookingNpcServiceStub{}
}

func dragonKeySelectReader(itemObjID, door int32) *packet.Reader {
	w := packet.NewWriter()
	w.WriteC(0) // NewReader 會略過第 0 byte。
	w.WriteD(itemObjID)
	w.WriteD(door)
	return packet.NewReader(w.RawBytes())
}

func dragonKeyHasMessage(pkts [][]byte, msgID uint16) bool {
	for _, pkt := range pkts {
		if len(pkt) >= 3 && pkt[0] == packet.S_OPCODE_MESSAGE_CODE && binary.LittleEndian.Uint16(pkt[1:3]) == msgID {
			return true
		}
	}
	return false
}

type dragonKeyDoorStub struct {
	spawned int32
}

func (s *dragonKeyDoorStub) GetAvailableCounts() (int, int, int) { return 6, 6, 6 }

func (s *dragonKeyDoorStub) SpawnKeeper(_ *l1net.Session, _ *world.PlayerInfo, npcID int32) {
	s.spawned = npcID
}
