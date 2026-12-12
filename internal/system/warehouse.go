package system

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/handler"
	"github.com/l1jgo/server/internal/net"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/persist"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

// WarehouseSystem 負責倉庫業務邏輯（存入/領出、DB 操作、血盟鎖定）。
// 實作 handler.WarehouseManager 介面。
type WarehouseSystem struct {
	deps *handler.Deps
}

// NewWarehouseSystem 建立倉庫系統。
func NewWarehouseSystem(deps *handler.Deps) *WarehouseSystem {
	return &WarehouseSystem{deps: deps}
}

// OpenWarehouse 從 DB 載入倉庫物品並發送列表封包。
// 由 NPC 動作 "retrieve"、"retrieve-elven"、"retrieve-char" 呼叫。
func (s *WarehouseSystem) OpenWarehouse(sess *net.Session, player *world.PlayerInfo, npcObjID int32, whType int16) {
	if err := s.loadWarehouseCache(sess, player, whType); err != nil {
		s.deps.Log.Error("倉庫載入失敗", zap.Error(err))
		return
	}

	handler.SendWarehouseList(sess, npcObjID, whType, player.WarehouseItems, int32(s.deps.Config.Gameplay.WarehousePersonalFee))

	s.deps.Log.Debug("warehouse opened",
		zap.String("player", player.Name),
		zap.Int16("type", whType),
		zap.Int("items", len(player.WarehouseItems)),
	)
}

// OpenWarehouseDeposit 開啟倉庫存入介面。
// 3.80C 客戶端倉庫視窗內建提取/存入 tab，伺服器發送相同的 S_RetrieveList。
func (s *WarehouseSystem) OpenWarehouseDeposit(sess *net.Session, player *world.PlayerInfo, npcObjID int32, whType int16) {
	s.OpenWarehouse(sess, player, npcObjID, whType)
}

// OpenClanWarehouse 開啟血盟倉庫，含權限驗證與單人使用鎖定。
// Java: S_RetrievePledgeList 建構函數中執行鎖定。
func (s *WarehouseSystem) OpenClanWarehouse(sess *net.Session, player *world.PlayerInfo, npcObjID int32) {
	if player.ClanID == 0 {
		handler.SendServerMessage(sess, 208) // 必須加入血盟
		return
	}
	// Java: 禁止 rank=7（一般成員）和 rank=2（聯盟一般）
	if player.ClanRank == world.ClanRankPublic || player.ClanRank == world.ClanRankLeaguePublic {
		handler.SendServerMessage(sess, 728) // 等級不符
		return
	}

	clan := s.deps.World.Clans.GetClan(player.ClanID)
	if clan == nil {
		handler.SendServerMessage(sess, 208)
		return
	}

	// 單人使用鎖定（Java: S_RetrievePledgeList 行 20-28）
	if clan.WarehouseUsingCharID != 0 && clan.WarehouseUsingCharID != player.CharID {
		handler.SendServerMessage(sess, 209) // 血盟倉庫正被他人使用
		return
	}

	if err := s.loadWarehouseCache(sess, player, handler.WhTypeClan); err != nil {
		s.deps.Log.Error("血盟倉庫載入失敗", zap.Error(err))
		return
	}

	// 標記此玩家正在使用
	clan.WarehouseUsingCharID = player.CharID

	handler.SendWarehouseList(sess, npcObjID, handler.WhTypeClan, player.WarehouseItems, int32(s.deps.Config.Gameplay.WarehousePersonalFee))

	s.deps.Log.Debug("clan warehouse opened",
		zap.String("player", player.Name),
		zap.Int32("clan_id", player.ClanID),
		zap.Int("items", len(player.WarehouseItems)),
	)
}

