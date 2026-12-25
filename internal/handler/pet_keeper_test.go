package handler

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/persist"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

func TestMerchantPetListUsesRetrievePacket(t *testing.T) {
	fx := newPetKeeper(t, 0, 12)
	good := fx.collar(501, petCollarNormal, 1, "項圈", 77, 2, false)
	fx.pets.put(fx.row(501, 9001, 45046, "小狼", 99, 10, 40))
	fx.collar(502, petCollarNormal, 2, "堆疊", 1, 0, true)
	fx.collar(503, 40010, 1, "紅水", 1, 0, true)
	fx.pets.put(fx.row(504, 9002, 45046, "沒項圈", 5, 10, 40))
	dead := fx.collar(505, petCollarHigher, 1, "高等", 8, 0, true)
	fx.pets.put(fx.row(dead.ObjectID, 9003, 45046, "死", 5, 0, 0))
	high := fx.collar(506, petCollarHigher, 1, "高", 9, 1, true)
	fx.pets.put(fx.row(high.ObjectID, fx.player.CharID, 45046, "撞號", 5, 10, 40))
	unknown := fx.collar(507, petCollarNormal, 1, "未知", 3, 0, true)
	fx.pets.put(fx.row(unknown.ObjectID, 9004, 1, "無模板", 5, 10, 40))

	HandleNpcAction(fx.player.Session, keeperAction(fx.npc.ID, "WithdrawNPC"), fx.deps)

	pkts := drainHandlerTestPackets(fx.player.Session)
	if len(pkts) != 1 || !bytes.Equal(pkts[0], keeperListPacket(fx.npc.ID, good)) {
		t.Fatalf("清單應只有未召喚、資料完整的項圈，got %d packets", len(pkts))
	}
}

func TestMerchantPetListIsSentWhenEmpty(t *testing.T) {
	fx := newPetKeeper(t, 0, 12)
	HandleNpcAction(fx.player.Session, keeperAction(fx.npc.ID, "withdrawnpc"), fx.deps)
	pkts := drainHandlerTestPackets(fx.player.Session)
	if len(pkts) != 1 || !bytes.Equal(pkts[0], keeperListPacket(fx.npc.ID)) {
		t.Fatal("沒有寵物時仍要送出筆數為零的清單")
	}
}

func TestWithdrawPetSpawnsAtStoredStatsAndKeepsCollar(t *testing.T) {
	fx := newPetKeeper(t, 1, 6) // 騎士沒有魅力加成，6 點剛好一隻一般寵物
	fx.gold(1000)
	collar := fx.collar(501, petCollarNormal, 1, "項圈", 77, 0, true)
	fx.pets.put(fx.row(501, 9001, 45046, "小狼", 5, 30, 40))
	fx.pets.rows[501].MP = 2
	fx.pets.rows[501].MaxMP = 8

	HandleBuySell(fx.player.Session, keeperResult(fx.npc.ID, [2]int32{501, 0}, [2]int32{501, 1}), fx.deps)

	pet := fx.ws.GetPet(9001)
	if pet == nil || pet.OwnerCharID != fx.player.CharID || pet.ItemObjID != 501 || pet.PetCost != 6 || pet.Heading != 5 {
		t.Fatalf("領出的寵物應使用項圈裡的物件 ID 與朝向 5，pet=%+v", pet)
	}
	if pet.HP != 40 || pet.MaxHP != 40 || pet.MP != 8 || pet.MaxMP != 8 || pet.Name != "小狼" || pet.MapID != fx.player.MapID || pet.ShowID != fx.player.ShowID {
		t.Fatalf("領出應以保存的最大血魔補滿，pet=%+v", pet)
	}
	if dx, dy := pet.X-fx.player.X, pet.Y-fx.player.Y; dx < -2 || dx > 2 || dy < -2 || dy > 2 {
		t.Fatalf("生成點應在主人兩格內，pet=(%d,%d)", pet.X, pet.Y)
	}
	if fx.player.Inv.GetAdena() != 885 || fx.player.Inv.FindByObjectID(collar.ObjectID) == nil {
		t.Fatalf("應扣 115 金幣並留下項圈，adena=%d", fx.player.Inv.GetAdena())
	}
	if fx.ws.GetPetByItemObjID(501) == nil {
		t.Fatal("領出後同一項圈不能再被當成保管中的寵物")
	}
}

