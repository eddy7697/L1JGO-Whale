package handler

import (
	"fmt"
	"log"
	"math"

	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/net"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/world"
)

// HandleGiveItem processes C_GIVE (opcode 45).
// Java: C_GiveItem — 給予玩家、怪物、寵物或召喚獸。一般 NPC 靜默忽略。
func HandleGiveItem(sess *net.Session, r *packet.Reader, deps *Deps) {
	targetID := r.ReadD()
	_ = r.ReadH() // x（封包座標，伺服器使用實體座標）
	_ = r.ReadH() // y
	itemObjID := r.ReadD()
	count := r.ReadD()

	log.Printf("[GiveItem] targetID=%d itemObjID=%d count=%d sessID=%d", targetID, itemObjID, count, sess.ID)

	player := deps.World.GetBySession(sess.ID)
	if player == nil || player.Dead {
		log.Printf("[GiveItem] 玩家未找到或已死 sessID=%d", sess.ID)
		return
	}

	invItem := player.Inv.FindByObjectID(itemObjID)
	if invItem == nil || invItem.Count <= 0 {
		log.Printf("[GiveItem] 物品未找到 itemObjID=%d", itemObjID)
		return
	}
	if count <= 0 || count > invItem.Count {
		return
	}

	log.Printf("[GiveItem] 物品: itemID=%d name=%s count=%d bless=%d equipped=%v",
		invItem.ItemID, invItem.Name, invItem.Count, invItem.Bless, invItem.Equipped)

	// 已裝備的物品不可給予（Java: S_ServerMessage 141）
	if invItem.Equipped {
		sendServerMessage(sess, 141) // 裝備使用中的東西不可以給予他人
		return
	}

	// bless >= 128 不可給予（Java: item.getBless() >= 128）
	if invItem.Bless >= 128 {
		sendServerMessage(sess, 210) // 不可轉移
		return
	}

	// 不可交易的物品不可給予（Java: item.getItem().isTradable()）
	if deps.Items != nil {
		itemInfo := deps.Items.Get(invItem.ItemID)
		if itemInfo != nil && !itemInfo.Tradeable {
			sendServerMessage(sess, 210) // 不可轉移
			return
		}
	}

	// 使用中的寵物項圈（Java: S_ServerMessage 1187）。
	if isPetCollar(invItem.ItemID) {
		for _, pet := range deps.World.GetPetsByOwner(player.CharID) {
			if pet.ItemObjID == invItem.ObjectID {
				sendServerMessage(sess, 1187)
				return
			}
		}
	}
	// 使用中的魔法娃娃（Java: S_ServerMessage 1181）。
	for _, doll := range deps.World.GetDollsByOwner(player.CharID) {
		if doll.ItemObjID == invItem.ObjectID {
			sendServerMessage(sess, 1181)
			return
		}
	}

	if target := deps.World.GetByCharID(targetID); target != nil {
		if target.CharID == player.CharID {
			return
		}
		giveItemToPlayer(sess, player, target, invItem, count, deps)
		return
	}

	// 目標是自己的寵物 → 委派給 PetLife
	if pet := deps.World.GetPet(targetID); pet != nil {
		log.Printf("[GiveItem] 目標是寵物 petID=%d ownerCharID=%d", pet.ID, pet.OwnerCharID)
		// 距離檢查（3 格內）— Java 統一在 tradeItem 前檢查
		dx := int32(math.Abs(float64(player.X - pet.X)))
		dy := int32(math.Abs(float64(player.Y - pet.Y)))
		if dx >= 3 || dy >= 3 {
			sendServerMessage(sess, 142) // 太遠了
			return
		}
		if pet.OwnerCharID == player.CharID && deps.PetLife != nil {
			// Eddy 在 tradeItem 前檢查寵物背包。放不下就回 942，食物、藥水和裝備都不消耗。
			if !petCanReceiveGive(pet, invItem, count, deps.Items) {
				sendServerMessage(sess, 942)
				return
			}
			deps.PetLife.GiveToPet(sess, player, pet, invItem, count)
		}
		return
	}

	// 目標是野生 NPC → 馴服嘗試
	npc := deps.World.GetNpc(targetID)
	if npc == nil || npc.Dead {
		log.Printf("[GiveItem] NPC 未找到或已死 targetID=%d (npc=%v)", targetID, npc)
		return
	}

	log.Printf("[GiveItem] 目標NPC: npcID=%d name=%s HP=%d/%d mapID=%d",
		npc.NpcID, npc.Name, npc.HP, npc.MaxHP, npc.MapID)

	// 距離檢查（3 格內）
	dx := int32(math.Abs(float64(player.X - npc.X)))
	dy := int32(math.Abs(float64(player.Y - npc.Y)))
	if dx >= 3 || dy >= 3 {
		sendServerMessage(sess, 142) // 太遠了
		return
	}

	// 檢查 NPC + 物品組合是否為馴服嘗試
	petType := deps.PetTypes.Get(npc.NpcID)
	if petType == nil {
		log.Printf("[GiveItem] PetType 未找到 npcID=%d — 非可馴服 NPC", npc.NpcID)
		return
	}
	log.Printf("[GiveItem] PetType: CanTame=%v TamingItemID=%d invItemID=%d match=%v",
		petType.CanTame(), petType.TamingItemID, invItem.ItemID, invItem.ItemID == petType.TamingItemID)

	if petType.CanTame() && invItem.ItemID == petType.TamingItemID {
		// 消耗馴服物品
		deps.NpcSvc.ConsumeItem(sess, player, itemObjID, 1)

		if deps.PetLife != nil {
			deps.PetLife.TameNpc(sess, player, npc)
		} else {
			log.Printf("[GiveItem] 錯誤: deps.PetLife 為 nil！")
		}
	} else {
		log.Printf("[GiveItem] 非馴服物品組合，忽略")
	}
}