// HandleWarehouseOp 處理倉庫存入/領出操作。
// 由 handler.HandleWarehouseResult 在封包解析後呼叫。
func (s *WarehouseSystem) HandleWarehouseOp(sess *net.Session, r *packet.Reader, resultType byte, count int, player *world.PlayerInfo) {
	whType, isDeposit, ok := handler.ResultTypeToWhType(resultType)
	if !ok {
		return
	}

	// Java: 血盟倉庫 Cancel/ESC 時 count=0，必須立即解除單人鎖定。
	if count == 0 && whType == handler.WhTypeClan {
		s.releaseClanWarehouseLock(player)
		return
	}

	// 3.80C 客戶端的 "storage" 對話框「存放物品」按鈕會直接開啟存入介面，
	// 不經過 NPC 動作（不送 "retrieve"），因此 WarehouseItems 可能尚未載入。
	if player.WarehouseItems == nil {
		if !isDeposit {
			return
		}
		if err := s.loadWarehouseCache(sess, player, whType); err != nil {
			s.deps.Log.Error("倉庫自動載入失敗", zap.Error(err))
			return
		}
	}
	if player.WarehouseType != whType {
		if !isDeposit {
			s.deps.Log.Debug("warehouse type mismatch",
				zap.Int16("expected", player.WarehouseType),
				zap.Int16("got", whType),
			)
			return
		}
		if err := s.loadWarehouseCache(sess, player, whType); err != nil {
			s.deps.Log.Error("倉庫重新載入失敗", zap.Error(err))
			return
		}
	}

	// 血盟倉庫為多人共用，但快取是每位玩家各自一份；操作前以 DB 現況重載
	// （保留 TempObjID），避免依據其他成員已變動的舊快取計算。
	if whType == handler.WhTypeClan {
		if err := s.reloadWarehouseCachePreservingIDs(sess, player, whType); err != nil {
			s.deps.Log.Error("血盟倉庫重載失敗", zap.Error(err))
			s.releaseClanWarehouseLock(player)
			return
		}
	}

	if isDeposit {
		s.handleWarehouseDeposit(sess, r, count, player, whType)
	} else {
		s.handleWarehouseWithdraw(sess, r, count, player, whType)
	}

	// 血盟倉庫操作完成後解除鎖定（Java: clan.setWarehouseUsingChar(0)）
	if whType == handler.WhTypeClan {
		s.releaseClanWarehouseLock(player)
	}
}

// SendClanWarehouseHistory 發送血盟倉庫歷史記錄。
// Java: S_PledgeWarehouseHistory — opcode=S_OPCODE_EVENT(250), subtype=117
func (s *WarehouseSystem) SendClanWarehouseHistory(sess *net.Session, clanID int32) {
	ctx := context.Background()
	entries, err := s.deps.WarehouseRepo.LoadClanWarehouseHistory(ctx, clanID)
	if err != nil {
		s.deps.Log.Error("血盟倉庫歷史載入失敗", zap.Error(err))
		return
	}

	w := packet.NewWriterWithOpcode(packet.S_OPCODE_EVENT)
	w.WriteC(117) // S_PacketBox.HTML_CLAN_WARHOUSE_RECORD
	w.WriteD(int32(len(entries)))
	for _, e := range entries {
		w.WriteS(e.CharName)
		w.WriteC(byte(e.Type)) // 0=存入, 1=領出
		w.WriteS(e.ItemName)
		w.WriteD(e.ItemCount)
		w.WriteD(e.MinutesAgo) // 距今幾分鐘
	}
	sess.Send(w.Bytes())
}

// ========================================================================
//  內部函式
// ========================================================================

// loadWarehouseCache 從 DB 載入倉庫物品並填充玩家快取。
func (s *WarehouseSystem) loadWarehouseCache(sess *net.Session, player *world.PlayerInfo, whType int16) error {
	ctx := context.Background()

	var items []persist.WarehouseItem
	var err error
	switch whType {
	case handler.WhTypeCharacter:
		items, err = s.deps.WarehouseRepo.LoadByCharName(ctx, player.Name, whType)
	case handler.WhTypeClan:
		items, err = s.deps.WarehouseRepo.Load(ctx, player.ClanName, whType)
	default: // Personal, Elf
		items, err = s.deps.WarehouseRepo.Load(ctx, sess.AccountName, whType)
	}
	if err != nil {
		return err
	}

	player.WarehouseItems = make([]*world.WarehouseCache, 0, len(items))
	player.WarehouseType = whType

	for _, it := range items {
		player.WarehouseItems = append(player.WarehouseItems, warehouseCacheFromPersistItem(it, s.deps.Items.Get(it.ItemID)))
	}
	return nil
}