func TestWithdrawTigerCostsTwelveAndUsesClassBonus(t *testing.T) {
	fx := newPetKeeper(t, 2, 0) // 精靈 +12，剛好領一隻虎男
	fx.gold(115)
	fx.collar(501, petCollarNormal, 1, "項圈", 1, 0, true)
	fx.pets.put(fx.row(501, 9001, 45313, "虎", 5, 20, 20))

	HandleBuySell(fx.player.Session, keeperResult(fx.npc.ID, [2]int32{501, 1}), fx.deps)

	pet := fx.ws.GetPet(9001)
	if pet == nil || pet.PetCost != 12 || fx.player.Inv.GetAdena() != 0 {
		t.Fatalf("精靈應能領出消耗 12 魅力的虎男，pet=%+v gold=%d", pet, fx.player.Inv.GetAdena())
	}

	knight := newPetKeeper(t, 1, 6)
	knight.gold(500)
	knight.collar(501, petCollarNormal, 1, "項圈", 1, 0, true)
	knight.pets.put(knight.row(501, 9001, 45313, "虎", 5, 20, 20))
	HandleBuySell(knight.player.Session, keeperResult(knight.npc.ID, [2]int32{501, 1}), knight.deps)
	if knight.ws.GetPet(9001) != nil || knight.player.Inv.GetAdena() != 500 || !keeperSawCode(drainHandlerTestPackets(knight.player.Session), 489) {
		t.Fatal("騎士 6 點魅力不能領虎男，也不應扣錢")
	}
}

func TestWithdrawValidatesTheWholeBatchBeforeSpawning(t *testing.T) {
	fx := newPetKeeper(t, 2, 0) // 12 點，第一隻虎男用完，第二隻一般寵物應讓整批失敗
	fx.gold(1000)
	fx.collar(501, petCollarNormal, 1, "虎圈", 1, 0, true)
	fx.collar(502, petCollarNormal, 1, "狼圈", 1, 0, true)
	fx.pets.put(fx.row(501, 9001, 45313, "虎", 5, 20, 20))
	fx.pets.put(fx.row(502, 9002, 45046, "狼", 5, 20, 20))

	HandleBuySell(fx.player.Session, keeperResult(fx.npc.ID, [2]int32{501, 1}, [2]int32{502, 1}), fx.deps)

	if fx.ws.GetPet(9001) != nil || fx.ws.GetPet(9002) != nil || fx.player.Inv.GetAdena() != 1000 {
		t.Fatal("魅力在第二隻不夠時，第一隻也不能生成，金幣不能扣")
	}
	if !keeperSawCode(drainHandlerTestPackets(fx.player.Session), 489) {
		t.Fatal("應送出 489")
	}
}

func TestWithdrawRejectsBadCountDuplicateAndStaleList(t *testing.T) {
	fx := newPetKeeper(t, 0, 25)
	fx.gold(1000)
	fx.collar(501, petCollarNormal, 1, "甲", 1, 0, true)
	fx.collar(502, petCollarNormal, 1, "乙", 1, 0, true)
	fx.pets.put(fx.row(501, 9001, 45046, "甲", 5, 20, 20))
	fx.pets.put(fx.row(502, 9001, 45046, "乙", 5, 20, 20))

	HandleBuySell(fx.player.Session, keeperResult(fx.npc.ID, [2]int32{501, 1}, [2]int32{502, 2}), fx.deps)
	if fx.ws.PetCount() != 0 || fx.player.Inv.GetAdena() != 1000 || keeperHasText(drainHandlerTestPackets(fx.player.Session)) {
		t.Fatal("任一列數量不是 1 時應靜默取消整批")
	}

	HandleBuySell(fx.player.Session, keeperResult(fx.npc.ID, [2]int32{501, 1}, [2]int32{502, 1}), fx.deps)
	if fx.ws.PetCount() != 0 || fx.player.Inv.GetAdena() != 1000 || !keeperSawText(drainHandlerTestPackets(fx.player.Session), petListChanged) {
		t.Fatal("兩條項圈指向同一隻寵物時應提示清單已變更")
	}

	fx.pets.rows[502].ObjID = 9002
	fx.ws.AddPet(&world.PetInfo{ID: 9100, OwnerCharID: fx.player.CharID, ItemObjID: 502, X: 1, Y: 1, MapID: 4})
	HandleBuySell(fx.player.Session, keeperResult(fx.npc.ID, [2]int32{502, 1}), fx.deps)
	if fx.ws.GetPet(9002) != nil || !keeperSawText(drainHandlerTestPackets(fx.player.Session), petListChanged) {
		t.Fatal("已經領出的項圈應提示清單已變更")
	}
}

