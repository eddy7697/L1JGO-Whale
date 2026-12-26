package handler

import (
	"testing"

	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/world"
)

func TestGiveToOwnPetRejectsFullOrHeavyBag(t *testing.T) {
	ws, giver, _ := newGivePair(t)
	pet := ownedGivePet(giver)
	ws.AddPet(pet)
	fillPetBag(pet, petBagMaxItems)
	item := giver.Inv.AddItem(91001, 3, "meat", 0, 0, true, 1)
	capture := &capturePetGive{}
	HandleGiveItem(giver.Session, giveItemPacket(pet.ID, item.ObjectID, 2), givePetDeps(ws, capture, nil))
	if capture.count != 0 || item.Count != 3 {
		t.Fatalf("8 格再放新物品應拒絕且不消耗，called=%d left=%d", capture.count, item.Count)
	}
	if !giveHasMessage(drainHandlerTestPackets(giver.Session), 942) {
		t.Fatal("寵物背包放不下應回 942")
	}
}

func TestGiveToOwnPetStacksOntoFullBag(t *testing.T) {
	ws, giver, _ := newGivePair(t)
	pet := ownedGivePet(giver)
	pet.Items = []*world.PetInvItem{{ItemID: 91002, Count: 4}}
	fillPetBag(pet, petBagMaxItems-1)
	ws.AddPet(pet)
	item := giver.Inv.AddItem(91002, 5, "meat", 0, 0, true, 1)
	capture := &capturePetGive{}
	HandleGiveItem(giver.Session, giveItemPacket(pet.ID, item.ObjectID, 2), givePetDeps(ws, capture, nil))
	if capture.count != 2 || item.Count != 5 {
		t.Fatalf("正好 8 格且可堆疊應交給寵物，called=%d left=%d", capture.count, item.Count)
	}
	if giveHasMessage(drainHandlerTestPackets(giver.Session), 942) {
		t.Fatal("可堆進既有物品不應回 942")
	}
}

func TestGiveToOwnPetRejectsNinthSlotEvenWhenStackable(t *testing.T) {
	ws, giver, _ := newGivePair(t)
	pet := ownedGivePet(giver)
	pet.Items = []*world.PetInvItem{{ItemID: 91003, Count: 1}}
	fillPetBag(pet, petBagMaxItems)
	ws.AddPet(pet)
	item := giver.Inv.AddItem(91003, 2, "meat", 0, 0, true, 1)
	capture := &capturePetGive{}
	HandleGiveItem(giver.Session, giveItemPacket(pet.ID, item.ObjectID, 1), givePetDeps(ws, capture, nil))
	if capture.count != 0 || item.Count != 2 {
		t.Fatalf("超過 8 格即使同編號也應拒絕，called=%d left=%d", capture.count, item.Count)
	}
	if !giveHasMessage(drainHandlerTestPackets(giver.Session), 942) {
		t.Fatal("第 9 格應回 942")
	}
}

func TestGiveToOwnPetWeightBoundary(t *testing.T) {
	ws, giver, _ := newGivePair(t)
	pet := ownedGivePet(giver)
	ws.AddPet(pet)
	over := giver.Inv.AddItem(91011, 1, "ore", 0, 1_500_000, false, 1)
	capture := &capturePetGive{}
	HandleGiveItem(giver.Session, giveItemPacket(pet.ID, over.ObjectID, 1), givePetDeps(ws, capture, nil))
	if capture.count != 0 || over.Count != 1 || !giveHasMessage(drainHandlerTestPackets(giver.Session), 942) {
		t.Fatalf("1500+1 應回 942，called=%d", capture.count)
	}

	exact := giver.Inv.AddItem(91012, 1, "ore", 0, 1_499_000, false, 1)
	HandleGiveItem(giver.Session, giveItemPacket(pet.ID, exact.ObjectID, 1), givePetDeps(ws, capture, nil))
	if capture.count != 1 || exact.Count != 1 {
		t.Fatalf("正好 1500 應交給寵物，called=%d left=%d", capture.count, exact.Count)
	}
}

func TestGiveToOwnPetRejectsExistingBagPlusOne(t *testing.T) {
	ws, giver, _ := newGivePair(t)
	pet := ownedGivePet(giver)
	pet.Items = []*world.PetInvItem{{ItemID: 70001, Count: 1}}
	ws.AddPet(pet)
	items := loadPetWeightItems(t)
	light := giver.Inv.AddItem(91021, 1, "feather", 0, 0, true, 1)
	capture := &capturePetGive{}
	HandleGiveItem(giver.Session, giveItemPacket(pet.ID, light.ObjectID, 1), givePetDeps(ws, capture, items))
	if capture.count != 1 {
		t.Fatalf("背包 1499 再加 0 重量應可收，called=%d", capture.count)
	}

	capture.count = 0
	heavy := giver.Inv.AddItem(91022, 1, "stone", 0, 1000, false, 1)
	HandleGiveItem(giver.Session, giveItemPacket(pet.ID, heavy.ObjectID, 1), givePetDeps(ws, capture, items))
	if capture.count != 0 || heavy.Count != 1 || !giveHasMessage(drainHandlerTestPackets(giver.Session), 942) {
		t.Fatalf("1499+1+1 應回 942，called=%d left=%d", capture.count, heavy.Count)
	}
}

