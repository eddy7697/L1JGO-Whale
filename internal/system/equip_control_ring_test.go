package system

import (
	"testing"

	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/handler"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

func TestControlRingsNotifyClientLikeEddy(t *testing.T) {
	items := loadControlRingItems(t)
	ws := world.NewState()
	player := addSkillTestPlayer(ws, &world.PlayerInfo{
		SessionID: 1,
		Session:   newSkillTestSession(t, 1),
		CharID:    1001,
		Name:      "ring-player",
		X:         100,
		Y:         100,
		MapID:     4,
		ClassType: 3,
	})
	player.SetQuestStep(79, 255)
	player.SetQuestStep(80, 255)
	equip := NewEquipSystem(&handler.Deps{World: ws, Items: items, Log: zap.NewNop()})

	equip.EquipArmor(player.Session, player, controlRing(5001, 20288), items.Get(20288))
	if !hasAbility(drainSkillTestPackets(player.Session), 1, 1) {
		t.Fatal("裝備傳送控制戒指應送 S_Ability type 1、開啟")
	}

	equip.EquipArmor(player.Session, player, controlRing(5002, 20281), items.Get(20281))
	if !hasAbility(drainSkillTestPackets(player.Session), 2, 1) {
		t.Fatal("裝備變形控制戒指應送 S_Ability type 2、開啟")
	}

	equip.EquipArmor(player.Session, player, controlRing(5003, 20284), items.Get(20284))
	if !hasAbility(drainSkillTestPackets(player.Session), 5, 1) {
		t.Fatal("裝備召喚控制戒指應送 S_Ability type 5、開啟")
	}

	equip.UnequipSlot(player.Session, player, world.SlotRing2)
	packets := drainSkillTestPackets(player.Session)
	if !hasAbility(packets, 2, 0) {
		t.Fatal("卸下變形控制戒指應一律送關閉，即使另一枚仍戴著")
	}
	if hasAbility(packets, 1, 0) || hasAbility(packets, 5, 0) {
		t.Fatal("卸下變形戒指不應關閉傳送或召喚控制")
	}
}

func TestTeleportAndSummonRingsStayOnWhileAnotherCopyRemains(t *testing.T) {
	items := loadControlRingItems(t)
	ws := world.NewState()
	player := addSkillTestPlayer(ws, &world.PlayerInfo{
		SessionID: 1,
		Session:   newSkillTestSession(t, 1),
		CharID:    1001,
		Name:      "ring-player",
		ClassType: 0,
	})
	equip := NewEquipSystem(&handler.Deps{World: ws, Items: items, Log: zap.NewNop()})
	first := controlRing(5101, 20288)
	second := controlRing(5102, 20288)
	player.Inv.Items = append(player.Inv.Items, first, second)
	equip.EquipArmor(player.Session, player, first, items.Get(20288))
	_ = drainSkillTestPackets(player.Session)
	equip.EquipArmor(player.Session, player, second, items.Get(20288))
	_ = drainSkillTestPackets(player.Session)

	equip.UnequipSlot(player.Session, player, world.SlotRing2)
	if !hasAbility(drainSkillTestPackets(player.Session), 1, 1) {
		t.Fatal("卸下一枚傳送控制戒指後，另一枚仍戴著應送開啟")
	}

	equip.UnequipSlot(player.Session, player, world.SlotRing1)
	if !hasAbility(drainSkillTestPackets(player.Session), 1, 0) {
		t.Fatal("卸下最後一枚傳送控制戒指應送關閉")
	}
}

func TestSummonRingSecondCopyKeepsAbility(t *testing.T) {
	items := loadControlRingItems(t)
	ws := world.NewState()
	player := addSkillTestPlayer(ws, &world.PlayerInfo{
		SessionID: 1,
		Session:   newSkillTestSession(t, 1),
		CharID:    1001,
		Name:      "ring-player",
		ClassType: 3,
	})
	equip := NewEquipSystem(&handler.Deps{World: ws, Items: items, Log: zap.NewNop()})
	first := controlRing(5201, 20284)
	second := controlRing(5202, 20284)
	player.Inv.Items = append(player.Inv.Items, first, second)
	equip.EquipArmor(player.Session, player, first, items.Get(20284))
	_ = drainSkillTestPackets(player.Session)
	equip.EquipArmor(player.Session, player, second, items.Get(20284))
	_ = drainSkillTestPackets(player.Session)

	equip.UnequipSlot(player.Session, player, world.SlotRing1)
	if !hasAbility(drainSkillTestPackets(player.Session), 5, 1) {
		t.Fatal("卸下一枚召喚控制戒指後，另一枚仍戴著應送開啟")
	}
}

func TestLoginSendsAbilityForEquippedControlRings(t *testing.T) {
	player := &world.PlayerInfo{
		Session:   newSkillTestSession(t, 1),
		CharID:    1001,
		Name:      "ring-player",
		ClassType: 0,
	}
	player.Equip.Set(world.SlotRing1, &world.InvItem{ObjectID: 5301, ItemID: 20288, Equipped: true})
	player.Equip.Set(world.SlotRing2, &world.InvItem{ObjectID: 5302, ItemID: 20284, Equipped: true})
	equip := NewEquipSystem(&handler.Deps{Log: zap.NewNop()})

	equip.SendEquipList(player.Session, player)

	packets := drainSkillTestPackets(player.Session)
	if !hasAbility(packets, 1, 1) || !hasAbility(packets, 5, 1) {
		t.Fatal("登入時已裝備的傳送與召喚控制戒指應送開啟")
	}
}

func TestBlessedTeleportRingDoesNotSendAbility(t *testing.T) {
	items := loadControlRingItems(t)
	ws := world.NewState()
	player := addSkillTestPlayer(ws, &world.PlayerInfo{
		SessionID: 1,
		Session:   newSkillTestSession(t, 1),
		CharID:    1001,
		Name:      "ring-player",
		ClassType: 0,
	})
	equip := NewEquipSystem(&handler.Deps{World: ws, Items: items, Log: zap.NewNop()})

	equip.EquipArmor(player.Session, player, controlRing(5401, 120288), items.Get(120288))
	if hasOpcodePacket(drainSkillTestPackets(player.Session), packet.S_OPCODE_ABILITY) {
		t.Fatal("Eddy 不對祝福傳送戒指 120288 送 S_Ability")
	}
	equip.UnequipSlot(player.Session, player, world.SlotRing1)
	if hasOpcodePacket(drainSkillTestPackets(player.Session), packet.S_OPCODE_ABILITY) {
		t.Fatal("卸下祝福傳送戒指不應送 S_Ability")
	}
}

func TestOrdinaryRingDoesNotSendAbility(t *testing.T) {
	items := loadControlRingItems(t)
	info := items.Get(20282)
	if info == nil || info.Type != "ring" {
		t.Fatal("正式物品表缺少修練者銀戒指 20282")
	}
	ws := world.NewState()
	player := addSkillTestPlayer(ws, &world.PlayerInfo{
		SessionID: 1,
		Session:   newSkillTestSession(t, 1),
		CharID:    1001,
		Name:      "ring-player",
		ClassType: 0,
	})
	equip := NewEquipSystem(&handler.Deps{World: ws, Items: items, Log: zap.NewNop()})

	equip.EquipArmor(player.Session, player, controlRing(5501, 20282), info)
	if hasOpcodePacket(drainSkillTestPackets(player.Session), packet.S_OPCODE_ABILITY) {
		t.Fatal("一般戒指不應送 S_Ability")
	}
}

func loadControlRingItems(t *testing.T) *data.ItemTable {
	t.Helper()
	items, err := data.LoadItemTable("../../data/yaml/weapon_list.yaml", "../../data/yaml/armor_list.yaml", "../../data/yaml/etcitem_list.yaml")
	if err != nil {
		t.Fatalf("載入物品 YAML 失敗: %v", err)
	}
	for _, id := range []int32{20281, 20284, 20288, 120288} {
		if items.Get(id) == nil {
			t.Fatalf("正式物品表缺少 %d", id)
		}
	}
	return items
}

func controlRing(objectID, itemID int32) *world.InvItem {
	return &world.InvItem{ObjectID: objectID, ItemID: itemID, Bless: 1}
}

func hasAbility(packets [][]byte, ability, flag byte) bool {
	for _, pkt := range packets {
		if len(pkt) >= 3 && pkt[0] == packet.S_OPCODE_ABILITY && pkt[1] == ability && pkt[2] == flag {
			return true
		}
	}
	return false
}