func TestWithdrawRequiresExactPacketLengthAdenaAndRange(t *testing.T) {
	fx := newPetKeeper(t, 0, 12)
	fx.gold(114)
	fx.collar(501, petCollarNormal, 1, "項圈", 1, 0, true)
	fx.pets.put(fx.row(501, 9001, 45046, "狼", 5, 20, 20))

	short := packet.NewWriterWithOpcode(161)
	short.WriteD(fx.npc.ID)
	short.WriteC(12)
	short.WriteH(1)
	HandleBuySell(fx.player.Session, packet.NewReader(short.Bytes()), fx.deps)

	extra := packet.NewWriterWithOpcode(161)
	extra.WriteD(fx.npc.ID)
	extra.WriteC(12)
	extra.WriteH(1)
	extra.WriteD(501)
	extra.WriteD(1)
	extra.WriteC(1)
	HandleBuySell(fx.player.Session, packet.NewReader(extra.Bytes()), fx.deps)
	if fx.ws.PetCount() != 0 || keeperHasText(drainHandlerTestPackets(fx.player.Session)) {
		t.Fatal("長度不剛好的封包應整批忽略")
	}

	HandleBuySell(fx.player.Session, keeperResult(fx.npc.ID, [2]int32{501, 1}), fx.deps)
	if fx.ws.PetCount() != 0 || fx.player.Inv.GetAdena() != 114 || !keeperSawCode(drainHandlerTestPackets(fx.player.Session), 189) {
		t.Fatal("金幣不足應送 189，且不生成寵物")
	}

	fx.gold(1) // 補到 115，但先拉遠
	fx.npc.X = fx.player.X + 11
	HandleBuySell(fx.player.Session, keeperResult(fx.npc.ID, [2]int32{501, 1}), fx.deps)
	if fx.ws.PetCount() != 0 || fx.player.Inv.GetAdena() != 115 {
		t.Fatal("超過 10 格不應領取")
	}
	fx.npc.X = fx.player.X + 10
	fx.npc.ShowID = fx.player.ShowID + 1
	HandleBuySell(fx.player.Session, keeperResult(fx.npc.ID, [2]int32{501, 1}), fx.deps)
	if fx.ws.PetCount() != 0 {
		t.Fatal("不同副本不應領取")
	}
	fx.npc.ShowID = fx.player.ShowID
	fx.npc.MapID = fx.player.MapID + 1
	HandleBuySell(fx.player.Session, keeperResult(fx.npc.ID, [2]int32{501, 1}), fx.deps)
	if fx.ws.PetCount() != 0 {
		t.Fatal("不同地圖不應領取")
	}
	fx.npc.MapID = fx.player.MapID
	HandleBuySell(fx.player.Session, keeperResult(fx.npc.ID, [2]int32{501, 1}), fx.deps)
	if fx.ws.GetPet(9001) == nil || fx.player.Inv.GetAdena() != 0 {
		t.Fatal("10 格內應扣 115 並領出")
	}
}

func TestPowerItemTypeTwelveDoesNotWithdrawPets(t *testing.T) {
	fx := newPetKeeper(t, 0, 20)
	fx.gold(500)
	fx.npc.Impl = "L1PowerItem"
	fx.collar(501, petCollarNormal, 1, "項圈", 1, 0, true)
	fx.pets.put(fx.row(501, 9001, 45046, "狼", 5, 20, 20))

	HandleBuySell(fx.player.Session, keeperResult(fx.npc.ID, [2]int32{501, 1}), fx.deps)
	if fx.ws.GetPet(9001) != nil || fx.player.Inv.GetAdena() != 500 {
		t.Fatal("強化商店的 type 12 不應領出寵物")
	}
}

func TestExistingCompanionsReduceWithdrawCharisma(t *testing.T) {
	fx := newPetKeeper(t, 1, 18)
	fx.gold(115)
	fx.ws.AddPet(&world.PetInfo{ID: 80002, OwnerCharID: fx.player.CharID, ItemObjID: 1, PetCost: 12, X: 1, Y: 1, MapID: 9})
	fx.ws.AddSummon(&world.SummonInfo{ID: 80003, OwnerCharID: fx.player.CharID, PetCost: 0, GMSummoned: true, X: 2, Y: 2, MapID: 9})
	fx.collar(501, petCollarNormal, 1, "項圈", 1, 0, true)
	fx.pets.put(fx.row(501, 9001, 45046, "狼", 5, 20, 20))

	HandleBuySell(fx.player.Session, keeperResult(fx.npc.ID, [2]int32{501, 1}), fx.deps)
	if fx.ws.GetPet(9001) == nil || fx.player.Inv.GetAdena() != 0 {
		t.Fatal("已領出的 12 點寵物要佔魅力；GM 召喚的 0 點不應再佔")
	}
}

