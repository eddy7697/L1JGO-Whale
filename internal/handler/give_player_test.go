package handler

import (
	"bytes"
	"testing"

	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/world"
)

func TestGiveItemToPlayerMovesStackAndNotifies(t *testing.T) {
	ws, giver, recv := newGivePair(t)
	potion := giver.Inv.AddItem(40010, 5, "potion", 0, 0, true, 1)
	HandleGiveItem(giver.Session, giveItemPacket(recv.CharID, potion.ObjectID, 2), &Deps{World: ws})

	if potion.Count != 3 || giver.Inv.FindByObjectID(potion.ObjectID) != potion {
		t.Fatalf("來源應留下 3 個且沿用原物件，count=%d", potion.Count)
	}
	got := recv.Inv.FindByItemID(40010)
	if got == nil || got.Count != 2 || got.ObjectID == potion.ObjectID {
		t.Fatalf("對方應收到新堆疊 2 個，got=%v", got)
	}
	if !giveHasPacket(drainHandlerTestPackets(recv.Session), giveNotice("Aria", "potion (2)")) {
		t.Fatal("對方應收到 143，名稱帶本次數量")
	}
	if giveHasMessage(drainHandlerTestPackets(giver.Session), 143) {
		t.Fatal("給予者自己不應收到 143")
	}

	HandleGiveItem(giver.Session, giveItemPacket(recv.CharID, potion.ObjectID, 3), &Deps{World: ws})
	if giver.Inv.FindByItemID(40010) != nil || got.Count != 5 {
		t.Fatalf("整疊併入後來源應清空、對方應為 5，got=%d", got.Count)
	}
	if !giveHasPacket(drainHandlerTestPackets(recv.Session), giveNotice("Aria", "potion (3)")) {
		t.Fatal("併入既有堆疊仍應以本次數量通知")
	}
}

func TestGiveItemToPlayerRejectsRangeWeightSlotsAndAmount(t *testing.T) {
	ws, giver, recv := newGivePair(t)
	potion := giver.Inv.AddItem(40010, 5, "potion", 0, 0, true, 1)

	recv.X = 104
	HandleGiveItem(giver.Session, giveItemPacket(recv.CharID, potion.ObjectID, 1), &Deps{World: ws})
	if potion.Count != 5 || !giveHasMessage(drainHandlerTestPackets(giver.Session), 142) {
		t.Fatal("Chebyshev 4 格應回 142 且不轉移")
	}

	recv.X = 103
	recv.MapID = 5
	HandleGiveItem(giver.Session, giveItemPacket(recv.CharID, potion.ObjectID, 1), &Deps{World: ws})
	if potion.Count != 5 || !giveHasMessage(drainHandlerTestPackets(giver.Session), 142) {
		t.Fatal("不同地圖應回 142")
	}

	recv.MapID = 4
	recv.Str, recv.Con = 1, 1
	heavy := giver.Inv.AddItem(1, 1, "anvil", 0, 400000, false, 1)
	HandleGiveItem(giver.Session, giveItemPacket(recv.CharID, heavy.ObjectID, 1), &Deps{World: ws})
	if giver.Inv.FindByObjectID(heavy.ObjectID) == nil || !giveHasMessage(drainHandlerTestPackets(giver.Session), 942) {
		t.Fatal("超重應回 942 且物品留在來源")
	}
	recv.Str, recv.Con = 20, 20

	recv.Inv.AddItem(40010, 1, "potion", 0, 0, true, 1)
	for recv.Inv.Size() < world.MaxInventorySize {
		recv.Inv.AddItem(int32(1000+recv.Inv.Size()), 1, "filler", 0, 0, false, 1)
	}
	extra := giver.Inv.AddItem(9, 1, "gem", 0, 0, false, 1)
	HandleGiveItem(giver.Session, giveItemPacket(recv.CharID, extra.ObjectID, 1), &Deps{World: ws})
	if giver.Inv.FindByObjectID(extra.ObjectID) == nil || !giveHasMessage(drainHandlerTestPackets(giver.Session), 942) {
		t.Fatal("背包已滿且不能堆疊時應回 942")
	}

	HandleGiveItem(giver.Session, giveItemPacket(recv.CharID, potion.ObjectID, 1), &Deps{World: ws})
	if potion.Count != 4 || recv.Inv.FindByItemID(40010).Count != 2 {
		t.Fatal("滿包仍應能堆進既有物品")
	}

	recv.Inv.FindByItemID(40010).Count = 2000000000
	HandleGiveItem(giver.Session, giveItemPacket(recv.CharID, potion.ObjectID, 1), &Deps{World: ws})
	if potion.Count != 4 || !giveHasMessage(drainHandlerTestPackets(giver.Session), 942) {
		t.Fatal("超過 20 億應回 942")
	}
}

