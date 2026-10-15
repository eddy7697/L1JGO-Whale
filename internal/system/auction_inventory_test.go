package system

import (
	"testing"

	"github.com/l1jgo/server/internal/world"
)

func TestAuctionGoldAfterCarriesOwnedInventoryAndReservation(t *testing.T) {
	p := &world.PlayerInfo{Inv: world.NewInventory(), TradeGold: 5000,
		TradeItems: []*world.InvItem{{ObjectID: 500000777, ItemID: 1, Count: 1, EnchantLvl: 7}}}
	gold := p.Inv.AddItem(world.AdenaItemID, 3000, "gold", 0, 0, true, 0)
	armor := p.Inv.AddItem(20280, 1, "armor", 0, 0, false, 0)
	armor.Equipped = true
	p.Equip.Set(world.SlotRing1, armor)
	snapshot, err := auctionGoldAfter(p, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Count != 4000 || snapshot.ReservedGold != 5000 || snapshot.Inventory.GetAdena() != 8000 {
		t.Fatalf("wrong gold snapshot: %+v", snapshot)
	}
	if snapshot.Inventory.FindByObjectID(500000777) == nil || snapshot.Inventory.FindByObjectID(armor.ObjectID) == nil {
		t.Fatal("snapshot is incomplete")
	}
	gold.Count = 100
	if snapshot.Inventory.GetAdena() != 8000 {
		t.Fatal("snapshot aliases live inventory")
	}
	if snapshot.Equipment.Get(world.SlotRing1).ObjectID != armor.ObjectID {
		t.Fatal("equipment mapping lost")
	}
}