func TestDepositReturnsItemsAndClosesTheDialog(t *testing.T) {
	fx := newPetKeeper(t, 0, 12)
	pet := &world.PetInfo{
		ID: 9001, OwnerCharID: fx.player.CharID, ItemObjID: 501, NpcID: 45046,
		Name: "小狼", Level: 6, HP: 15, MaxHP: 40, MP: 3, MaxMP: 8, Exp: 20,
		X: fx.player.X, Y: fx.player.Y, MapID: fx.player.MapID, ShowID: fx.player.ShowID,
		Items: []*world.PetInvItem{{ItemID: 40010, ObjectID: 777, Name: "紅水", GfxID: 11, Count: 1, Bless: 1}},
	}
	fx.ws.AddPet(pet)
	other := &world.PetInfo{
		ID: 9002, OwnerCharID: 99, ItemObjID: 502, NpcID: 45046,
		X: 1, Y: 1, MapID: 4, Items: []*world.PetInvItem{{ItemID: 40011, ObjectID: 778, Count: 1}},
	}
	fx.ws.AddPet(other)
	for fx.player.Inv.Size() < world.MaxInventorySize {
		fx.player.Inv.AddItem(1, 1, "滿", 1, 0, false, 0)
	}

	fx.npc.X = fx.player.X + 11
	HandleNpcAction(fx.player.Session, keeperAction(fx.npc.ID, "depositnpc"), fx.deps)
	if fx.ws.GetPet(9001) == nil || len(drainHandlerTestPackets(fx.player.Session)) != 0 {
		t.Fatal("超過 10 格不應寄放")
	}

	fx.npc.X = fx.player.X + 10
	HandleNpcAction(fx.player.Session, keeperAction(fx.npc.ID, "depositnpc"), fx.deps)
	if fx.ws.GetPet(9001) == nil || fx.player.Inv.FindByObjectID(777) != nil {
		t.Fatal("背包放不下寵物物品時應留下那隻寵物")
	}
	if !keeperSawPacket(drainHandlerTestPackets(fx.player.Session), keeperCloseDialog(fx.npc.ID)) {
		t.Fatal("寄放後應關閉對話視窗")
	}

	fx.player.Inv.Items = nil
	HandleNpcAction(fx.player.Session, keeperAction(fx.npc.ID, "depositnpc"), fx.deps)
	got := fx.player.Inv.FindByObjectID(777)
	saved := fx.pets.rows[501]
	if fx.ws.GetPet(9001) != nil || got == nil || got.Name != "紅水" || saved == nil || saved.HP != 15 || saved.MaxHP != 40 || saved.ObjID != 9001 {
		t.Fatalf("應交回物品、寫回項圈並從世界上移除，item=%+v saved=%+v", got, saved)
	}
	if fx.ws.GetPet(9002) == nil {
		t.Fatal("別人的寵物不應被一起寄放")
	}
}

type memPets struct {
	rows map[int32]*persist.PetRow
}

func (m *memPets) LoadByItemObjID(_ context.Context, itemObjID int32) (*persist.PetRow, error) {
	row := m.rows[itemObjID]
	if row == nil {
		return nil, errors.New("missing")
	}
	return row, nil
}

func (m *memPets) put(row *persist.PetRow) {
	m.rows[row.ItemObjID] = row
}

func (m *memPets) Save(_ context.Context, row *persist.PetRow) error {
	cp := *row
	m.rows[row.ItemObjID] = &cp
	return nil
}

func (m *memPets) Delete(_ context.Context, itemObjID int32) error {
	delete(m.rows, itemObjID)
	return nil
}

type petKeeperFix struct {
	ws     *world.State
	player *world.PlayerInfo
	npc    *world.NpcInfo
	pets   *memPets
	deps   *Deps
}

