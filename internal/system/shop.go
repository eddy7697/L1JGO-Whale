package system

import (
	"fmt"
	"math"

	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/handler"
	"github.com/l1jgo/server/internal/net"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/persist"
	"github.com/l1jgo/server/internal/world"
)

// ShopSystem 負責 NPC 商店交易業務邏輯（購買/販賣、金幣驗證、背包管理）。
// 實作 handler.ShopManager 介面。
type ShopSystem struct {
	deps *handler.Deps
}

// NewShopSystem 建立商店系統。
func NewShopSystem(deps *handler.Deps) *ShopSystem {
	return &ShopSystem{deps: deps}
}

// BuyFromNpc 處理玩家從 NPC 購買物品：扣金幣（含稅）、給物品、分配稅金到城堡。
// Java 參考: L1Shop.sellItems + L1TaxCalculator + L1ShopBuyOrderList
func (s *ShopSystem) BuyFromNpc(sess *net.Session, r *packet.Reader, count int, player *world.PlayerInfo, shop *data.Shop, npc *world.NpcInfo) {
	if count <= 0 || count > 100 {
		return
	}

	type buyOrder struct {
		orderIdx int32
		qty      int32
	}
	orders := make([]buyOrder, 0, count)
	for i := 0; i < count; i++ {
		idx := r.ReadD()
		qty := r.ReadD()
		if qty <= 0 {
			qty = 1
		}
		orders = append(orders, buyOrder{orderIdx: idx, qty: qty})
	}

	// 計算總花費
	var totalCost int64
	type resolvedItem struct {
		itemID int32
		weight int32
		qty    int32
		stack  bool
	}
	resolved := make([]resolvedItem, 0, len(orders))
	owned, err := player.InventoryForSave()
	if err != nil {
		return
	}
	quantities := make(map[int32]int64)

	for _, o := range orders {
		if int(o.orderIdx) < 0 || int(o.orderIdx) >= len(shop.SellingItems) {
			continue
		}
		si := shop.SellingItems[o.orderIdx]
		itemInfo := s.deps.Items.Get(si.ItemID)
		if itemInfo == nil {
			continue
		}

		packed := int64(o.qty) * int64(si.PackCount)
		if packed <= 0 || packed > math.MaxInt32 || si.SellingPrice < 0 {
			return
		}
		qty := int32(packed)
		price := int64(si.SellingPrice) * int64(o.qty)
		if price > math.MaxInt32-totalCost {
			return
		}
		totalCost += price
		quantities[si.ItemID] += packed
		if quantities[si.ItemID] > math.MaxInt32 {
			return
		}
		if itemInfo.Stackable || si.ItemID == world.AdenaItemID {
			if existing := owned.FindByItemID(si.ItemID); existing != nil && int64(existing.Count)+quantities[si.ItemID] > math.MaxInt32 {
				return
			}
		}

		resolved = append(resolved, resolvedItem{
			itemID: si.ItemID,
			weight: itemInfo.Weight,
			qty:    qty,
			stack:  itemInfo.Stackable || si.ItemID == world.AdenaItemID,
		})
	}

	if len(resolved) == 0 {
		return
	}

	// 計算稅金（Java: L1TaxCalculator）
	var castleID int32
	var taxRate int32
	if s.deps.Castle != nil && npc != nil {
		castleID = s.deps.Castle.GetCastleIDByNpcLocation(npc.X, npc.Y, npc.MapID)
		if castleID > 0 {
			taxRate = s.deps.Castle.GetTaxRate(castleID)
		}
	}

	// 稅金計算（整數除法，匹配 Java）
	if taxRate < 0 || taxRate > 100 {
		return
	}
	// 城堡稅 = totalCost × taxRate / 100
	// 國稅 = 城堡稅 × 10 / 100（即城堡稅的 10%，歸阿頓城堡 #7）
	// 戰爭稅 = totalCost × 15 / 100（固定 15%）
	// 迪亞德稅 = 戰爭稅 × 10 / 100（即戰爭稅的 10%，歸迪亞得城堡 #8）
	castleTax := totalCost * int64(taxRate) / 100
	nationalTax := castleTax * 10 / 100
	warTax := totalCost * 15 / 100
	diadTax := warTax * 10 / 100
	totalTax := castleTax + warTax // 城堡稅含國稅，戰爭稅含迪亞得稅

	// 玩家需支付 = 原價 + 總稅金
	totalPayment := totalCost + totalTax
	if totalPayment < 0 || totalPayment > math.MaxInt32 {
		return
	}

	// 檢查金幣
	currentGold := int64(player.Inv.GetAdena())
	if currentGold < totalPayment {
		handler.SendServerMessage(sess, 189) // "金幣不足"
		return
	}

	// 檢查背包空間
	newSlots := 0
	for _, ri := range resolved {
		if ri.stack {
			existing := player.Inv.FindByItemID(ri.itemID)
			if existing == nil {
				newSlots++
			}
		} else {
			newSlots += int(ri.qty)
		}
	}
	if player.Inv.Size()+newSlots > world.MaxInventorySize {
		handler.SendServerMessage(sess, 263) // "背包已滿"
		return
	}

	// 扣除金幣（含稅）
	var addWeight int64
	for _, ri := range resolved {
		weight := world.AddWeight(ri.weight, ri.qty)
		if weight < 0 {
			handler.SendServerMessage(sess, 82)
			return
		}
		addWeight += weight
	}
	if player.Inv.IsOverWeight(addWeight, world.PlayerMaxWeight(player)) {
		handler.SendServerMessage(sess, 82)
		return
	}
	if s.deps.ItemCreate == nil {
		return
	}

	adenaItem := player.Inv.FindByItemID(world.AdenaItemID)
	// Commit the full purchase before tax can leave through the treasury.
	if totalPayment > 0 && adenaItem != nil {
		owned.RemoveItem(adenaItem.ObjectID, int32(totalPayment))
	}
	for _, ri := range resolved {
		info := s.deps.Items.Get(ri.itemID)
		item := &world.InvItem{ItemID: ri.itemID, Count: ri.qty, Stackable: ri.stack, Bless: byte(info.Bless), Identified: true}
		applyItemTemplate(item, info)
		if ri.stack {
			if !snapshotAdd(owned, item, ri.qty) {
				return
			}
		} else {
			for i := int32(0); i < ri.qty; i++ {
				if !snapshotAdd(owned, item, 1) {
					return
				}
			}
		}
	}
	if !persistInventoryMutation(s.deps, persist.InventorySnapshot{CharID: player.CharID, Inventory: owned, Equipment: &player.Equip}) {
		return
	}
	if adenaItem != nil {
		adenaItem.Count -= int32(totalPayment)
		if adenaItem.Count <= 0 {
			player.Inv.RemoveItem(adenaItem.ObjectID, 0)
			handler.SendRemoveInventoryItem(sess, adenaItem.ObjectID)
		} else {
			handler.SendItemCountUpdate(sess, adenaItem)
		}
	}

	// 分配稅金到各城堡寶庫（Java: L1Shop.payCastleTax/payDiadTax）
	if s.deps.Castle != nil && totalTax > 0 {
		// 城堡稅分配
		netCastleTax := castleTax - nationalTax // 城堡實得 = 城堡稅 - 國稅
		// 特殊：阿頓(7) 和 迪亞得(8) 的國稅併入城堡稅
		if castleID == 7 || castleID == 8 {
			netCastleTax = castleTax
			nationalTax = 0
		}
		if castleID > 0 && netCastleTax > 0 {
			s.deps.Castle.AddPublicMoney(castleID, netCastleTax)
		}
		// 國稅入阿頓（城堡 #7）
		if nationalTax > 0 {
			s.deps.Castle.AddPublicMoney(7, nationalTax)
		}
		// 戰爭稅中的迪亞德部分入迪亞得（城堡 #8）
		if diadTax > 0 {
			s.deps.Castle.AddPublicMoney(8, diadTax)
		}
	}

	// 透過共用 ItemCreate 給予物品。
	for _, ri := range resolved {
		if _, ok := s.deps.ItemCreate.GiveItem(sess, player, ri.itemID, ri.qty); !ok {
			return
		}
	}

	if totalTax > 0 {
		s.deps.Log.Info(fmt.Sprintf("商店購買完成  角色=%s  花費=%d  稅金=%d  城堡=%d", player.Name, totalPayment, totalTax, castleID))
	} else {
		s.deps.Log.Info(fmt.Sprintf("商店購買完成  角色=%s  花費=%d  數量=%d", player.Name, totalCost, len(resolved)))
	}
}