func TestGiveItemToPlayerKeepsActiveDollAndCollar(t *testing.T) {
	ws, giver, recv := newGivePair(t)
	dollItem := giver.Inv.AddItem(41248, 1, "doll", 0, 0, false, 1)
	ws.AddDoll(&world.DollInfo{ID: 200000101, OwnerCharID: giver.CharID, ItemObjID: dollItem.ObjectID, X: 1, Y: 1, MapID: 4})
	HandleGiveItem(giver.Session, giveItemPacket(recv.CharID, dollItem.ObjectID, 1), &Deps{World: ws})
	if giver.Inv.FindByObjectID(dollItem.ObjectID) == nil || recv.Inv.FindByItemID(41248) != nil {
		t.Fatal("使用中的娃娃不能給出")
	}
	if !giveHasMessage(drainHandlerTestPackets(giver.Session), 1181) {
		t.Fatal("使用中的娃娃應回 1181")
	}

	collar := giver.Inv.AddItem(40314, 1, "collar", 0, 0, false, 1)
	ws.AddPet(&world.PetInfo{ID: 200000102, OwnerCharID: giver.CharID, ItemObjID: collar.ObjectID, X: 2, Y: 2, MapID: 4})
	HandleGiveItem(giver.Session, giveItemPacket(recv.CharID, collar.ObjectID, 1), &Deps{World: ws})
	pkts := drainHandlerTestPackets(giver.Session)
	if !giveHasMessage(pkts, 1187) || giveHasMessage(pkts, 210) || giver.Inv.FindByObjectID(collar.ObjectID) == nil {
		t.Fatal("使用中的項圈應回 1187，而不是 210")
	}
}

func TestGiveItemToPlayerIgnoresSelfDeadTeleportAndGenericNPC(t *testing.T) {
	ws, giver, recv := newGivePair(t)
	item := giver.Inv.AddItem(40010, 4, "potion", 0, 0, true, 1)

	HandleGiveItem(giver.Session, giveItemPacket(giver.CharID, item.ObjectID, 1), &Deps{World: ws})
	recv.Dead = true
	HandleGiveItem(giver.Session, giveItemPacket(recv.CharID, item.ObjectID, 1), &Deps{World: ws})
	recv.Dead = false
	recv.HasTeleport = true
	HandleGiveItem(giver.Session, giveItemPacket(recv.CharID, item.ObjectID, 1), &Deps{World: ws})
	recv.HasTeleport = false
	HandleGiveItem(giver.Session, giveItemPacket(recv.CharID, item.ObjectID, 0), &Deps{World: ws})
	HandleGiveItem(giver.Session, giveItemPacket(recv.CharID, item.ObjectID, 5), &Deps{World: ws})
	ws.AddNpc(&world.NpcInfo{ID: 200000201, NpcID: 70000, Name: "merchant", X: 101, Y: 100, MapID: 4})
	HandleGiveItem(giver.Session, giveItemPacket(200000201, item.ObjectID, 1), &Deps{World: ws})

	if item.Count != 4 || recv.Inv.FindByItemID(40010) != nil {
		t.Fatal("自己、死亡、傳送中、數量不合法與一般 NPC 都不應轉移")
	}
	pkts := drainHandlerTestPackets(giver.Session)
	if giveHasMessage(pkts, 142) || giveHasMessage(pkts, 143) || giveHasMessage(pkts, 942) {
		t.Fatal("這些拒絕不應送出距離、負重或收到物品的訊息")
	}
}

