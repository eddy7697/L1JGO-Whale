package world

import (
	"fmt"
	"math"
)

// InventoryForSave includes items reserved by an unfinished trade. They still
// belong to this player until executeTrade writes the WAL and completes the swap.
// Never mutate the live inventory while constructing a durable snapshot.
func (p *PlayerInfo) InventoryForSave() (*Inventory, error) {
	if p.Inv == nil {
		return nil, fmt.Errorf("missing player inventory")
	}
	inv := NewInventory()
	for _, item := range p.Inv.Items {
		copy := *item
		inv.Items = append(inv.Items, &copy)
	}
	add := func(item *InvItem) error {
		if item.Stackable {
			if existing := inv.FindByItemID(item.ItemID); existing != nil {
				total := int64(existing.Count) + int64(item.Count)
				if total > math.MaxInt32 || total < 0 {
					return fmt.Errorf("reserved inventory count overflow")
				}
				existing.Count = int32(total)
				return nil
			}
		}
		copy := *item
		inv.Items = append(inv.Items, &copy)
		return nil
	}
	for _, item := range p.TradeItems {
		if err := add(item); err != nil {
			return nil, err
		}
	}
	if p.TradeGold > 0 {
		gold := &InvItem{ItemID: AdenaItemID, Count: p.TradeGold, Stackable: true, Identified: true}
		if inv.FindByItemID(AdenaItemID) == nil {
			gold.ObjectID = NextItemObjID()
		}
		if err := add(gold); err != nil {
			return nil, err
		}
	}
	return inv, nil
}