// SellToNpc 處理玩家向 NPC 販賣物品：移除物品、給金幣、發封包。
func (s *ShopSystem) SellToNpc(sess *net.Session, r *packet.Reader, count int, player *world.PlayerInfo, shop *data.Shop) {
	if count <= 0 || count > 100 {
		return
	}

	type sellOrder struct {
		objectID int32
		qty      int32
	}
	orders := make([]sellOrder, 0, count)
	for i := 0; i < count; i++ {
		objID := r.ReadD()
		qty := r.ReadD()
		if qty <= 0 {
			qty = 1
		}
		orders = append(orders, sellOrder{objectID: objID, qty: qty})
	}
	if s.deps.ItemCreate == nil {
		return
	}

	var totalEarned int64
	planned, err := player.InventoryForSave()
	if err != nil {
		return
	}
	remaining := make(map[int32]int32)
	for _, item := range player.Inv.Items {
		remaining[item.ObjectID] = item.Count
	}
	resolved := make([]sellOrder, 0, len(orders))

	for _, o := range orders {
		invItem := player.Inv.FindByObjectID(o.objectID)
		if invItem == nil || invItem.Equipped || invItem.Bless >= 128 {
			continue
		}

		var purchPrice int32
		found := false
		for _, pi := range shop.PurchasingItems {
			if pi.ItemID == invItem.ItemID {
				purchPrice = pi.PurchasingPrice
				found = true
				break
			}
		}
		if !found || purchPrice < 0 {
			continue
		}

		sellQty := o.qty
		if sellQty > remaining[o.objectID] {
			sellQty = remaining[o.objectID]
		}
		if sellQty <= 0 {
			continue
		}
		remaining[o.objectID] -= sellQty

		earned := int64(purchPrice) * int64(sellQty)
		if earned > math.MaxInt32-totalEarned {
			return
		}
		totalEarned += earned
		planned.RemoveItem(o.objectID, sellQty)
		resolved = append(resolved, sellOrder{o.objectID, sellQty})
	}
	if totalEarned > 0 && !inventoryCanReceive(planned, world.AdenaItemID, int32(totalEarned), true) {
		return
	}
	for _, o := range resolved {
		invItem := player.Inv.FindByObjectID(o.objectID)
		if invItem == nil {
			continue
		}

		removed := player.Inv.RemoveItem(invItem.ObjectID, o.qty)
		if removed {
			handler.SendRemoveInventoryItem(sess, invItem.ObjectID)
		} else {
			handler.SendItemCountUpdate(sess, invItem)
		}
	}

	if totalEarned > 0 {
		if _, ok := s.deps.ItemCreate.GiveItem(sess, player, world.AdenaItemID, int32(totalEarned)); !ok {
			return
		}
	}

	s.deps.Log.Info(fmt.Sprintf("商店販賣完成  角色=%s  收入=%d  筆數=%d", player.Name, totalEarned, count))
}