const (
	givePlayerRange   int32 = 3
	giveItemAmountMax int64 = 2000000000
	// Eddy L1Inventory：NPC／寵物 8 格，顯示重量上限 1500（RateWeightLimitforPet 預設 1）。
	petBagMaxItems  = 8
	petBagMaxWeight = 1500
)

// petCanReceiveGive 對應 Eddy L1Inventory.checkAddItem（寵物與召喚的共用檢查）。
// 格數超過 8，或正好 8 格且不能堆到既有同編號物品，視為放不下。
// 重量是目前背包顯示重，加上模板重量×數量／1000，再加 1；超過 1500 或 int 溢位就拒絕。
// 正好 1500 可以收下。同一物品只看第一個堆疊，加上這次數量超過 20 億也拒絕。
func petCanReceiveGive(pet *world.PetInfo, item *world.InvItem, count int32, items *data.ItemTable) bool {
	if pet == nil || item == nil || count <= 0 {
		return false
	}
	size := len(pet.Items)
	present := petHasItemID(pet, item.ItemID)
	if size > petBagMaxItems || (size == petBagMaxItems && (!item.Stackable || !present)) {
		return false
	}
	added := world.AddWeight(item.Weight, count)
	if added < 0 {
		return false
	}
	total := int64(petCarryWeight(pet, items)) + added + 1
	if total < 0 || total > petBagMaxWeight {
		return false
	}
	if existing := petFirstItem(pet, item.ItemID); existing != nil {
		if int64(existing.Count)+int64(count) > giveItemAmountMax {
			return false
		}
	}
	return true
}

func petHasItemID(pet *world.PetInfo, itemID int32) bool {
	return petFirstItem(pet, itemID) != nil
}

func petFirstItem(pet *world.PetInfo, itemID int32) *world.PetInvItem {
	for _, it := range pet.Items {
		if it != nil && it.ItemID == itemID {
			return it
		}
	}
	return nil
}

// petCarryWeight 對應 L1Inventory.getWeight：模板重量 0 計 0，否則至少 1。
// 寵物物品沒有重量欄，模板缺失時依 0 計算。加總用 int32，溢位方向與 Java int 相同。
func petCarryWeight(pet *world.PetInfo, items *data.ItemTable) int32 {
	var weight int32
	for _, it := range pet.Items {
		if it == nil {
			continue
		}
		unit := int32(0)
		if items != nil {
			if info := items.Get(it.ItemID); info != nil {
				unit = info.Weight
			}
		}
		weight += world.StackWeight(unit, it.Count)
	}
	return weight
}