// remaining 是扣除同一封包先前指令後、此物品在背包中的剩餘數量；
// 部分存入時倉庫列使用新的 item_obj_id，整件存入才沿用背包 objID。
func warehouseItemFromInvItem(accountName, charName string, whType int16, invItem *world.InvItem, qty int32, remaining int32) persist.WarehouseItem {
	itemObjID := invItem.ObjectID
	if qty < remaining {
		itemObjID = world.NextItemObjID()
	}

	return persist.WarehouseItem{
		AccountName:      accountName,
		CharName:         charName,
		WhType:           whType,
		ItemObjID:        itemObjID,
		ItemID:           invItem.ItemID,
		Count:            qty,
		EnchantLvl:       int16(invItem.EnchantLvl),
		Bless:            int16(invItem.Bless),
		Identified:       invItem.Identified,
		ChargeCount:      invItem.ChargeCount,
		Durability:       int16(invItem.Durability),
		AttrEnchantKind:  int16(invItem.AttrEnchantKind),
		AttrEnchantLevel: int16(invItem.AttrEnchantLevel),
		Accessory:        invItem.Accessory,
		InnKeyID:         invItem.InnKeyID,
		InnNpcID:         invItem.InnNpcID,
		InnHall:          invItem.InnHall,
		InnDueTime:       invItem.InnDueTime,
		LastUsedAt:       invItem.LastUsedAt,
	}
}

func warehouseCacheFromPersistItem(it persist.WarehouseItem, itemInfo *data.ItemInfo) *world.WarehouseCache {
	name := fmt.Sprintf("item#%d", it.ItemID)
	invGfx := int32(0)
	weight := int32(0)
	stackable := false
	var useType byte
	if itemInfo != nil {
		name = itemInfo.Name
		invGfx = itemInfo.InvGfx
		weight = itemInfo.Weight
		stackable = itemInfo.Stackable || it.ItemID == world.AdenaItemID
		useType = itemInfo.UseTypeID
	}

	tempObjID := it.ItemObjID
	if tempObjID == 0 {
		tempObjID = world.NextItemObjID()
	}

	return &world.WarehouseCache{
		TempObjID:        tempObjID,
		DbID:             it.ID,
		ItemID:           it.ItemID,
		Count:            it.Count,
		EnchantLvl:       it.EnchantLvl,
		Bless:            it.Bless,
		Stackable:        stackable,
		Identified:       it.Identified,
		UseType:          useType,
		ChargeCount:      it.ChargeCount,
		Durability:       int8(it.Durability),
		AttrEnchantKind:  int8(it.AttrEnchantKind),
		AttrEnchantLevel: int8(it.AttrEnchantLevel),
		Accessory:        it.Accessory,
		InnKeyID:         it.InnKeyID,
		InnNpcID:         it.InnNpcID,
		InnHall:          it.InnHall,
		InnDueTime:       it.InnDueTime,
		LastUsedAt:       it.LastUsedAt,
		Name:             name,
		InvGfx:           invGfx,
		Weight:           weight,
	}
}

func copyWarehouseCacheState(dst *world.InvItem, wc *world.WarehouseCache) {
	if dst == nil || wc == nil {
		return
	}
	dst.EnchantLvl = int8(wc.EnchantLvl)
	dst.Bless = byte(wc.Bless)
	dst.Identified = wc.Identified
	dst.UseType = wc.UseType
	dst.ChargeCount = wc.ChargeCount
	dst.Durability = wc.Durability
	dst.AttrEnchantKind = wc.AttrEnchantKind
	dst.AttrEnchantLevel = wc.AttrEnchantLevel
	dst.Accessory = wc.Accessory
	dst.InnKeyID = wc.InnKeyID
	dst.InnNpcID = wc.InnNpcID
	dst.InnHall = wc.InnHall
	dst.InnDueTime = wc.InnDueTime
	dst.LastUsedAt = wc.LastUsedAt
}

