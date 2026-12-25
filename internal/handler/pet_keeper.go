package handler

import (
	"context"
	"strings"
	"time"

	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/net"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/persist"
	"github.com/l1jgo/server/internal/world"
)

// PetRecords 讀寫項圈上的寵物資料。*persist.PetRepo 實作此介面。
type PetRecords interface {
	LoadByItemObjID(ctx context.Context, itemObjID int32) (*persist.PetRow, error)
	Save(ctx context.Context, row *persist.PetRow) error
	Delete(ctx context.Context, itemObjID int32) error
}

const (
	petWithdrawFee = 115 // Eddy StoredPet.WITHDRAW_FEE
	petMaxLevel    = 99  // Eddy ExpTable.MAX_LEVEL
	petKeeperRange = 10  // Eddy L1NpcInteractRange.MAX_DISTANCE
	petListChanged = "寵物清單已變更，請重新查看。"
)

// handleMerchantPetAction 處理寵物保管員的寄放與領取清單。
// 回傳 true 表示這個動作屬於保管員，即使距離不夠也不再交給其他 NPC 動作。
func handleMerchantPetAction(sess *net.Session, player *world.PlayerInfo, npc *world.NpcInfo, action string, deps *Deps) bool {
	if npc == nil || !strings.EqualFold(npc.Impl, "L1Merchant") {
		return false
	}
	switch strings.ToLower(action) {
	case "withdrawnpc":
		if npcChebyshevInRange(player, npc, petKeeperRange) {
			sendStoredPetList(sess, npc.ID, player, deps)
		}
		return true
	case "depositnpc":
		if npcChebyshevInRange(player, npc, petKeeperRange) {
			depositStoredPets(sess, npc.ID, player, deps)
		}
		return true
	default:
		return false
	}
}

// handleMerchantPetWithdraw 處理 C_Result type 12 的寵物領取。
// 商人的 type 12 不會再進入強化物品商店。回傳 false 表示交給原強化商店路徑。
func handleMerchantPetWithdraw(sess *net.Session, r *packet.Reader, npcObjID int32, count int, deps *Deps) bool {
	if deps == nil || deps.World == nil {
		return false
	}
	player := deps.World.GetBySession(sess.ID)
	if player == nil {
		return false
	}
	npc := deps.World.GetNpc(npcObjID)
	if npc == nil || !strings.EqualFold(npc.Impl, "L1Merchant") {
		return false
	}
	// Eddy：C D C H 共 8 bytes，每列再 8 bytes，長度必須剛好。
	if count != 0 && r.Remaining() == count*8 && npcChebyshevInRange(player, npc, petKeeperRange) {
		withdrawStoredPets(sess, r, count, player, deps)
	}
	return true
}

func npcChebyshevInRange(player *world.PlayerInfo, npc *world.NpcInfo, tiles int32) bool {
	if player == nil || npc == nil || player.MapID != npc.MapID || player.ShowID != npc.ShowID {
		return false
	}
	dx := int64(player.X) - int64(npc.X)
	dy := int64(player.Y) - int64(npc.Y)
	if dx < 0 {
		dx = -dx
	}
	if dy < 0 {
		dy = -dy
	}
	limit := int64(tiles)
	return dx <= limit && dy <= limit
}

type storedPet struct {
	row    *persist.PetRow
	tmpl   *data.NpcTemplate
	collar *world.InvItem
	cost   int
	hp     int32
	mp     int32
}

func sendStoredPetList(sess *net.Session, npcObjID int32, player *world.PlayerInfo, deps *Deps) {
	var collars []*world.InvItem
	if player != nil && player.Inv != nil {
		for _, item := range player.Inv.Items {
			if findStoredPet(player, item, deps) != nil {
				collars = append(collars, item)
			}
		}
	}
	// 沒有可領的寵物也要送出筆數為零的清單。
	w := packet.NewWriterWithOpcode(packet.S_OPCODE_RETRIEVE_LIST)
	w.WriteD(npcObjID)
	w.WriteH(uint16(len(collars)))
	w.WriteC(0x0c)
	for _, item := range collars {
		w.WriteD(item.ObjectID)
		w.WriteC(0x00)
		w.WriteH(uint16(item.InvGfx))
		w.WriteC(item.Bless)
		w.WriteD(item.Count)
		if item.Identified {
			w.WriteC(1)
		} else {
			w.WriteC(0)
		}
		w.WriteS(buildViewName(item, nil))
	}
	w.WriteD(petWithdrawFee)
	sess.Send(w.Bytes())
}