// giveItemToPlayer 把物品拖到另一名玩家身上。
// Eddy：同地圖且 Chebyshev 距離不大於 3；死亡或傳送中的對象不轉移。
func giveItemToPlayer(sess *net.Session, player, target *world.PlayerInfo, item *world.InvItem, count int32, deps *Deps) {
	if target.Dead || target.HasTeleport || target.Inv == nil {
		return
	}
	if player.MapID != target.MapID || giveTileDistance(player.X, player.Y, target.X, target.Y) > givePlayerRange {
		sendServerMessage(sess, 142)
		return
	}
	if !targetCanReceiveGive(target, item, count) {
		sendServerMessage(sess, 942)
		return
	}

	var info *data.ItemInfo
	if deps.Items != nil {
		info = deps.Items.Get(item.ItemID)
	}
	itemName := giveItemNumberedName(item, info, count)
	given := transferGiveItem(player, target, item, count, info)
	if given == nil {
		return
	}
	player.Dirty = true
	target.Dirty = true
	if player.Session != nil {
		SendWeightUpdate(player.Session, player)
	}
	if target.Session != nil {
		SendWeightUpdate(target.Session, target)
		sendServerMessageArgs(target.Session, 143, player.Name, itemName)
	}
	if deps.World != nil {
		UpdatePlayerLight(player, deps.World)
		UpdatePlayerLight(target, deps.World)
	}
}

func targetCanReceiveGive(target *world.PlayerInfo, item *world.InvItem, count int32) bool {
	size := target.Inv.Size()
	stacks := item.Stackable && target.Inv.FindByItemID(item.ItemID) != nil
	if size > world.MaxInventorySize || (size == world.MaxInventorySize && !stacks) {
		return false
	}
	if target.Inv.IsOverWeightAdd(item.Weight, count, world.PlayerMaxWeight(target)) {
		return false
	}
	if existing := target.Inv.FindByItemID(item.ItemID); existing != nil {
		if int64(existing.Count)+int64(count) > giveItemAmountMax {
			return false
		}
	}
	return true
}

func transferGiveItem(from, to *world.PlayerInfo, item *world.InvItem, count int32, info *data.ItemInfo) *world.InvItem {
	partial := item.Stackable && item.Count > count
	sourceID := item.ObjectID
	if partial {
		item.Count -= count
		if from.Session != nil {
			SendItemCountUpdate(from.Session, item)
		}
	} else {
		from.Inv.RemoveItem(sourceID, count)
		if from.Session != nil {
			SendRemoveInventoryItem(from.Session, sourceID)
		}
	}

	if item.Stackable {
		if existing := to.Inv.FindByItemID(item.ItemID); existing != nil {
			existing.Count += count
			if to.Session != nil {
				SendItemCountUpdate(to.Session, existing)
			}
			return existing
		}
	}

	objID := int32(0)
	if !partial {
		objID = sourceID
	}
	created := to.Inv.AddItemWithID(objID, item.ItemID, count, item.Name, item.InvGfx, item.Weight, item.Stackable, item.Bless)
	savedID, savedCount := created.ObjectID, created.Count
	*created = *item
	created.ObjectID = savedID
	created.Count = savedCount
	created.Equipped = false
	if to.Session != nil {
		SendAddItem(to.Session, created, info)
	}
	return created
}

func giveTileDistance(x1, y1, x2, y2 int32) int32 {
	dx := x1 - x2
	if dx < 0 {
		dx = -dx
	}
	dy := y1 - y2
	if dy < 0 {
		dy = -dy
	}
	if dx > dy {
		return dx
	}
	return dy
}

// giveItemNumberedName 對應 Eddy getNumberedName(count)：已鑑定的武器與防具帶強化，數量大於 1 才加括號。
func giveItemNumberedName(item *world.InvItem, info *data.ItemInfo, count int32) string {
	name := item.Name
	if item.Identified {
		gear := info == nil || info.Category == data.CategoryWeapon || info.Category == data.CategoryArmor
		if info != nil && info.Category == data.CategoryEtcItem {
			gear = false
		}
		if gear && item.EnchantLvl > 0 {
			name = fmt.Sprintf("+%d %s", item.EnchantLvl, name)
		} else if gear && item.EnchantLvl < 0 {
			name = fmt.Sprintf("%d %s", item.EnchantLvl, name)
		}
		if info != nil && info.Category == data.CategoryWeapon {
			if prefix := world.AttrEnchantNamePrefix(item.AttrEnchantKind, item.AttrEnchantLevel); prefix != "" {
				name = prefix + " " + name
			}
		}
	}
	if count > 1 {
		name += fmt.Sprintf(" (%d)", count)
	}
	return name
}