// handleWarehouseDeposit 將物品從玩家背包移至倉庫。
//
// 先在背包快照（含交易中暫扣的 TradeItems/TradeGold）上計算結果，連同倉庫列
// 在同一 DB 交易提交，成功後才套用到記憶體。Java C_Result 在存入後呼叫
// pc.saveInventory() 防止複製；否則異常中斷時 DB 背包仍保有已存入的物品。
func (s *WarehouseSystem) handleWarehouseDeposit(sess *net.Session, r *packet.Reader, count int, player *world.PlayerInfo, whType int16) {
	if count <= 0 || count > 100 {
		return
	}

	type depositOrder struct {
		objectID int32
		qty      int32
	}
	orders := make([]depositOrder, 0, count)
	for i := 0; i < count; i++ {
		objID := r.ReadD()
		qty := r.ReadD()
		if qty <= 0 {
			qty = 1
		}
		orders = append(orders, depositOrder{objectID: objID, qty: qty})
	}

	snapshot, err := player.InventoryForSave()
	if err != nil {
		s.deps.Log.Error("倉庫存入快照失敗", zap.Error(err))
		return
	}

	// 決定 DB 存入的 account_name 鍵
	dbAccountName := sess.AccountName
	if whType == handler.WhTypeClan {
		dbAccountName = player.ClanName
	}

	type plannedDeposit struct {
		objectID int32
		qty      int32
		stack    *world.WarehouseCache // 併入既有堆疊；nil 表示新列
		newItem  persist.WarehouseItem
		itemInfo *data.ItemInfo
		itemName string
	}
	var plan []plannedDeposit
	var req persist.WarehouseTransfer
	pendingStack := map[int32]int64{}  // DbID → 本封包累計存入量（同列重複指令合併檢查）
	liveRemaining := map[int32]int32{} // 背包 objID → 扣除本封包先前指令後的剩餘量

	for _, o := range orders {
		invItem := player.Inv.FindByObjectID(o.objectID)
		if invItem == nil || invItem.Equipped {
			continue
		}
		remaining, seen := liveRemaining[o.objectID]
		if !seen {
			remaining = invItem.Count
		}
		if remaining <= 0 {
			continue
		}
		qty := o.qty
		if qty > remaining {
			qty = remaining
		}

		// 血盟倉庫：封印物品（bless >= 128）不可存入
		if whType == handler.WhTypeClan && invItem.Bless >= 128 {
			continue
		}

		itemInfo := s.deps.Items.Get(invItem.ItemID)
		stackable := false
		itemName := invItem.Name
		if itemInfo != nil {
			stackable = itemInfo.Stackable || invItem.ItemID == world.AdenaItemID
			itemName = itemInfo.Name
		}

		entry := plannedDeposit{objectID: o.objectID, qty: qty, itemInfo: itemInfo, itemName: itemName}
		if stackable {
			for _, wc := range player.WarehouseItems {
				if wc.ItemID == invItem.ItemID {
					entry.stack = wc
					break
				}
			}
		}
		if entry.stack != nil {
			total := int64(entry.stack.Count) + pendingStack[entry.stack.DbID] + int64(qty)
			if total > math.MaxInt32 {
				s.deps.Log.Warn("倉庫堆疊超過上限，略過", zap.String("player", player.Name), zap.Int32("item_id", invItem.ItemID))
				continue
			}
			pendingStack[entry.stack.DbID] += int64(qty)
		} else {
			entry.newItem = warehouseItemFromInvItem(dbAccountName, player.Name, whType, invItem, qty, remaining)
			req.Deposits = append(req.Deposits, entry.newItem)
		}

		if !snapshot.RemoveItem(o.objectID, qty) && snapshot.FindByObjectID(o.objectID) == nil {
			// 快照與記憶體不一致（不應發生）；放棄整筆操作
			s.deps.Log.Error("倉庫存入快照缺少物品", zap.Int32("obj_id", o.objectID))
			return
		}
		liveRemaining[o.objectID] = remaining - qty
		plan = append(plan, entry)
	}
	if len(plan) == 0 {
		return
	}
	for dbID, add := range pendingStack {
		req.StackAdds = append(req.StackAdds, persist.WarehouseStackChange{ID: dbID, Count: int32(add)})
	}
	req.CharID = player.CharID
	req.Inventory = snapshot
	req.Equipment = &player.Equip

	ctx := context.Background()
	result, err := s.deps.WarehouseRepo.ApplyTransfer(ctx, req)
	if err != nil {
		s.deps.Log.Error("倉庫存入失敗", zap.String("player", player.Name), zap.Error(err))
		if errors.Is(err, persist.ErrWarehouseCountMismatch) {
			s.refreshWarehouseCache(sess, player, whType)
		}
		return
	}

	// DB 已提交，套用到記憶體
	depositIdx := 0
	for _, entry := range plan {
		invItem := player.Inv.FindByObjectID(entry.objectID)
		removed := player.Inv.RemoveItem(entry.objectID, entry.qty)
		if removed {
			handler.SendRemoveInventoryItem(sess, entry.objectID)
		} else if invItem != nil {
			handler.SendItemCountUpdate(sess, invItem)
		}

		if entry.stack != nil {
			entry.stack.Count += entry.qty
		} else {
			whItem := entry.newItem
			whItem.ID = result.DepositIDs[depositIdx]
			depositIdx++
			wc := warehouseCacheFromPersistItem(whItem, entry.itemInfo)
			wc.Name = entry.itemName
			if entry.itemInfo == nil && invItem != nil {
				wc.InvGfx = invItem.InvGfx
				wc.Weight = invItem.Weight
			}
			player.WarehouseItems = append(player.WarehouseItems, wc)
		}

		if whType == handler.WhTypeClan {
			_ = s.deps.WarehouseRepo.InsertClanWarehouseHistory(
				ctx, player.ClanID, player.Name, 0, entry.itemName, entry.qty)
		}
	}

	handler.SendWeightUpdate(sess, player)

	s.deps.Log.Debug("warehouse deposit",
		zap.String("player", player.Name),
		zap.Int16("wh_type", whType),
		zap.Int("items", len(plan)),
	)
}

