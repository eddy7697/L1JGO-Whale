package system

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/handler"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

func TestEvolvePetAllowsVictoryFruitBeforeLevel30(t *testing.T) {
	ws := world.NewState()
	player := &world.PlayerInfo{
		Session: newSkillTestSession(t, 1),
		CharID:  11,
		Name:    "Aria",
		X:       100,
		Y:       100,
		MapID:   4,
		Inv:     world.NewInventory(),
	}
	player.SessionID = player.Session.ID
	ws.AddPlayer(player)
	sys := NewPetSystem(&handler.Deps{
		World: ws,
		Items: loadEvolveCollar(t),
		PetTypes: data.NewPetTypeTable(
			&data.PetTypeInfo{BaseNpcID: 45686, Name: "高等狼", EvolvItemID: petVictoryFruit, EvolvNpcID: 46046},
			&data.PetTypeInfo{BaseNpcID: 45034, Name: "浣熊", EvolvItemID: 40070, EvolvNpcID: 45710},
		),
		Npcs: data.NewNpcTable(
			&data.NpcTemplate{NpcID: 46046, Name: "狼", NameID: "$1", GfxID: 11, HP: 80, AC: 5, STR: 12, DEX: 10, MR: 8, PassiveSpeed: 1},
			&data.NpcTemplate{NpcID: 45710, Name: "狸", NameID: "$2", GfxID: 22, HP: 40, AC: 3, STR: 8, DEX: 9, MR: 4, PassiveSpeed: 2},
		),
		Log: zap.NewNop(),
	})

	pet := addEvolvePet(ws, player, 2001, 45686, 10, 100, 40)
	fruit := player.Inv.AddItemWithID(7002, petVictoryFruit, 1, "fruit", 0, 0, true, 1)
	sys.GiveToPet(player.Session, player, pet, fruit, 1)
	if pet.Level != 1 || pet.NpcID != 46046 || pet.GfxID != 11 || pet.Exp != 0 || pet.MaxHP != 50 || pet.MaxMP != 20 {
		t.Fatalf("10 級使用勝利果實應進化，pet level=%d npc=%d gfx=%d exp=%d hp=%d mp=%d",
			pet.Level, pet.NpcID, pet.GfxID, pet.Exp, pet.MaxHP, pet.MaxMP)
	}
	if player.Inv.FindByObjectID(fruit.ObjectID) != nil || player.Inv.FindByItemID(40314) != nil {
		t.Fatal("應消耗果實與舊項圈")
	}
	higher := player.Inv.FindByItemID(petCollarHigher)
	if higher == nil || pet.ItemObjID != higher.ObjectID {
		t.Fatal("應換成高級項圈")
	}

	young := addEvolvePet(ws, player, 2002, 45034, 29, 80, 20)
	gem := player.Inv.AddItemWithID(7004, 40070, 1, "gem", 0, 0, true, 1)
	sys.GiveToPet(player.Session, player, young, gem, 1)
	if young.Level != 29 || young.NpcID != 45034 || player.Inv.FindByObjectID(gem.ObjectID) == nil {
		t.Fatal("其他進化道具在 29 級不應進化，也不應消耗")
	}

	young.Level = 30
	sys.GiveToPet(player.Session, player, young, gem, 1)
	if young.Level != 1 || young.NpcID != 45710 || young.GfxID != 22 || young.MaxHP != 40 {
		t.Fatalf("30 級應能用其他進化道具，level=%d npc=%d gfx=%d hp=%d", young.Level, young.NpcID, young.GfxID, young.MaxHP)
	}
}

func addEvolvePet(ws *world.State, player *world.PlayerInfo, id, npcID int32, level int16, maxHP, maxMP int32) *world.PetInfo {
	collar := player.Inv.AddItem(40314, 1, "collar", 0, 0, false, 1)
	pet := &world.PetInfo{
		ID: id, OwnerCharID: player.CharID, ItemObjID: collar.ObjectID, NpcID: npcID,
		Level: level, MaxHP: maxHP, HP: maxHP, MaxMP: maxMP, MP: maxMP, Exp: 500,
		X: player.X, Y: player.Y, MapID: player.MapID,
	}
	ws.AddPet(pet)
	return pet
}

func loadEvolveCollar(t *testing.T) *data.ItemTable {
	t.Helper()
	dir := t.TempDir()
	weaponPath := filepath.Join(dir, "weapon.yaml")
	armorPath := filepath.Join(dir, "armor.yaml")
	etcPath := filepath.Join(dir, "etc.yaml")
	if err := os.WriteFile(weaponPath, []byte("weapons: []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(armorPath, []byte("armors: []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	etcYAML := `items:
  - item_id: 40316
    name: higher collar
    item_type: other
    use_type: none
    stackable: false
`
	if err := os.WriteFile(etcPath, []byte(etcYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	items, err := data.LoadItemTable(weaponPath, armorPath, etcPath)
	if err != nil {
		t.Fatal(err)
	}
	return items
}