func newPetKeeper(t *testing.T, classType, cha int16) *petKeeperFix {
	t.Helper()
	ws := world.NewState()
	sess := newRecallSession(t, 1)
	player := &world.PlayerInfo{
		Session: sess, SessionID: sess.ID, CharID: 10, Name: "Adele",
		ClassType: classType, Cha: cha, X: 100, Y: 100, MapID: 4, ShowID: 3,
		Inv: world.NewInventory(),
	}
	ws.AddPlayer(player)
	npc := &world.NpcInfo{ID: 50, NpcID: 70014, Impl: "L1Merchant", X: 100, Y: 100, MapID: 4, ShowID: 3}
	ws.AddNpc(npc)
	pets := &memPets{rows: map[int32]*persist.PetRow{}}
	deps := &Deps{
		World: ws, Log: zap.NewNop(), PetRepo: pets,
		Npcs: data.NewNpcTable(
			&data.NpcTemplate{NpcID: 45046, Name: "狼", GfxID: 1234, HP: 40, AC: 5, STR: 10, DEX: 10, PassiveSpeed: 1},
			&data.NpcTemplate{NpcID: 45313, Name: "虎男", GfxID: 2222, HP: 80},
		),
		PetTypes: data.NewPetTypeTable(
			&data.PetTypeInfo{BaseNpcID: 45046, Name: "狼"},
			&data.PetTypeInfo{BaseNpcID: 45313, Name: "虎男"},
		),
	}
	return &petKeeperFix{ws: ws, player: player, npc: npc, pets: pets, deps: deps}
}

func (fx *petKeeperFix) gold(n int32) {
	if item := fx.player.Inv.FindByItemID(world.AdenaItemID); item != nil {
		item.Count += n
		return
	}
	fx.player.Inv.AddItem(world.AdenaItemID, n, "金幣", 318, 0, true, 1)
}

func (fx *petKeeperFix) collar(objID, itemID, count int32, name string, gfx int32, bless byte, identified bool) *world.InvItem {
	item := fx.player.Inv.AddItemWithID(objID, itemID, count, name, gfx, 10, false, bless)
	item.Identified = identified
	return item
}

func (fx *petKeeperFix) row(itemObjID, objID, npcID int32, name string, level int16, hp, maxHP int32) *persist.PetRow {
	return &persist.PetRow{
		ItemObjID: itemObjID, ObjID: objID, NpcID: npcID, Name: name,
		Level: level, HP: hp, MaxHP: maxHP, MP: 1, MaxMP: 1, Exp: 750,
	}
}

func keeperAction(npcID int32, action string) *packet.Reader {
	w := packet.NewWriterWithOpcode(125)
	w.WriteD(npcID)
	w.WriteS(action)
	return packet.NewReader(w.Bytes())
}

func keeperResult(npcID int32, rows ...[2]int32) *packet.Reader {
	w := packet.NewWriterWithOpcode(161)
	w.WriteD(npcID)
	w.WriteC(12)
	w.WriteH(uint16(len(rows)))
	for _, row := range rows {
		w.WriteD(row[0])
		w.WriteD(row[1])
	}
	return packet.NewReader(w.Bytes())
}

func keeperListPacket(npcID int32, items ...*world.InvItem) []byte {
	w := packet.NewWriterWithOpcode(packet.S_OPCODE_RETRIEVE_LIST)
	w.WriteD(npcID)
	w.WriteH(uint16(len(items)))
	w.WriteC(0x0c)
	for _, item := range items {
		w.WriteD(item.ObjectID)
		w.WriteC(0)
		w.WriteH(uint16(item.InvGfx))
		w.WriteC(item.Bless)
		w.WriteD(item.Count)
		if item.Identified {
			w.WriteC(1)
		} else {
			w.WriteC(0)
		}
		w.WriteS(buildViewName(item, nil))
	}
	w.WriteD(petWithdrawFee)
	return w.Bytes()
}

func keeperCloseDialog(npcID int32) []byte {
	w := packet.NewWriterWithOpcode(packet.S_OPCODE_HYPERTEXT)
	w.WriteD(npcID)
	w.WriteS("")
	w.WriteH(0)
	w.WriteH(0)
	return w.Bytes()
}

func keeperSawPacket(packets [][]byte, want []byte) bool {
	for _, pkt := range packets {
		if bytes.Equal(pkt, want) {
			return true
		}
	}
	return false
}

func keeperSawText(packets [][]byte, text string) bool {
	return keeperSawPacket(packets, buildGlobalChat(9, text))
}

func keeperSawCode(packets [][]byte, msgID uint16) bool {
	for _, pkt := range packets {
		if len(pkt) >= 4 && pkt[0] == packet.S_OPCODE_MESSAGE_CODE && packet.NewReader(pkt).ReadH() == msgID {
			return true
		}
	}
	return false
}

func keeperHasText(packets [][]byte) bool {
	for _, pkt := range packets {
		if len(pkt) > 0 && (pkt[0] == packet.S_OPCODE_MESSAGE || pkt[0] == packet.S_OPCODE_MESSAGE_CODE) {
			return true
		}
	}
	return false
}