// handleWarehouseWithdraw 將物品從倉庫移至玩家背包。
//
// 倉庫列扣減以 DB 現存數量為準（count >= 領出量），血盟成員各自的快取過期時
// 整筆交易回滾並重載快取，不會從負數餘額生出物品。
func (s *WarehouseSystem) handleWarehouseWithdraw(sess *net.Session, r *packet.Reader, count int, player *world.PlayerInfo, whType int16) {
	if count <= 0 || count > 100 {
		return
	}

	type withdrawOrder struct {
		objectID int32
		qty      int32
	}
	orders := make([]withdrawOrder, 0, count)
	for i := 0; i < count; i++ {
		objID := r.ReadD()
		qty := r.ReadD()
		if qty <= 0 {
			qty = 1
		}
		orders = append(orders, withdrawOrder{objectID: objID, qty: qty})
	}

	if len(orders) == 0 {
		return
	}

	// 領出費用驗證
	const mithrilItemID = 40494
	elfFee := int32(s.deps.Config.Gameplay.WarehouseElfFee)
	personalFee := int32(s.deps.Config.Gameplay.WarehousePersonalFee)
	if whType == handler.WhTypeElf {
		mithril := player.Inv.FindByItemID(mithrilItemID)
		if mithril == nil || mithril.Count < elfFee {
			handler.SendServerMessage(sess, 189)
			return
		}
	} else {
		if player.Inv.GetAdena() < personalFee {
			handler.SendServerMessage(sess, 189)
			return
		}
	}

	snapshot, err := player.InventoryForSave()
	if err != nil {
		s.deps.Log.Error("倉庫領出快照失敗", zap.Error(err))
		return
	}

	type plannedWithdraw struct {
		wc    *world.WarehouseCache
		qty   int32
		objID int32 // 背包中承接的 objID（既有堆疊或新物品）
	}
	var plan []plannedWithdraw
	pending := map[int32]int32{} // DbID → 本封包累計領出量
	newSlots := 0

	for _, o := range orders {
		var wc *world.WarehouseCache
		for _, w := range player.WarehouseItems {
			if w.TempObjID == o.objectID {
				wc = w
				break
			}
		}
		if wc == nil {
			continue
		}

		available := wc.Count - pending[wc.DbID]
		if available <= 0 {
			continue
		}
		qty := o.qty
		if qty > available || !wc.Stackable {
			// 非堆疊物整列領出，避免同一 item_obj_id 進背包兩次
			qty = available
		}

		existing := player.Inv.FindByItemID(wc.ItemID)
		mergeTarget := wc.Stackable && existing != nil
		if !mergeTarget {
			if len(player.Inv.Items)+newSlots >= world.MaxInventorySize {
				handler.SendServerMessage(sess, 263)
				break
			}
		}
		if wc.Stackable {
			// 所有堆疊（含金幣）皆以 int32 上限檢查；快照含交易暫扣，較記憶體保守
			var current int64
			if snapExisting := snapshot.FindByItemID(wc.ItemID); snapExisting != nil {
				current = int64(snapExisting.Count)
			}
			if current+int64(qty) > math.MaxInt32 {
				s.deps.Log.Warn("背包堆疊超過上限，略過領出", zap.String("player", player.Name), zap.Int32("item_id", wc.ItemID))
				continue
			}
		}

		objID := wc.TempObjID
		switch {
		case mergeTarget:
			objID = existing.ObjectID
		case wc.Stackable:
			// 堆疊列可能部分領出後仍留在倉庫，不可重用其 item_obj_id
			objID = world.NextItemObjID()
		}
		if !mergeTarget {
			newSlots++
		}

		item := snapshot.AddItemWithID(objID, wc.ItemID, qty, wc.Name, wc.InvGfx, wc.Weight, wc.Stackable, byte(wc.Bless))
		if item.ObjectID == objID && item.Count == qty {
			copyWarehouseCacheState(item, wc)
		}
		pending[wc.DbID] += qty
		plan = append(plan, plannedWithdraw{wc: wc, qty: qty, objID: objID})
	}
	if len(plan) == 0 {
		return
	}

	// 每次操作扣一次費用（非每物品），先反映在快照
	if whType == handler.WhTypeElf {
		if mithril := snapshot.FindByItemID(mithrilItemID); mithril != nil {
			snapshot.RemoveItem(mithril.ObjectID, elfFee)
		}
	} else if personalFee > 0 {
		if adena := snapshot.FindByItemID(world.AdenaItemID); adena != nil {
			snapshot.RemoveItem(adena.ObjectID, personalFee)
		}
	}

	req := persist.WarehouseTransfer{CharID: player.CharID, Inventory: snapshot, Equipment: &player.Equip}
	for dbID, qty := range pending {
		req.Withdrawals = append(req.Withdrawals, persist.WarehouseStackChange{ID: dbID, Count: qty})
	}

	ctx := context.Background()
	if _, err := s.deps.WarehouseRepo.ApplyTransfer(ctx, req); err != nil {
		s.deps.Log.Error("倉庫取出失敗", zap.String("player", player.Name), zap.Error(err))
		if errors.Is(err, persist.ErrWarehouseCountMismatch) {
			s.refreshWarehouseCache(sess, player, whType)
		}
		return
	}

	// DB 已提交，套用到記憶體
	for _, p := range plan {
		p.wc.Count -= p.qty

		existing := player.Inv.FindByItemID(p.wc.ItemID)
		wasExisting := existing != nil && p.wc.Stackable
		item := player.Inv.AddItemWithID(p.objID, p.wc.ItemID, p.qty, p.wc.Name, p.wc.InvGfx, p.wc.Weight, p.wc.Stackable, byte(p.wc.Bless))
		if wasExisting {
			handler.SendItemCountUpdate(sess, item)
		} else {
			copyWarehouseCacheState(item, p.wc)
			var info *data.ItemInfo
			if s.deps.Items != nil {
				info = s.deps.Items.Get(item.ItemID)
			}
			handler.SendAddItem(sess, item, info)
		}

		if whType == handler.WhTypeClan {
			_ = s.deps.WarehouseRepo.InsertClanWarehouseHistory(
				ctx, player.ClanID, player.Name, 1, p.wc.Name, p.qty)
		}
	}
	kept := player.WarehouseItems[:0]
	for _, wc := range player.WarehouseItems {
		if wc.Count > 0 {
			kept = append(kept, wc)
		}
	}
	player.WarehouseItems = kept

	if whType == handler.WhTypeElf {
		mithril := player.Inv.FindByItemID(mithrilItemID)
		if mithril != nil {
			removed := player.Inv.RemoveItem(mithril.ObjectID, elfFee)
			if removed {
				handler.SendRemoveInventoryItem(sess, mithril.ObjectID)
			} else {
				handler.SendItemCountUpdate(sess, mithril)
			}
		}
	} else if personalFee > 0 {
		adena := player.Inv.FindByItemID(world.AdenaItemID)
		if adena != nil {
			removed := player.Inv.RemoveItem(adena.ObjectID, personalFee)
			if removed {
				handler.SendRemoveInventoryItem(sess, adena.ObjectID)
			} else {
				handler.SendItemCountUpdate(sess, adena)
			}
		}
	}
	handler.SendWeightUpdate(sess, player)

	s.deps.Log.Debug("warehouse withdraw",
		zap.String("player", player.Name),
		zap.Int16("wh_type", whType),
		zap.Int("transferred", len(plan)),
	)
}

