package system

import (
	"context"
	"math"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/handler"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/persist"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

func TestEconomyPKStackDropConservesItems(t *testing.T) {
	ws, victim, picker, ground := newGroundOwnerTestWorld(t)
	item := victim.Inv.AddItem(1001, 37, "potion", 101, 10, true, 1)
	item.Accessory.AddHP = 7
	sys := NewPvPSystem(ground.deps)
	sys.dropOneItem(victim)
	if victim.Inv.FindByObjectID(item.ObjectID) != nil {
		t.Fatal("PK drop left a copy in the victim inventory")
	}
	drops := ws.GetNearbyGroundItems(victim.X, victim.Y, victim.MapID)
	if len(drops) != 1 || drops[0].Count != 37 || drops[0].Item.Accessory.AddHP != 7 {
		t.Fatalf("lost drop state: %+v", drops)
	}
	ground.PickupItem(picker.Session, picker, drops[0].ID)
	if got := picker.Inv.FindByItemID(1001); got == nil || got.Count != 37 || got.Accessory.AddHP != 7 {
		t.Fatalf("pickup changed stack: %+v", got)
	}
	sys.dropOneItem(victim)
	if len(ws.GetNearbyGroundItems(victim.X, victim.Y, victim.MapID)) != 0 {
		t.Fatal("victim dropped the same stack twice")
	}
}

func TestEconomyDropFailureKeepsInventoryAndHidesGround(t *testing.T) {
	ws, player, _, sys := newGroundOwnerTestWorld(t)
	pool, err := pgxpool.New(context.Background(), "postgres://unused:unused@127.0.0.1:1/unused?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	pool.Close() // deterministic DB failure without connecting to any service
	sys.deps.ItemRepo = persist.NewItemRepo(&persist.DB{Pool: pool})
	item := player.Inv.AddItem(1001, 5, "potion", 0, 0, true, 1)
	sys.DropItem(player.Session, player, item.ObjectID, 3)
	if item.Count != 5 || player.Inv.FindByObjectID(item.ObjectID) == nil {
		t.Fatal("failed drop removed source")
	}
	if len(ws.GetNearbyGroundItems(player.X, player.Y, player.MapID)) != 0 {
		t.Fatal("failed save exposed a duplicate on the ground")
	}
}

func TestEconomyPickupRejectsOverflowIncludingEscrow(t *testing.T) {
	ws, player, _, sys := newGroundOwnerTestWorld(t)
	player.Inv.AddItem(world.AdenaItemID, math.MaxInt32-10, "gold", 0, 0, true, 1)
	player.TradeGold = 10
	drop := &world.GroundItem{ID: 123, ItemID: world.AdenaItemID, Count: 1, X: player.X, Y: player.Y, MapID: player.MapID, ShowID: player.ShowID}
	ws.AddGroundItem(drop)
	sys.PickupItem(player.Session, player, drop.ID)
	if ws.GetGroundItem(drop.ID) == nil || player.Inv.GetAdena() != math.MaxInt32-10 {
		t.Fatal("overflow consumed ground or changed inventory")
	}
}

func TestEconomyTradeOverflowCancelsAndRefunds(t *testing.T) {
	a := newTradeTestPlayer(t, 1, 100, "a")
	b := newTradeTestPlayer(t, 2, 200, "b")
	a.Inv.AddItem(world.AdenaItemID, 10, "gold", 0, 0, true, 1)
	b.Inv.AddItem(world.AdenaItemID, math.MaxInt32, "gold", 0, 0, true, 1)
	sys := newTradeStateSystem(t, a, b)
	openTradeForTest(a, b)
	sys.AddItem(a.Session, a, 0, 10)
	sys.Accept(a.Session, a)
	sys.Accept(b.Session, b)
	if a.Inv.GetAdena() != 10 || b.Inv.GetAdena() != math.MaxInt32 || a.TradePartnerID != 0 {
		t.Fatal("overflow trade was not fully cancelled")
	}
}

func TestEconomyChangingFullGoldOfferPreservesMoney(t *testing.T) {
	a := newTradeTestPlayer(t, 1, 100, "a")
	b := newTradeTestPlayer(t, 2, 200, "b")
	a.Inv.AddItem(world.AdenaItemID, 100, "gold", 0, 0, true, 1)
	sys := newTradeStateSystem(t, a, b)
	openTradeForTest(a, b)
	sys.AddItem(a.Session, a, 0, 100)
	drainPoisonTestPackets(a)
	sys.AddItem(a.Session, a, 0, 50)
	if a.TradeGold != 50 || a.Inv.GetAdena() != 50 {
		t.Fatal("changing an all-gold offer lost its previous reservation")
	}
	visible := false
	for _, msg := range drainPoisonTestPackets(a) {
		if len(msg) >= 5 && msg[0] == packet.S_OPCODE_ADD_ITEM && packet.NewReader(msg).ReadD() == a.Inv.FindByItemID(world.AdenaItemID).ObjectID {
			visible = true
		}
	}
	if !visible {
		t.Fatal("returned gold has no add-item packet for the client")
	}
	sys.Cancel(a)
	if a.Inv.GetAdena() != 100 {
		t.Fatal("cancel did not return the original balance")
	}
}

func TestEconomyPrivateShopSplitHasDistinctPersistedObjectIDs(t *testing.T) {
	a := newTradeTestPlayer(t, 1, 100, "seller")
	b := newTradeTestPlayer(t, 2, 200, "buyer")
	b.Inv.AddItem(world.AdenaItemID, 100, "gold", 0, 0, true, 1)
	item := a.Inv.AddItem(1001, 10, "potion", 101, 10, true, 1)
	from, to, ok := privateShopResult(a, b, item, 4, 4)
	if !ok {
		t.Fatal("valid partial sale rejected")
	}
	source, target := from.FindByItemID(1001), to.FindByItemID(1001)
	if source.Count != 6 || target.Count != 4 || source.ObjectID == target.ObjectID {
		t.Fatalf("split persisted duplicate IDs or wrong quantities: %+v / %+v", source, target)
	}
	if item.Count != 10 || b.Inv.FindByItemID(1001) != nil {
		t.Fatal("preflight mutated live inventories")
	}
}

func TestEconomyPrivateShopRejectsOverflowAndEquippedItems(t *testing.T) {
	for _, equipped := range []bool{false, true} {
		a := newTradeTestPlayer(t, 1, 100, "seller")
		b := newTradeTestPlayer(t, 2, 200, "buyer")
		balance := int32(math.MaxInt32)
		if equipped {
			balance = 100 // exercise the equipment guard independently of overflow
		}
		a.Inv.AddItem(world.AdenaItemID, balance, "gold", 0, 0, true, 1)
		b.Inv.AddItem(world.AdenaItemID, 100, "gold", 0, 0, true, 1)
		item := a.Inv.AddItem(1002, 1, "sword", 0, 0, false, 1)
		item.Equipped = equipped
		a.ShopSellList = []*world.PrivateShopSell{{ItemObjectID: item.ObjectID, SellTotal: 1, SellPrice: 10}}
		b.ShopPartnerCount = 1
		sys := NewPrivateShopSystem(&handler.Deps{Items: testItemTable(t), Log: zap.NewNop()})
		sys.ExecuteBuy(b, a, []handler.ShopBuyOrder{{Order: 0, Count: 1}})
		if a.Inv.FindByObjectID(item.ObjectID) == nil || a.Inv.GetAdena() != balance || b.Inv.GetAdena() != 100 {
			t.Fatal("invalid private sale changed ownership or balances")
		}
	}
}

func TestEconomyNpcShopRejectsQuantityAndPaymentOverflow(t *testing.T) {
	for _, tc := range []struct{ qty, pack, price int32 }{{math.MaxInt32, 2, 0}, {math.MaxInt32, 1, math.MaxInt32}} {
		p := newTradeTestPlayer(t, 1, 100, "buyer")
		p.Inv.AddItem(world.AdenaItemID, 1000, "gold", 0, 0, true, 1)
		creator := &shopItemCreateStub{}
		sys := NewShopSystem(&handler.Deps{Items: testItemTable(t), ItemCreate: creator, Log: zap.NewNop()})
		w := packet.NewWriterWithOpcode(0)
		w.WriteD(0)
		w.WriteD(tc.qty)
		sys.BuyFromNpc(p.Session, packet.NewReader(w.RawBytes()), 1, p, &data.Shop{SellingItems: []*data.ShopItem{{ItemID: 1001, PackCount: tc.pack, SellingPrice: tc.price}}}, nil)
		if p.Inv.GetAdena() != 1000 || creator.calls != 0 {
			t.Fatal("overflow order changed money or granted items")
		}
	}
}

func TestEconomyNpcSaleOverflowDoesNotConsumeGoods(t *testing.T) {
	p := newTradeTestPlayer(t, 1, 100, "seller")
	p.Inv.AddItem(world.AdenaItemID, math.MaxInt32-1, "gold", 0, 0, true, 1)
	item := p.Inv.AddItem(1001, 10, "potion", 0, 0, true, 1)
	creator := &shopItemCreateStub{}
	sys := NewShopSystem(&handler.Deps{Items: testItemTable(t), ItemCreate: creator, Log: zap.NewNop()})
	w := packet.NewWriterWithOpcode(0)
	w.WriteD(item.ObjectID)
	w.WriteD(2)
	sys.SellToNpc(p.Session, packet.NewReader(w.RawBytes()), 1, p, &data.Shop{PurchasingItems: []*data.ShopItem{{ItemID: 1001, PurchasingPrice: 1}}})
	if item.Count != 10 || creator.calls != 0 {
		t.Fatal("sale consumed goods before detecting balance overflow")
	}
}

func TestEconomyCraftRejectsWrappedAndOverlappingMaterials(t *testing.T) {
	for _, overflow := range []bool{true, false} {
		p := newTradeTestPlayer(t, 1, 100, "crafter")
		item := p.Inv.AddItem(1001, 3, "potion", 0, 0, true, 1)
		creator := &shopItemCreateStub{}
		sys := NewCraftSystem(&handler.Deps{Items: testItemTable(t), ItemCreate: creator, Log: zap.NewNop()})
		recipe := &data.CraftRecipe{SuccessRate: 100, AllInOnce: true, Materials: []data.CraftMaterial{{ItemID: 1001, Amount: 2}}, Items: []data.CraftOutput{{ItemID: world.AdenaItemID, Amount: 1}}}
		amount := int32(1)
		if overflow {
			amount = 1 << 30
		} else {
			recipe.Materials = append(recipe.Materials, recipe.Materials[0])
		}
		sys.ExecuteCraft(p.Session, p, nil, recipe, amount)
		if item.Count != 3 || creator.calls != 0 {
			t.Fatal("invalid materials generated free output or consumed inputs")
		}
	}
}