func TestGiveToOwnPetRejectsAmountAndWeightOverflow(t *testing.T) {
	ws, giver, _ := newGivePair(t)
	pet := ownedGivePet(giver)
	pet.Items = []*world.PetInvItem{{ItemID: 91031, Count: 2_000_000_000}}
	ws.AddPet(pet)
	stack := giver.Inv.AddItem(91031, 2, "coin", 0, 0, true, 1)
	capture := &capturePetGive{}
	HandleGiveItem(giver.Session, giveItemPacket(pet.ID, stack.ObjectID, 1), givePetDeps(ws, capture, nil))
	if capture.count != 0 || stack.Count != 2 || !giveHasMessage(drainHandlerTestPackets(giver.Session), 942) {
		t.Fatalf("超過 20 億應回 942，called=%d left=%d", capture.count, stack.Count)
	}

	pet.Items[0].Count = 1_999_999_999
	HandleGiveItem(giver.Session, giveItemPacket(pet.ID, stack.ObjectID, 1), givePetDeps(ws, capture, nil))
	if capture.count != 1 || stack.Count != 2 {
		t.Fatalf("正好 20 億應交給寵物，called=%d left=%d", capture.count, stack.Count)
	}

	capture.count = 0
	overflow := giver.Inv.AddItem(91032, 2, "ore", 0, 2_000_000_000, true, 1)
	HandleGiveItem(giver.Session, giveItemPacket(pet.ID, overflow.ObjectID, 2), givePetDeps(ws, capture, nil))
	if capture.count != 0 || overflow.Count != 2 || !giveHasMessage(drainHandlerTestPackets(giver.Session), 942) {
		t.Fatalf("重量 int 溢位應回 942，called=%d left=%d", capture.count, overflow.Count)
	}
}

func TestGiveToPetDistancePrecedesWeight(t *testing.T) {
	ws, giver, _ := newGivePair(t)
	pet := ownedGivePet(giver)
	pet.X = giver.X + 5
	fillPetBag(pet, petBagMaxItems)
	ws.AddPet(pet)
	item := giver.Inv.AddItem(91041, 1, "meat", 0, 0, true, 1)
	capture := &capturePetGive{}
	HandleGiveItem(giver.Session, giveItemPacket(pet.ID, item.ObjectID, 1), givePetDeps(ws, capture, nil))
	pkts := drainHandlerTestPackets(giver.Session)
	if capture.count != 0 || !giveHasMessage(pkts, 142) || giveHasMessage(pkts, 942) {
		t.Fatal("太遠應只回 142，不檢查 942")
	}
}

func TestGiveToOtherPetStaysSilent(t *testing.T) {
	ws, giver, _ := newGivePair(t)
	pet := ownedGivePet(giver)
	pet.OwnerCharID = giver.CharID + 9
	fillPetBag(pet, petBagMaxItems)
	ws.AddPet(pet)
	item := giver.Inv.AddItem(91051, 1, "meat", 0, 0, true, 1)
	capture := &capturePetGive{}
	HandleGiveItem(giver.Session, giveItemPacket(pet.ID, item.ObjectID, 1), givePetDeps(ws, capture, nil))
	pkts := drainHandlerTestPackets(giver.Session)
	if capture.count != 0 || giveHasMessage(pkts, 942) || giveHasMessage(pkts, 142) || item.Count != 1 {
		t.Fatal("不是自己的寵物應靜默忽略")
	}
}

func ownedGivePet(owner *world.PlayerInfo) *world.PetInfo {
	return &world.PetInfo{
		ID: 200000301, OwnerCharID: owner.CharID,
		X: owner.X, Y: owner.Y, MapID: owner.MapID,
	}
}

func fillPetBag(pet *world.PetInfo, extra int) {
	for i := 0; i < extra; i++ {
		pet.Items = append(pet.Items, &world.PetInvItem{ItemID: int32(80000 + i), Count: 1})
	}
}

func givePetDeps(ws *world.State, life PetLifecycleManager, items *data.ItemTable) *Deps {
	return &Deps{World: ws, PetLife: life, Items: items}
}

func loadPetWeightItems(t *testing.T) *data.ItemTable {
	t.Helper()
	dir := t.TempDir()
	weaponPath := writeHandlerTestYAML(t, dir, "weapon_list.yaml", "weapons: []\n")
	armorPath := writeHandlerTestYAML(t, dir, "armor_list.yaml", "armors: []\n")
	etcPath := writeHandlerTestYAML(t, dir, "etcitem_list.yaml", `
items:
  - item_id: 70001
    name: ore
    item_type: other
    use_type: normal
    weight: 1499000
    tradeable: true
`)
	table, err := data.LoadItemTable(weaponPath, armorPath, etcPath)
	if err != nil {
		t.Fatalf("載入測試物品失敗: %v", err)
	}
	return table
}