// refreshWarehouseCache 在快取與 DB 不一致時重載，並保留既有列的 TempObjID
// 讓客戶端視窗中的物品參照仍有效。
func (s *WarehouseSystem) refreshWarehouseCache(sess *net.Session, player *world.PlayerInfo, whType int16) {
	if err := s.reloadWarehouseCachePreservingIDs(sess, player, whType); err != nil {
		s.deps.Log.Error("倉庫快取重載失敗", zap.Error(err))
		player.WarehouseItems = nil
	}
}

// reloadWarehouseCachePreservingIDs 重新讀取倉庫列，沿用舊快取中同一 DB 列的 TempObjID。
func (s *WarehouseSystem) reloadWarehouseCachePreservingIDs(sess *net.Session, player *world.PlayerInfo, whType int16) error {
	previous := map[int32]int32{}
	if player.WarehouseType == whType {
		for _, wc := range player.WarehouseItems {
			previous[wc.DbID] = wc.TempObjID
		}
	}
	if err := s.loadWarehouseCache(sess, player, whType); err != nil {
		return err
	}
	for _, wc := range player.WarehouseItems {
		if id, ok := previous[wc.DbID]; ok {
			wc.TempObjID = id
		}
	}
	return nil
}

// releaseClanWarehouseLock 解除血盟倉庫單人使用鎖定。
func (s *WarehouseSystem) releaseClanWarehouseLock(player *world.PlayerInfo) {
	if player.ClanID == 0 {
		return
	}
	clan := s.deps.World.Clans.GetClan(player.ClanID)
	if clan != nil && clan.WarehouseUsingCharID == player.CharID {
		clan.WarehouseUsingCharID = 0
	}
}