func withdrawStoredPets(sess *net.Session, r *packet.Reader, count int, player *world.PlayerInfo, deps *Deps) {
	if player == nil || player.Inv == nil || deps == nil || deps.World == nil {
		return
	}
	charisma := petKeeperCharisma(player) - deps.World.UsedCompanionCost(player.CharID)
	selected := make([]*storedPet, 0, count)
	seen := make(map[int32]struct{}, count)
	for i := 0; i < count; i++ {
		collarID := r.ReadD()
		n := r.ReadD()
		if n == 0 {
			continue
		}
		if n != 1 {
			return
		}
		stored := findStoredPet(player, player.Inv.FindByObjectID(collarID), deps)
		if stored == nil {
			SendSystemMessage(sess, petListChanged)
			return
		}
		if _, ok := seen[stored.row.ObjID]; ok {
			SendSystemMessage(sess, petListChanged)
			return
		}
		seen[stored.row.ObjID] = struct{}{}
		charisma -= stored.cost
		if charisma < 0 {
			SendServerMessage(sess, 489) // 你無法一次控制那麼多寵物。
			return
		}
		selected = append(selected, stored)
	}
	if len(selected) == 0 {
		return
	}
	fee := int32(len(selected) * petWithdrawFee)
	if !takeAdena(sess, player, fee) {
		SendServerMessage(sess, 189) // 金幣不足。
		return
	}
	for _, stored := range selected {
		spawnWithdrawnPet(sess, player, stored, deps)
	}
}

func depositStoredPets(sess *net.Session, npcObjID int32, player *world.PlayerInfo, deps *Deps) {
	if player == nil || deps == nil || deps.World == nil {
		return
	}
	pets := append([]*world.PetInfo(nil), deps.World.GetPetsByOwner(player.CharID)...)
	for _, pet := range pets {
		if pet == nil || !petItemsFit(player.Inv, pet) {
			continue
		}
		returnPetItems(sess, player, pet, deps)
		savePetRow(deps, pet)
		removeWithdrawnPet(player, pet, deps)
	}
	// Eddy depositnpc 把對話視窗關掉。
	sendHypertext(sess, npcObjID, "")
}

func findStoredPet(player *world.PlayerInfo, collar *world.InvItem, deps *Deps) *storedPet {
	if player == nil || collar == nil || deps == nil || deps.World == nil {
		return nil
	}
	if (collar.ItemID != petCollarNormal && collar.ItemID != petCollarHigher) || collar.Count != 1 {
		return nil
	}
	row := loadPetRow(deps, collar.ObjectID)
	if row == nil || row.ItemObjID != collar.ObjectID || row.ObjID <= 0 || row.Level < 1 || row.Level > petMaxLevel {
		return nil
	}
	hp := row.MaxHP
	if hp <= 0 {
		hp = row.HP
	}
	if hp <= 0 {
		return nil
	}
	mp := row.MaxMP
	if mp <= 0 {
		mp = row.MP
	}
	if mp < 0 {
		mp = 0
	}
	if deps.World.HasObject(row.ObjID) || deps.World.GetPetByItemObjID(collar.ObjectID) != nil {
		return nil
	}
	if deps.Npcs == nil || deps.PetTypes == nil {
		return nil
	}
	tmpl := deps.Npcs.Get(row.NpcID)
	if tmpl == nil || deps.PetTypes.Get(row.NpcID) == nil {
		return nil
	}
	return &storedPet{
		row:    row,
		tmpl:   tmpl,
		collar: collar,
		cost:   storedPetCharismaCost(row.NpcID),
		hp:     hp,
		mp:     mp,
	}
}

func storedPetCharismaCost(npcID int32) int {
	switch npcID {
	case 45313, 45710, 45711, 45712: // 虎男與高麗犬
		return 12
	default:
		return 6
	}
}

func petKeeperCharisma(player *world.PlayerInfo) int {
	charisma := int(player.Cha)
	switch player.ClassType {
	case 2: // 精靈
		charisma += 12
	case 0, 3, 4, 5, 6: // 王族、法師、黑暗精靈、龍騎士、幻術師
		charisma += 6
	}
	return charisma
}

func loadPetRow(deps *Deps, itemObjID int32) *persist.PetRow {
	if deps == nil || deps.PetRepo == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	row, err := deps.PetRepo.LoadByItemObjID(ctx, itemObjID)
	if err != nil || row == nil {
		return nil
	}
	return row
}

