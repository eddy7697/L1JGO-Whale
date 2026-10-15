package world

import (
	"math"
	"testing"
)

func TestInventoryForSavePreservesTradeReservationsWithoutMutatingLiveState(t *testing.T) {
	gold := &InvItem{ObjectID: 501, ItemID: AdenaItemID, Count: 3000, Stackable: true}
	stack := &InvItem{ObjectID: 502, ItemID: 40001, Count: 2, Stackable: true}
	reserved := &InvItem{ObjectID: 503, ItemID: 40001, Count: 3, Stackable: true}
	weapon := &InvItem{ObjectID: 504, ItemID: 1, Count: 1, EnchantLvl: 7}
	p := &PlayerInfo{Inv: &Inventory{Items: []*InvItem{gold, stack}}, TradeGold: 2000, TradeItems: []*InvItem{reserved, weapon}}
	snapshot, err := p.InventoryForSave()
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.GetAdena() != 5000 || snapshot.FindByItemID(40001).Count != 5 || snapshot.FindByObjectID(504).EnchantLvl != 7 {
		t.Fatalf("lost reservations: %+v", snapshot)
	}
	snapshot.FindByItemID(AdenaItemID).Count = 1
	snapshot.FindByObjectID(504).EnchantLvl = 0
	if gold.Count != 3000 || stack.Count != 2 || reserved.Count != 3 || weapon.EnchantLvl != 7 {
		t.Fatal("snapshot modified live assets")
	}
}

func TestInventoryForSaveAllGoldReservedAndOverflow(t *testing.T) {
	p := &PlayerInfo{Inv: NewInventory(), TradeGold: 2000}
	inv, err := p.InventoryForSave()
	if err != nil || inv.GetAdena() != 2000 || inv.Items[0].ObjectID <= 0 || p.Inv.Size() != 0 {
		t.Fatal("all-gold reservation lost", inv, err)
	}
	p.Inv.Items = append(p.Inv.Items, &InvItem{ItemID: AdenaItemID, Count: math.MaxInt32, Stackable: true})
	if _, err := p.InventoryForSave(); err == nil {
		t.Fatal("reservation overflow accepted")
	}
}
