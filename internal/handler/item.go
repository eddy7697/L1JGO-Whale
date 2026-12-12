package handler

import (
	"fmt"
	"strconv"
	"time"

	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/net"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

// Message IDs for item validation
const (
	msgClassCannotUse uint16 = 264 // "你的職業無法使用此道具。"
	msgLevelTooLow    uint16 = 318 // "等級 %0以上才可使用此道具。"
)

// hasItemDelay 檢查物品延遲是否在冷卻中。
// 若已過期則自動清除並回傳 false。
func hasItemDelay(player *world.PlayerInfo, delayID int, now time.Time) bool {
	if player.ItemDelays == nil {
		return false
	}
	expiry, ok := player.ItemDelays[delayID]
	if !ok {
		return false
	}
	if now.After(expiry) {
		delete(player.ItemDelays, delayID)
		return false
	}
	return true
}

// setItemDelay 設定物品使用延遲到期時間。
// delayTimeMs 為延遲毫秒數。
func setItemDelay(player *world.PlayerInfo, delayID int, delayTimeMs int) {
	if player.ItemDelays == nil {
		player.ItemDelays = make(map[int]time.Time)
	}
	player.ItemDelays[delayID] = time.Now().Add(time.Duration(delayTimeMs) * time.Millisecond)
}

// Virtual SkillIDs for potion-based buffs (matching Java L1SkillId.java STATUS_* constants).
// These are NOT real spell IDs — they are virtual IDs used by setSkillEffect to track
// potion durations in the same system as spell buffs.
const (
	SkillStatusBrave            int32 = 1000 // 勇敢藥水 (brave type 1, atk speed 1.33x)
	SkillStatusHaste            int32 = 1001 // 自我加速藥水 (move speed 1.33x)
	SkillStatusBluePotion       int32 = 1002 // 藍色藥水 (MP regen boost)
	SkillStatusUnderwaterBreath int32 = 1003 // 伊娃的祝福 (underwater breathing)
	SkillStatusWisdomPotion     int32 = 1004 // 慎重藥水 (SP +2)
	SkillStatusElfBrave         int32 = 1016 // 精靈餅乾 (brave type 3, atk speed 1.15x)
	SkillStatusRiBrave          int32 = 1017 // 生命之樹果實 (DK/IL brave)
	SkillStatusThirdSpeed       int32 = 1027 // 三段加速 (char speed 1.15x)

	SkillDecayPotion int32 = 71 // 腐敗藥水 debuff — blocks all potion use
	SkillCurseBlind  int32 = 10 // CURSE_BLIND — blind curse effect
)

// canClassUse checks if a player's class can use the given item.
// ClassType: 0=Prince, 1=Knight, 2=Elf, 3=Wizard, 4=DarkElf, 5=DragonKnight, 6=Illusionist
func canClassUse(classType int16, info *data.ItemInfo) bool {
	// If no class flags are set at all, item is usable by everyone
	if !info.UseRoyal && !info.UseKnight && !info.UseElf && !info.UseMage &&
		!info.UseDarkElf && !info.UseDragonKnight && !info.UseIllusionist {
		return true
	}
	switch classType {
	case 0:
		return info.UseRoyal
	case 1:
		return info.UseKnight
	case 2:
		return info.UseElf
	case 3:
		return info.UseMage
	case 4:
		return info.UseDarkElf
	case 5:
		return info.UseDragonKnight
	case 6:
		return info.UseIllusionist
	}
	return false
}

// checkLevelRestriction checks min/max level requirements. Returns true if OK.
func checkLevelRestriction(sess *net.Session, playerLevel int16, info *data.ItemInfo) bool {
	if info.MinLevel > 0 && int(playerLevel) < info.MinLevel {
		sendServerMessageArgs(sess, msgLevelTooLow, strconv.Itoa(info.MinLevel))
		return false
	}
	if info.MaxLevel > 0 && int(playerLevel) > info.MaxLevel {
		// Java: S_PacketBox(MSG_LEVEL_OVER, max) — 「等級 %d 以下才能使用此道具」
		sendPacketBoxLevelOver(sess, info.MaxLevel)
		return false
	}
	return true
}

// HandleDestroyItem processes C_DESTROY_ITEM (opcode 138) — player deletes an item.
// Format: [D objectID][D count]
func HandleDestroyItem(sess *net.Session, r *packet.Reader, deps *Deps) {
	objectID := r.ReadD()
	count := r.ReadD()

	player := deps.World.GetBySession(sess.ID)
	if player == nil {
		return
	}

	if deps.ItemGround != nil {
		deps.ItemGround.DestroyItem(sess, player, objectID, count)
	}
}

// HandleDropItem processes C_DROP (opcode 25) — player drops item to ground.
// Format: [H x][H y][D objectID][D count]
// Java C_DropItem.java: readH(x), readH(y), readD(objectId), readD(count)
func HandleDropItem(sess *net.Session, r *packet.Reader, deps *Deps) {
	_ = r.ReadH() // x（客戶端丟棄座標，伺服器使用玩家座標）
	_ = r.ReadH() // y
	objectID := r.ReadD()
	count := r.ReadD()

	player := deps.World.GetBySession(sess.ID)
	if player == nil {
		return
	}

	if deps.ItemGround != nil {
		deps.ItemGround.DropItem(sess, player, objectID, count)
	}
}

// HandlePickupItem processes C_GET (opcode 112) — player picks up ground item.
// Format: [H x][H y][D objectID][D count]
func HandlePickupItem(sess *net.Session, r *packet.Reader, deps *Deps) {
	_ = r.ReadH() // x（未使用，取伺服器座標）
	_ = r.ReadH() // y（未使用）
	objectID := r.ReadD()
	_ = r.ReadD() // count（全撿）

	player := deps.World.GetBySession(sess.ID)
	if player == nil {
		return
	}

	if deps.ItemGround != nil {
		deps.ItemGround.PickupItem(sess, player, objectID)
	}
}

// HandleUseItem processes C_USE_ITEM (opcode 164) — player uses an item.
// Format: [D objectID]
func HandleUseItem(sess *net.Session, r *packet.Reader, deps *Deps) {
	objectID := r.ReadD()

	player := deps.World.GetBySession(sess.ID)
	if player == nil || player.Dead || player.HP <= 0 {
		return
	}

	invItem := player.Inv.FindByObjectID(objectID)
	if invItem == nil {
		return
	}

	itemInfo := deps.Items.Get(invItem.ItemID)
	if itemInfo == nil {
		return
	}

	if player.AbsoluteBarrier && deps.Skill != nil {
		deps.Skill.CancelAbsoluteBarrier(player)
	}

	if player.Paralyzed || player.Sleeped {
		sendTeleportUnlock(sess)
		return
	}

	deps.Log.Debug("C_UseItem",
		zap.String("player", player.Name),
		zap.Int32("item_id", invItem.ItemID),
		zap.String("name", invItem.Name),
		zap.String("type", itemInfo.Type),
	)

	// Teleport scrolls have additional data in the packet: [H mapID][D bookmarkID]
	if isTeleportScroll(invItem.ItemID) {
		if deps.ItemUse != nil {
			deps.ItemUse.UseTeleportScroll(sess, r, player, invItem)
		}
		return
	}

	// Home scrolls (回家卷軸): no extra packet data, teleport to respawn location
	if isHomeScroll(invItem.ItemID) {
		if deps.ItemUse != nil {
			deps.ItemUse.UseHomeScroll(sess, player, invItem)
		}
		return
	}

	// Fixed-destination teleport scrolls (指定傳送卷軸): loc_x/loc_y/map_id set in etcitem YAML
	if itemInfo.LocX != 0 && itemInfo.Category == data.CategoryEtcItem {
		if deps.ItemUse != nil {
			deps.ItemUse.UseFixedTeleportScroll(sess, player, invItem, itemInfo)
		}
		return
	}

	// Polymorph scrolls have additional data in the packet: [S monsterName]
	if IsPolyScroll(invItem.ItemID) {
		handlePolyScroll(sess, r, player, invItem, deps)
		return
	}

	if IsDirectPolyScroll(invItem.ItemID) {
		if !checkLevelRestriction(sess, player.Level, itemInfo) {
			return
		}
		if deps.Polymorph != nil {
			deps.Polymorph.UseDirectPolyScroll(sess, player, invItem)
		}
		return
	}

	switch itemInfo.Category {
	case data.CategoryWeapon:
		if deps.Equip != nil {
			deps.Equip.EquipWeapon(sess, player, invItem, itemInfo)
		}
	case data.CategoryArmor:
		if deps.Equip != nil {
			deps.Equip.EquipArmor(sess, player, invItem, itemInfo)
		}
	case data.CategoryEtcItem:
		handleUseEtcItem(sess, r, player, invItem, itemInfo, deps)
	}
}

// ---------- 裝備系統委派（穿脫 + 屬性計算委派 EquipSystem） ----------

// unequipSlot 脫下指定欄位的裝備。委派給 EquipSystem。
func unequipSlot(sess *net.Session, player *world.PlayerInfo, slot world.EquipSlot, deps *Deps) {
	if deps.Equip != nil {
		deps.Equip.UnequipSlot(sess, player, slot)
	}
}

// findEquippedSlot finds which slot an item is in.
func findEquippedSlot(player *world.PlayerInfo, item *world.InvItem) world.EquipSlot {
	for i := world.EquipSlot(1); i < world.SlotMax; i++ {
		if player.Equip.Get(i) == item {
			return i
		}
	}
	return world.SlotNone
}

// recalcEquipStats 重新計算裝備屬性並發送更新封包。委派給 EquipSystem。
func recalcEquipStats(sess *net.Session, player *world.PlayerInfo, deps *Deps) {
	if deps.Equip != nil {
		deps.Equip.RecalcEquipStats(sess, player)
	}
}

// ---------- Equipment packets ----------

// sendItemNameUpdate sends S_CHANGE_ITEM_DESC (opcode 100) to update item display name.
// Java appends " ($9)" for equipped weapons, " ($117)" for equipped armor.
// Format: [D objectID][S viewName]
func sendItemNameUpdate(sess *net.Session, item *world.InvItem, itemInfo *data.ItemInfo) {
	w := packet.NewWriterWithOpcode(packet.S_OPCODE_CHANGE_ITEM_DESC)
	w.WriteD(item.ObjectID)
	w.WriteS(buildViewName(item, itemInfo))
	sess.Send(w.Bytes())
}

// buildViewName constructs the display name (matches Java getViewName).
func buildViewName(item *world.InvItem, itemInfo *data.ItemInfo) string {
	name := item.Name
	if item.EnchantLvl > 0 {
		name = fmt.Sprintf("+%d %s", item.EnchantLvl, name)
	} else if item.EnchantLvl < 0 {
		name = fmt.Sprintf("%d %s", item.EnchantLvl, name)
	}
	// 武器屬性強化前綴（Java getNumberedName：已鑑定武器 attrEnchantLevel>0 → "$6115" 等 + 空格，置於強化等級之前）
	if item.Identified && itemInfo != nil && itemInfo.Category == data.CategoryWeapon {
		if prefix := world.AttrEnchantNamePrefix(item.AttrEnchantKind, item.AttrEnchantLevel); prefix != "" {
			name = prefix + " " + name
		}
	}
	// Stack count suffix (Java: getNumberedName — applies to ALL stackable items)
	if item.Count > 1 {
		name += fmt.Sprintf(" (%d)", item.Count)
	}
	if world.ItemLightRange(item.ItemID) > 0 {
		if item.NowLighting {
			name += " ($10)"
		}
		if (item.ItemID == 40001 || item.ItemID == 40002) && item.LightFuel <= 0 {
			name += " ($11)"
		}
	}
	if item.Equipped && itemInfo != nil {
		switch itemInfo.Category {
		case data.CategoryWeapon:
			name += " ($9)" // 裝備中 (Armed)
		case data.CategoryArmor:
			name += " ($117)" // 裝備中 (Worn)
		}
	}
	return name
}

// sendServerMessageS sends S_ServerMessage (opcode 71) with string arguments.
// Java: new S_ServerMessage(msgID, arg1, arg2, ...)
// Wire format: [H msgID][C argCount][S arg1][S arg2]...
func sendServerMessageS(sess *net.Session, msgID uint16, args ...string) {
	w := packet.NewWriterWithOpcode(packet.S_OPCODE_MESSAGE_CODE)
	w.WriteH(msgID)
	w.WriteC(byte(len(args)))
	for _, arg := range args {
		w.WriteS(arg)
	}
	sess.Send(w.Bytes())
}

// broadcastVisualUpdate sends S_CHANGE_DESC (opcode 119) to self + nearby players.
// Format: [D objectID][C currentWeapon][C 0xff][C 0xff]
func broadcastVisualUpdate(sess *net.Session, player *world.PlayerInfo, deps *Deps) {
	nearby := deps.World.GetNearbyPlayersInShow(player.X, player.Y, player.MapID, sess.ID, player.ShowID)
	for _, viewer := range nearby {
		sendCharVisualUpdate(viewer.Session, player)
	}
	sendCharVisualUpdate(sess, player)
}

// sendCharVisualUpdate sends S_CHANGE_DESC (opcode 119).
func sendCharVisualUpdate(viewer *net.Session, player *world.PlayerInfo) {
	w := packet.NewWriterWithOpcode(packet.S_OPCODE_CHANGE_DESC)
	w.WriteD(player.CharID)
	w.WriteC(player.CurrentWeapon)
	w.WriteC(0xff)
	w.WriteC(0xff)
	viewer.Send(w.Bytes())
}

// ---------- Use EtcItem (thin dispatcher) ----------

// handleUseEtcItem 路由消耗品至對應系統。
// 寵物/魔法娃娃留在 handler，其餘委派給 ItemUseSystem。
func handleUseEtcItem(sess *net.Session, r *packet.Reader, player *world.PlayerInfo, invItem *world.InvItem, itemInfo *data.ItemInfo, deps *Deps) {
	// Level restriction check for consumables
	if !checkLevelRestriction(sess, player.Level, itemInfo) {
		return
	}

	// 家具道具 — 放置/移除家具 NPC
	if IsFurnitureItem(invItem.ItemID) {
		HandleFurnitureUse(sess, player, invItem, deps)
		return
	}

	// 龍之鑰匙（物品 47010）— 開啟龍門選擇 UI
	// Java: DragonKey.execute() — 獨立的 ItemExecutor 處理
	if invItem.ItemID == 47010 {
		HandleDragonKeyUse(sess, player, invItem, deps)
		return
	}

	if IsBlankMagicScroll(invItem.ItemID) {
		selectedSkillIndex := int(r.ReadC())
		if deps.ItemUse != nil {
			deps.ItemUse.UseBlankMagicScroll(sess, player, invItem, selectedSkillIndex)
		}
		return
	}

	if IsMagicScroll(invItem.ItemID) {
		var targetObjID int32
		var targetX, targetY int16
		switch itemInfo.UseType {
		case "spell_long", "spell_short":
			targetObjID = r.ReadD()
			targetX = int16(r.ReadH())
			targetY = int16(r.ReadH())
		case "spell_buff", "dai", "zel":
			targetObjID = r.ReadD()
		}
		if deps.ItemUse != nil {
			used := deps.ItemUse.UseMagicScroll(sess, player, invItem, itemInfo, targetObjID, targetX, targetY)
			if used && itemInfo.DelayID != 0 && itemInfo.DelayTime != 0 {
				setItemDelay(player, itemInfo.DelayID, itemInfo.DelayTime)
			}
		}
		return
	}

	// 屬性強化（41429-41432）、象牙塔（49311/49312）、飾品強化（49148）卷軸：
	// Java C_ItemUSe 依 itemId 讀取 [D targetObjID] 後分派至 Enchant.scrollOfEnchantWeaponAttr /
	// scrollOfEnchantWeaponIvoryTower / scrollOfEnchantArmorIvoryTower / scrollOfEnchantAccessory，
	// 不走一般 dai/zel 衝裝公式。
	if world.IsSpecialEnchantScroll(invItem.ItemID) {
		if deps.ItemUse != nil {
			deps.ItemUse.EnchantSpecialScroll(sess, r, player, invItem, itemInfo)
		}
		return
	}

	// Enchant scrolls: use_type "dai" (weapon) or "zel" (armor)
	if itemInfo.UseType == "dai" || itemInfo.UseType == "zel" {
		if deps.ItemUse != nil {
			deps.ItemUse.EnchantItem(sess, r, player, invItem, itemInfo)
		}
		return
	}

	// Identify scroll: use_type "identify"
	if itemInfo.UseType == "identify" {
		if deps.ItemUse != nil {
			deps.ItemUse.IdentifyItem(sess, r, player, invItem)
		}
		return
	}

	// Resurrection scrolls: Java Scroll_Resurrection / Reactivating_Reel reads [D targetObjID].
	if itemInfo.UseType == "res" {
		targetObjID := r.ReadD()
		if deps.ItemUse != nil {
			deps.ItemUse.UseResurrectionScroll(sess, player, invItem, targetObjID)
		}
		return
	}

	// 磨刀石: Java Hone.execute reads [D targetObjID] from use_type=choice.
	if invItem.ItemID == 40317 {
		targetObjID := r.ReadD()
		if deps.ItemUse != nil {
			deps.ItemUse.UseWhetstone(sess, player, invItem, targetObjID)
		}
		return
	}

	// 溶解劑: Java Dissolution.execute reads [D targetObjID] from use_type=choice.
	if invItem.ItemID == 41245 {
		targetObjID := r.ReadD()
		if deps.ItemUse != nil {
			deps.ItemUse.UseDissolution(sess, player, invItem, targetObjID)
		}
		return
	}

	// Skill book: item_type "spellbook"
	if itemInfo.ItemType == "spellbook" {
		if deps.ItemUse != nil {
			deps.ItemUse.UseSpellBook(sess, player, invItem, itemInfo)
		}
		return
	}

	// Pet collar items: summon/collect pet
	if isPetCollar(invItem.ItemID) {
		if deps.PetLife != nil {
			deps.PetLife.UsePetCollar(sess, player, invItem)
		}
		return
	}

	// Magic doll items: check doll table before potions/consumables
	if deps.Dolls != nil {
		if dd := deps.Dolls.Get(invItem.ItemID); dd != nil {
			if deps.DollMgr != nil {
				deps.DollMgr.UseDoll(sess, player, invItem, dd)
			}
			return
		}
	}

	// 隨身祭司物品（39007-39010）
	if deps.Hierarchs != nil {
		if hd := deps.Hierarchs.Get(invItem.ItemID); hd != nil {
			if deps.HierarchMgr != nil {
				deps.HierarchMgr.UseHierarch(sess, player, invItem, hd)
			}
			return
		}
	}

	// VIP 物品 — Java: ItemVIPTable.addItemVIP()
	if deps.ItemVIPs != nil {
		if vip := deps.ItemVIPs.Get(invItem.ItemID); vip != nil {
			useVIPItem(sess, player, invItem, vip, deps)
			return
		}
	}

	// 物品箱（開箱）— Java: BoxRandom / BoxAllItem / BoxKey
	if deps.ItemBoxes != nil {
		if openItemBox(sess, player, invItem, deps) {
			return
		}
	}

	// 料理書（41255-41259）
	if IsCookingBook(invItem.ItemID) {
		handleCookingBookUse(sess, r, player, invItem, deps)
		return
	}
	if invItem.ItemID == campfireItemID {
		handleCookingFirewood(sess, player, invItem, deps)
		return
	}

	// 釣竿
	if IsFishingPole(invItem.ItemID) {
		HandleFishingPole(sess, player, invItem, deps)
		return
	}

	// 結婚戒指（40901-40908）
	if IsMarriageRing(invItem.ItemID) {
		HandleRingTeleport(sess, player, invItem, deps)
		return
	}

	// 物品使用延遲檢查（Java: L1ItemDelay）
	now := time.Now()
	if itemInfo.DelayID != 0 {
		if hasItemDelay(player, itemInfo.DelayID, now) {
			return // 冷卻中 → 靜默拒絕（與 Java 行為一致）
		}
	}

	// 魔杖 — Java: ItemClass/ItemExecutor 反射分派
	// use_type=spell_long(5) 的魔杖客戶端額外發送 [D targetObjID][H x][H y]
	if itemInfo.ItemType == "wand" && deps.ItemUse != nil {
		var targetObjID int32
		var targetX, targetY int16
		if itemInfo.UseType == "spell_long" {
			targetObjID = r.ReadD()
			targetX = int16(r.ReadH())
			targetY = int16(r.ReadH())
		}
		deps.ItemUse.UseWand(sess, player, invItem, targetObjID, targetX, targetY)
		return
	}

	// All other consumables (potions, food) → ItemUseSystem
	if deps.ItemUse != nil {
		consumed := deps.ItemUse.UseConsumable(sess, player, invItem, itemInfo)
		if consumed && itemInfo.DelayID != 0 && itemInfo.DelayTime != 0 {
			setItemDelay(player, itemInfo.DelayID, itemInfo.DelayTime)
		}
	}
}

// ---------- Identification packets ----------

// sendIdentifyDesc sends S_IdentifyDesc (opcode 245) — shows item stats on identify.
// Format varies by item type (weapon/armor/etcitem), matching Java S_IdentifyDesc.
func sendIdentifyDesc(sess *net.Session, item *world.InvItem, info *data.ItemInfo) {
	w := packet.NewWriterWithOpcode(packet.S_OPCODE_IDENTIFYDESC)
	w.WriteH(uint16(info.ItemDescID))

	// Build display name with bless prefix
	name := info.Name
	switch item.Bless {
	case 0:
		name = "$227 " + name // 祝福された (Blessed)
	case 2:
		name = "$228 " + name // 呪われた (Cursed)
	}

	switch info.Category {
	case data.CategoryWeapon:
		// Format 134: weapon — name, dmgSmall+enchant, dmgLarge+enchant
		w.WriteH(134)
		w.WriteC(3) // param count
		w.WriteS(name)
		w.WriteS(fmt.Sprintf("%d%+d", info.DmgSmall, item.EnchantLvl))
		w.WriteS(fmt.Sprintf("%d%+d", info.DmgLarge, item.EnchantLvl))

	case data.CategoryArmor:
		// Format 135: armor — name, abs(ac)+enchant
		w.WriteH(135)
		w.WriteC(2) // param count
		w.WriteS(name)
		ac := info.AC
		if ac < 0 {
			ac = -ac
		}
		w.WriteS(fmt.Sprintf("%d%+d", ac, item.EnchantLvl))

	default:
		// Etcitem — format 138: name + weight
		w.WriteH(138)
		w.WriteC(2) // param count
		w.WriteS(name)
		w.WriteS(fmt.Sprintf("%d", calcItemWeight(item, info)))
	}

	sess.Send(w.Bytes())
}

// sendItemColor sends S_ItemColor (opcode 240) — updates item bless/color display.
// Format: [D objectID][C bless]
func sendItemColor(sess *net.Session, objectID int32, bless byte) {
	w := packet.NewWriterWithOpcode(packet.S_OPCODE_ITEMCOLOR)
	w.WriteD(objectID)
	w.WriteC(bless)
	sess.Send(w.Bytes())
}

// sendItemStatusUpdate sends S_ItemStatus (opcode 24) with full status bytes.
// Used after identification to update the client's item display with stats.
func sendItemStatusUpdate(sess *net.Session, item *world.InvItem, info *data.ItemInfo) {
	w := packet.NewWriterWithOpcode(packet.S_OPCODE_CHANGE_ITEM_USE)
	w.WriteD(item.ObjectID)
	w.WriteS(buildViewName(item, info))
	w.WriteD(item.Count)
	statusBytes := buildStatusBytes(item, info)
	if len(statusBytes) > 0 {
		w.WriteC(byte(len(statusBytes)))
		w.WriteBytes(statusBytes)
	} else {
		w.WriteC(0)
	}
	sess.Send(w.Bytes())
}

// itemStatusX computes the item status bitmap for inventory packets.
// Java: L1ItemInstance.getItemStatusX()
func itemStatusX(item *world.InvItem, info *data.ItemInfo) byte {
	if !item.Identified {
		return 0
	}
	statusX := byte(1) // bit 0: identified
	if info != nil && !info.Tradeable {
		statusX |= 2 // cannot trade
	}
	if info != nil && info.SafeEnchant < 0 {
		statusX |= 8 | 16 // cannot enchant + warehouse restriction
	}
	if item.Bless >= 128 && item.Bless <= 131 {
		statusX |= 2 | 4 | 8 | 32 // sealed
	} else if item.Bless > 131 {
		statusX |= 64 // special sealed
	}
	if info != nil && info.Stackable {
		statusX |= 128 // stackable
	}
	return statusX
}

// classBitmask builds the class restriction byte for status bytes.
// bit0=Royal, bit1=Knight, bit2=Elf, bit3=Mage, bit4=DarkElf, bit5=DragonKnight, bit6=Illusionist
func classBitmask(info *data.ItemInfo) byte {
	var bits byte
	if info.UseRoyal {
		bits |= 1
	}
	if info.UseKnight {
		bits |= 2
	}
	if info.UseElf {
		bits |= 4
	}
	if info.UseMage {
		bits |= 8
	}
	if info.UseDarkElf {
		bits |= 16
	}
	if info.UseDragonKnight {
		bits |= 32
	}
	if info.UseIllusionist {
		bits |= 64
	}
	return bits
}

// calcItemWeight computes the displayed weight for an item instance.
// Java: L1ItemInstance.getWeight() = max(count * templateWeight / 1000, 1).
// Template weight is in 1/1000 units; this converts to display units.
func calcItemWeight(item *world.InvItem, info *data.ItemInfo) int32 {
	return world.StackWeight(info.Weight, item.Count)
}

// buildStatusBytes generates the TLV-encoded item attribute bytes matching
// Java L1ItemInstance.getStatusBytes(). Returns nil for unidentified items.
func buildStatusBytes(item *world.InvItem, info *data.ItemInfo) []byte {
	if !item.Identified || info == nil {
		return nil
	}

	material := data.MaterialToID(info.Material)
	buf := make([]byte, 0, 48)

	switch info.Category {
	case data.CategoryWeapon:
		// [C 1][C dmgSmall][C dmgLarge][C material][D weight]
		buf = append(buf, 1, byte(info.DmgSmall), byte(info.DmgLarge))
		buf = append(buf, material)
		buf = appendInt32LE(buf, calcItemWeight(item, info))
		buf = appendEquipSuffix(buf, item, info)

	case data.CategoryArmor:
		// [C 19][C abs(ac)][C material][C grade][D weight]
		// grade：Java getStatusBytes 送 getGrade()，非飾品／不可強化為 -1（0xFF），飾品 0:上等 1:中等 2:初等 3:特等
		ac := info.AC
		if ac < 0 {
			ac = -ac
		}
		buf = append(buf, 19, byte(ac), material, byte(int8(info.Grade)))
		buf = appendInt32LE(buf, calcItemWeight(item, info))
		buf = appendEquipSuffix(buf, item, info)

	case data.CategoryEtcItem:
		switch {
		case info.Type == "light":
			buf = append(buf, 22)
			buf = appendUint16LE(buf, uint16(world.ItemLightRange(item.ItemID)))
		case info.Type == "arrow":
			buf = append(buf, 1, byte(info.DmgSmall), byte(info.DmgLarge))
		case info.FoodVolume > 0:
			buf = append(buf, 21)
			buf = appendUint16LE(buf, uint16(info.FoodVolume))
		default:
			buf = append(buf, 23) // material tag
		}
		buf = append(buf, material)
		buf = appendInt32LE(buf, calcItemWeight(item, info))
	}

	return buf
}

// appendEquipSuffix appends the shared weapon/armor TLV suffix (enchant, durability, hit, dmg, class, stats).
// Java: L1ItemStatus.weapon() / armor() — 武器和防具的 hitMod 使用不同格式。
func appendEquipSuffix(buf []byte, item *world.InvItem, info *data.ItemInfo) []byte {
	if item.EnchantLvl != 0 {
		buf = append(buf, 2, byte(item.EnchantLvl))
	}
	// Tag 3 = 損壞度（Java L1ItemStatus 第 969-972 行）。
	// 客戶端依此顯示武器/防具的損壞圖示與名稱前綴，缺少此 tag 會讓壞掉的裝備看起來跟正常一樣。
	if item.Durability != 0 {
		buf = append(buf, 3, byte(item.Durability))
	}
	if info.Category == data.CategoryWeapon && world.IsTwoHanded(info.Type) {
		buf = append(buf, 4) // 雙手武器旗標（無值位元組）
	}
	// hitMod：武器和防具格式不同
	// 武器：Java weapon() → tag 39 + writeS("武器命中 :N")（Big5 null-terminated）
	// 防具：Java armor()  → tag 5 + writeC(N)
	if info.HitMod != 0 {
		if info.Category == data.CategoryWeapon {
			buf = appendStatusString(buf, fmt.Sprintf("武器命中 :%d", info.HitMod))
		} else {
			buf = append(buf, 5, byte(int8(info.HitMod)))
		}
	}
	if info.DmgMod != 0 {
		buf = append(buf, 6, byte(int8(info.DmgMod)))
	}
	buf = append(buf, 7, classBitmask(info)) // always written

	if info.AddStr != 0 {
		buf = append(buf, 8, byte(int8(info.AddStr)))
	}
	if info.AddDex != 0 {
		buf = append(buf, 9, byte(int8(info.AddDex)))
	}
	if info.AddCon != 0 {
		buf = append(buf, 10, byte(int8(info.AddCon)))
	}
	if info.AddWis != 0 {
		buf = append(buf, 11, byte(int8(info.AddWis)))
	}
	if info.AddInt != 0 {
		buf = append(buf, 12, byte(int8(info.AddInt)))
	}
	if info.AddCha != 0 {
		buf = append(buf, 13, byte(int8(info.AddCha)))
	}
	// HP/MP/SP：模板值 + 飾品強化累積值（Java getStatusBytes: get_addhp()+getaddHp() 等）
	acc := item.Accessory
	if addHP := info.AddHP + int(acc.AddHP); addHP != 0 {
		buf = append(buf, 14)
		buf = appendUint16LE(buf, uint16(int16(addHP)))
	}
	if addMP := info.AddMP + int(acc.AddMP); addMP != 0 {
		buf = append(buf, 32, byte(int8(addMP)))
	}
	if addSP := info.AddSP + int(acc.AddSP); addSP != 0 {
		buf = append(buf, 17, byte(int8(addSP)))
	}
	// MR：Java tag 15 = getMr()（模板 m_def + 飾品強化 m_def）
	if mr := info.MDef + int(acc.MDef); mr != 0 {
		buf = append(buf, 15)
		buf = appendUint16LE(buf, uint16(int16(mr)))
	}
	if addHPR := info.AddHPR + int(acc.HPR); addHPR != 0 {
		buf = append(buf, 37, byte(int8(addHPR)))
	}
	// MPR：Java weapon() 和 armor() 皆用 tag 38（非 tag 26）
	if addMPR := info.AddMPR + int(acc.MPR); addMPR != 0 {
		buf = append(buf, 38, byte(int8(addMPR)))
	}
	// 元素抗性：Java tag 27 火 / 28 水 / 29 風 / 30 地（模板 defense_x + 飾品強化 xMr）
	if v := info.DefFire + int(acc.FireMr); v != 0 {
		buf = append(buf, 27, byte(int8(v)))
	}
	if v := info.DefWater + int(acc.WaterMr); v != 0 {
		buf = append(buf, 28, byte(int8(v)))
	}
	if v := info.DefWind + int(acc.WindMr); v != 0 {
		buf = append(buf, 29, byte(int8(v)))
	}
	if v := info.DefEarth + int(acc.EarthMr); v != 0 {
		buf = append(buf, 30, byte(int8(v)))
	}
	return buf
}

// appendStatusString 將 tag 39 + 客戶端編碼 null-terminated 字串附加到 status bytes 緩衝區。
// Java weapon() 中命中率等欄位使用此格式：writeC(39) + writeS("武器命中 :N")。
func appendStatusString(buf []byte, text string) []byte {
	buf = append(buf, 39) // tag 39
	buf = append(buf, packet.EncodeString(text)...)
	buf = append(buf, 0) // null terminator
	return buf
}

// buildShopStatusBytes generates status bytes for a shop listing (no actual InvItem).
// Equivalent to Java's dummy.setItem(template); dummy.getStatusBytes().
func buildShopStatusBytes(info *data.ItemInfo) []byte {
	if info == nil {
		return nil
	}
	// Create a temporary identified item with no enchant, count=1
	dummy := &world.InvItem{
		Identified: true,
		EnchantLvl: 0,
		Count:      1,
	}
	return buildStatusBytes(dummy, info)
}

func appendInt32LE(buf []byte, v int32) []byte {
	u := uint32(v)
	return append(buf, byte(u), byte(u>>8), byte(u>>16), byte(u>>24))
}

func appendUint16LE(buf []byte, v uint16) []byte {
	return append(buf, byte(v), byte(v>>8))
}

// ---------- Packet helpers (shared with other handler files) ----------

func sendHpUpdate(sess *net.Session, player *world.PlayerInfo) {
	SendHpValues(sess, player.HP, player.MaxHP)
}

// SendHpUpdate 匯出 sendHpUpdate — 供 system 套件發送 HP 更新。
func SendHpUpdate(sess *net.Session, player *world.PlayerInfo) {
	sendHpUpdate(sess, player)
}

// SendMpUpdate 發送 MP 更新封包給客戶端。
func SendMpUpdate(sess *net.Session, player *world.PlayerInfo) {
	sendMpUpdate(sess, player)
}

func sendMpUpdate(sess *net.Session, player *world.PlayerInfo) {
	SendMpValues(sess, player.MP, player.MaxMP)
}

// SendHpValues and SendMpValues share the 32-bit limit in Eddy's
// altsettings.properties. Only the wire value is clamped. A dead player
// still has zero HP in the simulation.
func SendHpValues(sess *net.Session, hp, maxHP int32) {
	sendVitalUpdate(sess, packet.S_OPCODE_HIT_POINT, hp, maxHP, 1)
}

func SendMpValues(sess *net.Session, mp, maxMP int32) {
	sendVitalUpdate(sess, packet.S_OPCODE_MANA_POINT, mp, maxMP, 0)
}

func sendVitalUpdate(sess *net.Session, opcode byte, current, maximum, minimum int32) {
	if sess.Godot {
		const limit = 2_000_000_000
		current = min(max(current, minimum), limit)
		maximum = min(max(maximum, 1), limit)
	}
	w := packet.NewWriterWithOpcode(opcode)
	w.WriteD(current)
	w.WriteD(maximum)
	sendAlignedPacket(sess, w)
}

// sendBravePacket sends S_SkillBrave (opcode 67) — brave/二段加速 buff.
// type 0 = cancel, type 1 = brave (勇敢藥水), type 3 = elf brave (精靈餅乾).
func sendBravePacket(sess *net.Session, charID int32, braveType byte, duration uint16) {
	SendBravePacket(sess, charID, braveType, duration)
}

func SendBravePacket(sess *net.Session, charID int32, braveType byte, duration uint16) {
	w := packet.NewWriterWithOpcode(packet.S_OPCODE_SKILLBRAVE)
	w.WriteD(charID)
	w.WriteC(braveType)
	w.WriteH(duration)
	if !sess.Godot {
		w.WriteH(0) // Login38 trailer
	}
	sendAlignedPacket(sess, w)
}

// sendSpeedPacket sends S_SkillHaste (opcode 255) — haste/一段加速 buff.
// type 0 = cancel, type 1 = haste (移動+攻擊加速).
func sendSpeedPacket(sess *net.Session, charID int32, speedType byte, duration uint16) {
	w := packet.NewWriterWithOpcode(packet.S_OPCODE_SPEED)
	w.WriteD(charID)
	w.WriteC(speedType)
	w.WriteH(duration)
	sess.Send(w.Bytes())
}

// ---------- Teleport scroll routing ----------

// Teleport scroll item IDs (Java L1ItemId constants)
const (
	teleportScrollNormal     int32 = 40100  // Scroll of Teleportation
	teleportScrollBlessedAlt int32 = 140100 // Blessed Scroll of Teleportation (prefix variant)
	teleportScrollBlessed    int32 = 40099  // Blessed Scroll of Teleportation
	teleportScrollAncient    int32 = 40086  // Ancient Scroll of Teleportation
	teleportScrollSpecial    int32 = 40863  // Special Scroll of Teleportation
)

func isTeleportScroll(itemID int32) bool {
	switch itemID {
	case teleportScrollNormal, teleportScrollBlessedAlt, teleportScrollBlessed, teleportScrollAncient, teleportScrollSpecial:
		return true
	}
	return false
}

func IsBlankMagicScroll(itemID int32) bool {
	return itemID >= 40090 && itemID <= 40094
}

func IsMagicScroll(itemID int32) bool {
	if itemID >= 40859 && itemID <= 40898 && itemID != teleportScrollSpecial {
		return true
	}
	return itemID >= 49281 && itemID <= 49286
}

// Home scroll item IDs (Java: 回家卷軸)
const (
	homeScrollNormal int32 = 40079 // Scroll of Return (傳送回家的卷軸)
	homeScrollIvory  int32 = 40095 // Ivory Tower Return Scroll (象牙塔傳送回家的卷軸)
	homeScrollElf    int32 = 40521 // Elf Wings (精靈羽翼)
)

func isHomeScroll(itemID int32) bool {
	switch itemID {
	case homeScrollNormal, homeScrollIvory, homeScrollElf:
		return true
	}
	return false
}

// sendTeleportUnlock sends S_Paralysis(TYPE_TELEPORT_UNLOCK) to unfreeze the client.
// Java: S_Paralysis.java — TYPE_TELEPORT_UNLOCK = 7, writeC(7)
// MUST be sent after every teleport scroll use, even on error.
func sendTeleportUnlock(sess *net.Session) {
	w := packet.NewWriterWithOpcode(packet.S_OPCODE_PARALYSIS)
	w.WriteC(7) // TYPE_TELEPORT_UNLOCK
	sess.Send(w.Bytes())
}

// ---------- 委派給 ItemUseSystem 的薄層 ----------

// GiveDrops 為擊殺的 NPC 擲骰掉落物品（支援自動分配隊伍）。委派給 ItemUseSystem。
func GiveDrops(killer *world.PlayerInfo, npc *world.NpcInfo, deps *Deps) {
	if deps.ItemUse != nil {
		deps.ItemUse.GiveDrops(killer, npc)
	}
}

// broadcastEffect 向自己和附近玩家廣播特效。委派給 ItemUseSystem。
func broadcastEffect(sess *net.Session, player *world.PlayerInfo, gfxID int32, deps *Deps) {
	if deps.ItemUse != nil {
		deps.ItemUse.BroadcastEffect(sess, player, gfxID)
	}
}

// applyHaste 套用加速效果。委派給 ItemUseSystem。
func applyHaste(sess *net.Session, player *world.PlayerInfo, durationSec int, gfxID int32, deps *Deps) {
	if deps.ItemUse != nil {
		deps.ItemUse.ApplyHaste(sess, player, durationSec, gfxID)
	}
}

// ---------- Exported wrappers for system package ----------

// BroadcastEffectOnPlayer 廣播特效到角色身上。Exported for system package usage.
func BroadcastEffectOnPlayer(sess *net.Session, player *world.PlayerInfo, gfxID int32, deps *Deps) {
	broadcastEffect(sess, player, gfxID, deps)
}

// RecalcEquipStats 重新計算裝備屬性。Exported for system package usage.
func RecalcEquipStats(sess *net.Session, player *world.PlayerInfo, deps *Deps) {
	recalcEquipStats(sess, player, deps)
}

// BroadcastVisualUpdate 廣播角色外觀更新。Exported for system package usage.
func BroadcastVisualUpdate(sess *net.Session, player *world.PlayerInfo, deps *Deps) {
	broadcastVisualUpdate(sess, player, deps)
}

// SendItemStatusUpdate sends S_ItemStatus. Exported for system package usage.
func SendItemStatusUpdate(sess *net.Session, item *world.InvItem, info *data.ItemInfo) {
	sendItemStatusUpdate(sess, item, info)
}

// SendItemNameUpdate sends S_CHANGE_ITEM_DESC. Exported for system package usage.
func SendItemNameUpdate(sess *net.Session, item *world.InvItem, info *data.ItemInfo) {
	sendItemNameUpdate(sess, item, info)
}

// SendItemColor sends S_ItemColor. Exported for system package usage.
func SendItemColor(sess *net.Session, objectID int32, bless byte) {
	sendItemColor(sess, objectID, bless)
}

// SendIdentifyDesc sends S_IdentifyDesc. Exported for system package usage.
func SendIdentifyDesc(sess *net.Session, item *world.InvItem, info *data.ItemInfo) {
	sendIdentifyDesc(sess, item, info)
}

// BuildViewName 建構物品顯示名稱。Exported for system package usage.
func BuildViewName(item *world.InvItem, info *data.ItemInfo) string {
	return buildViewName(item, info)
}

// ---------- 物品箱（開箱）----------

// openItemBox 嘗試開啟寶箱物品。回傳 true 表示此物品是寶箱（無論是否成功開啟）。
// Java: BoxRandom.runItem(), BoxAllItem.runItem(), BoxKey — 三種開箱模式。
func openItemBox(sess *net.Session, player *world.PlayerInfo, invItem *world.InvItem, deps *Deps) bool {
	itemID := invItem.ItemID

	// 1. 隨機抽取寶箱
	if items := deps.ItemBoxes.GetBox(itemID); len(items) > 0 {
		if player.Inv.IsFull() {
			SendServerMessage(sess, 263) // 背包已滿
			return true
		}
		// 消耗寶箱
		deps.ItemUse.ConsumeBoxItem(sess, player, invItem)
		// 抽取物品
		rolled := deps.ItemBoxes.RollBox(itemID)
		if rolled == nil {
			return true
		}
		deps.ItemUse.GiveBoxReward(sess, player, rolled.GetItemID, rolled.MinCount, rolled.MaxCount, rolled.Bless, rolled.Enchant, rolled.Broadcast)
		return true
	}

	// 2. 全給型寶箱
	if items := deps.ItemBoxes.GetBoxAll(itemID); len(items) > 0 {
		// 檢查背包空間是否足夠
		needed := countNonStackableSlots(items, player, deps)
		freeSlots := world.MaxInventorySize - len(player.Inv.Items)
		if needed > freeSlots {
			SendServerMessage(sess, 263) // 背包已滿
			return true
		}
		// 職業檢查
		for _, bi := range items {
			if bi.UseType != 0 && !checkClassBitmask(int32(player.ClassType), bi.UseType) {
				SendServerMessage(sess, 264) // 職業無法使用
				return true
			}
		}
		// 消耗寶箱
		deps.ItemUse.ConsumeBoxItem(sess, player, invItem)
		// 給予全部物品
		for _, bi := range items {
			deps.ItemUse.GiveBoxReward(sess, player, bi.GetItemID, bi.Count, bi.Count, bi.Bless, bi.Enchant, bi.Broadcast)
		}
		return true
	}

	// 非寶箱物品
	return false
}

// countNonStackableSlots 計算全給型寶箱需要的額外背包格數。
func countNonStackableSlots(items []data.BoxAllItem, player *world.PlayerInfo, deps *Deps) int {
	slots := 0
	for _, bi := range items {
		itemInfo := deps.Items.Get(bi.GetItemID)
		stackable := itemInfo != nil && (itemInfo.Stackable || bi.GetItemID == world.AdenaItemID)
		if stackable {
			// 可堆疊 + 已有 → 不占格
			if player.Inv.FindByItemID(bi.GetItemID) != nil {
				continue
			}
		}
		slots++
	}
	return slots
}

// checkClassBitmask 檢查職業是否符合位元遮罩。
// bit0=王族, bit1=騎士, bit2=妖精, bit3=法師, bit4=黑暗妖精, bit5=龍騎士, bit6=幻術師
func checkClassBitmask(class int32, mask int) bool {
	if mask == 0 {
		return true
	}
	classBit := 1 << uint(class)
	return mask&classBit != 0
}

// ---------- VIP 物品系統 ----------

// useVIPItem 啟用 VIP 物品。委派給 ItemUseSystem。
func useVIPItem(sess *net.Session, player *world.PlayerInfo, invItem *world.InvItem, vip *data.ItemVIP, deps *Deps) {
	deps.ItemUse.ActivateVIP(sess, player, invItem, vip)
}
