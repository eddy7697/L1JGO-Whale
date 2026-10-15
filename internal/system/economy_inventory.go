package system

import (
	"context"
	"math"
	"time"

	"github.com/l1jgo/server/internal/handler"
	"github.com/l1jgo/server/internal/persist"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

// Include escrow when checking limits: a cancelled trade must still fit.
func canReceiveItem(p *world.PlayerInfo, itemID, count int32, stackable bool) bool {
	if count <= 0 {
		return false
	}
	owned, err := p.InventoryForSave()
	if err != nil {
		return false
	}
	return inventoryCanReceive(owned, itemID, count, stackable)
}

func inventoryCanReceive(inv *world.Inventory, itemID, count int32, stackable bool) bool {
	if count <= 0 {
		return false
	}
	if stackable {
		if item := inv.FindByItemID(itemID); item != nil {
			return item.Count >= 0 && int64(item.Count)+int64(count) <= math.MaxInt32
		}
	}
	return inv.Size() < world.MaxInventorySize
}

func persistInventoryMutation(deps *handler.Deps, snapshots ...persist.InventorySnapshot) bool {
	if deps.ItemRepo == nil {
		return true
	} // isolated systems without persistence
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := deps.ItemRepo.SaveInventoryMutation(ctx, snapshots...); err != nil {
		deps.Log.Error("經濟操作背包存檔失敗，操作取消", zap.Error(err))
		return false
	}
	return true
}

// Persist the removal before another player can acquire a dropped item. Ground
// items remain ephemeral across restart, but cannot coexist with a stale DB copy.
func persistGroundRemoval(deps *handler.Deps, p *world.PlayerInfo, objectID, count int32) bool {
	if count <= 0 {
		return false
	}
	inv, err := p.InventoryForSave()
	if err != nil {
		return false
	}
	item := inv.FindByObjectID(objectID)
	if item == nil || count > item.Count {
		return false
	}
	inv.RemoveItem(objectID, count)
	return persistInventoryMutation(deps, persist.InventorySnapshot{CharID: p.CharID, Inventory: inv, Equipment: &p.Equip})
}

func snapshotAdd(inv *world.Inventory, item *world.InvItem, count int32) bool {
	if !inventoryCanReceive(inv, item.ItemID, count, item.Stackable) {
		return false
	}
	if item.Stackable {
		if existing := inv.FindByItemID(item.ItemID); existing != nil {
			existing.Count += count
			return true
		}
	}
	copy := *item
	copy.Count, copy.Equipped = count, false
	// Stack transfers create a new stack at the destination. In a partial
	// sale the source keeps its ID, so the durable destination must get its
	// own ID even before the next autosave of the live transfer.
	if copy.Stackable || copy.ObjectID == 0 {
		copy.ObjectID = world.NextItemObjID()
	}
	inv.Items = append(inv.Items, &copy)
	return true
}

func tradeResultInventory(receiver, sender *world.PlayerInfo) (*world.Inventory, bool) {
	copy := *receiver
	copy.TradeItems, copy.TradeGold = nil, 0
	inv, err := copy.InventoryForSave()
	if err != nil || receiver == sender {
		return nil, false
	}
	for _, item := range sender.TradeItems {
		if !snapshotAdd(inv, item, item.Count) {
			return nil, false
		}
	}
	if sender.TradeGold > 0 && !snapshotAdd(inv, &world.InvItem{ItemID: world.AdenaItemID, Stackable: true}, sender.TradeGold) {
		return nil, false
	}
	if inv.IsOverWeight(0, world.PlayerMaxWeight(receiver)) {
		return nil, false
	}
	return inv, true
}

// Preflight a private-shop exchange on complete owned inventories, including
// escrow. Both snapshots are committed before either live side is changed.
func privateShopResult(seller, buyer *world.PlayerInfo, item *world.InvItem, count, price int32) (*world.Inventory, *world.Inventory, bool) {
	if seller == buyer || count <= 0 || price <= 0 || item.Equipped || item.Bless >= 128 || item.Count < count {
		return nil, nil, false
	}
	from, err1 := seller.InventoryForSave()
	to, err2 := buyer.InventoryForSave()
	if err1 != nil || err2 != nil || buyer.Inv.GetAdena() < price {
		return nil, nil, false
	}
	from.RemoveItem(item.ObjectID, count)
	gold := to.FindByItemID(world.AdenaItemID)
	if gold == nil {
		return nil, nil, false
	}
	to.RemoveItem(gold.ObjectID, price)
	if !snapshotAdd(to, item, count) || !snapshotAdd(from, &world.InvItem{ItemID: world.AdenaItemID, Stackable: true}, price) {
		return nil, nil, false
	}
	if to.IsOverWeight(0, world.PlayerMaxWeight(buyer)) {
		return nil, nil, false
	}
	return from, to, true
}