func TestGiveItemToPlayerMovesEquipmentIdentityAndLight(t *testing.T) {
	ws, giver, recv := newGivePair(t)
	sword := giver.Inv.AddItem(31, 1, "Sword", 0, 0, false, 1)
	sword.EnchantLvl = 7
	sword.Identified = true
	sword.Durability = 2
	swordID := sword.ObjectID
	HandleGiveItem(giver.Session, giveItemPacket(recv.CharID, swordID, 1), &Deps{World: ws})
	moved := recv.Inv.FindByObjectID(swordID)
	if giver.Inv.FindByObjectID(swordID) != nil || moved == nil || moved.EnchantLvl != 7 || moved.Durability != 2 {
		t.Fatal("武器應帶著原物件編號、強化與損傷移到對方")
	}
	if !giveHasPacket(drainHandlerTestPackets(recv.Session), giveNotice("Aria", "+7 Sword")) {
		t.Fatal("已鑑定武器的 143 應帶強化等級")
	}

	lamp := giver.Inv.AddItem(40001, 1, "lamp", 0, 0, false, 1)
	lamp.NowLighting = true
	giver.LightSize = 11
	HandleGiveItem(giver.Session, giveItemPacket(recv.CharID, lamp.ObjectID, 1), &Deps{World: ws})
	if giver.Inv.FindByItemID(40001) != nil || !recv.Inv.FindByItemID(40001).NowLighting {
		t.Fatal("點亮的燈具應跟著物品走")
	}
	if giver.LightSize != 0 || recv.LightSize != 11 {
		t.Fatalf("光源應改到接收者，giver=%d recv=%d", giver.LightSize, recv.LightSize)
	}
}

func newGivePair(t *testing.T) (*world.State, *world.PlayerInfo, *world.PlayerInfo) {
	t.Helper()
	ws := world.NewState()
	giver := &world.PlayerInfo{
		Session: newRecallSession(t, 1), CharID: 11, Name: "Aria",
		X: 100, Y: 100, MapID: 4, ShowID: 1, Str: 20, Con: 20,
		Inv: world.NewInventory(),
	}
	recv := &world.PlayerInfo{
		Session: newRecallSession(t, 2), CharID: 22, Name: "Bert",
		X: 103, Y: 100, MapID: 4, ShowID: 9, Str: 20, Con: 20,
		Inv: world.NewInventory(),
	}
	giver.SessionID = giver.Session.ID
	recv.SessionID = recv.Session.ID
	ws.AddPlayer(giver)
	ws.AddPlayer(recv)
	return ws, giver, recv
}

func giveItemPacket(targetID, itemObjID, count int32) *packet.Reader {
	w := packet.NewWriter()
	w.WriteC(packet.C_OPCODE_GIVE)
	w.WriteD(targetID)
	w.WriteH(0)
	w.WriteH(0)
	w.WriteD(itemObjID)
	w.WriteD(count)
	return packet.NewReader(w.RawBytes())
}

func giveNotice(from, item string) []byte {
	w := packet.NewWriterWithOpcode(packet.S_OPCODE_MESSAGE_CODE)
	w.WriteH(143)
	w.WriteC(2)
	w.WriteS(from)
	w.WriteS(item)
	return w.Bytes()
}

func giveHasPacket(pkts [][]byte, want []byte) bool {
	for _, pkt := range pkts {
		if bytes.Equal(pkt, want) {
			return true
		}
	}
	return false
}

func giveHasMessage(pkts [][]byte, msgID uint16) bool {
	for _, pkt := range pkts {
		if isServerMessage(pkt, msgID) {
			return true
		}
	}
	return false
}