func spawnWithdrawnPet(sess *net.Session, player *world.PlayerInfo, stored *storedPet, deps *Deps) {
	tmpl := stored.tmpl
	row := stored.row
	pet := &world.PetInfo{
		ID:          row.ObjID,
		OwnerCharID: player.CharID,
		ItemObjID:   stored.collar.ObjectID,
		NpcID:       row.NpcID,
		Name:        row.Name,
		Level:       row.Level,
		HP:          stored.hp,
		MaxHP:       stored.hp,
		MP:          stored.mp,
		MaxMP:       stored.mp,
		Exp:         row.Exp,
		Lawful:      row.Lawful,
		Food:        row.Food,
		GfxID:       tmpl.GfxID,
		NameID:      tmpl.NameID,
		MoveSpeed:   tmpl.PassiveSpeed,
		X:           player.X + int32(world.RandInt(5)) - 2,
		Y:           player.Y + int32(world.RandInt(5)) - 2,
		MapID:       player.MapID,
		ShowID:      player.ShowID,
		Heading:     5, // Eddy 領出建構子固定朝向 5
		Status:      world.PetStatusRest,
		PetCost:     stored.cost,
		AC:          tmpl.AC,
		STR:         tmpl.STR,
		DEX:         tmpl.DEX,
		MR:          tmpl.MR,
		AtkDmg:      tmpl.HP / 4,
		AtkSpeed:    tmpl.AtkSpeed,
		Ranged:      tmpl.Ranged,
	}
	deps.World.AddPet(pet)
	for _, viewer := range deps.World.GetNearbyPlayersInShow(pet.X, pet.Y, pet.MapID, 0, pet.ShowID) {
		if viewer.Session == nil {
			continue
		}
		SendPetPack(viewer.Session, pet, viewer.CharID == player.CharID, player.Name)
	}
	if sess != nil && player.Session != sess {
		SendPetPack(sess, pet, true, player.Name)
	}
}

func petItemsFit(inv *world.Inventory, pet *world.PetInfo) bool {
	if pet == nil || len(pet.Items) == 0 {
		return true
	}
	if inv == nil {
		return false
	}
	return inv.Size()+len(pet.Items) <= world.MaxInventorySize
}

func returnPetItems(sess *net.Session, player *world.PlayerInfo, pet *world.PetInfo, deps *Deps) {
	if len(pet.Items) == 0 || player.Inv == nil {
		return
	}
	for _, petItem := range pet.Items {
		name := petItem.Name
		gfx := petItem.GfxID
		var weight int32
		if deps != nil && deps.Items != nil {
			if tmpl := deps.Items.Get(petItem.ItemID); tmpl != nil {
				name = tmpl.Name
				gfx = tmpl.InvGfx
				weight = tmpl.Weight
			}
		}
		invItem := player.Inv.AddItemWithID(petItem.ObjectID, petItem.ItemID, petItem.Count, name, gfx, weight, false, petItem.Bless)
		if sess != nil {
			SendAddItem(sess, invItem)
		}
	}
	pet.Items = nil
	pet.WeaponObjID = 0
	pet.ArmorObjID = 0
	if sess != nil {
		SendWeightUpdate(sess, player)
	}
}

func savePetRow(deps *Deps, pet *world.PetInfo) {
	if deps == nil || deps.PetRepo == nil || pet == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = deps.PetRepo.Save(ctx, &persist.PetRow{
		ItemObjID: pet.ItemObjID,
		ObjID:     pet.ID,
		NpcID:     pet.NpcID,
		Name:      pet.Name,
		Level:     pet.Level,
		HP:        pet.HP,
		MaxHP:     pet.MaxHP,
		MP:        pet.MP,
		MaxMP:     pet.MaxMP,
		Exp:       pet.Exp,
		Lawful:    pet.Lawful,
		Food:      pet.Food,
	})
}

func removeWithdrawnPet(player *world.PlayerInfo, pet *world.PetInfo, deps *Deps) {
	deps.World.RemovePet(pet.ID)
	if player.Session != nil {
		SendRemoveObject(player.Session, pet.ID)
		SendPetCtrlMenu(player.Session, pet, false)
	}
	for _, viewer := range deps.World.GetNearbyPlayersInShow(pet.X, pet.Y, pet.MapID, 0, pet.ShowID) {
		if viewer.CharID == player.CharID || viewer.Session == nil {
			continue
		}
		SendRemoveObject(viewer.Session, pet.ID)
	}
}

func takeAdena(sess *net.Session, player *world.PlayerInfo, amount int32) bool {
	if amount <= 0 {
		return true
	}
	if player == nil || player.Inv == nil {
		return false
	}
	adena := player.Inv.FindByItemID(world.AdenaItemID)
	if adena == nil || adena.Count < amount {
		return false
	}
	adena.Count -= amount
	if adena.Count <= 0 {
		player.Inv.RemoveItem(adena.ObjectID, 0)
		if sess != nil {
			SendRemoveInventoryItem(sess, adena.ObjectID)
		}
	} else if sess != nil {
		SendItemCountUpdate(sess, adena)
	}
	if sess != nil {
		SendWeightUpdate(sess, player)
	}
	player.Dirty = true
	return true
}
