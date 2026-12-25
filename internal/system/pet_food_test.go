package system

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/handler"
	"github.com/l1jgo/server/internal/persist"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

type memPetFoodRepo struct {
	row *persist.PetRow
}

func (m *memPetFoodRepo) LoadByItemObjID(context.Context, int32) (*persist.PetRow, error) {
	return m.row, nil
}

func (m *memPetFoodRepo) Save(_ context.Context, row *persist.PetRow) error {
	cp := *row
	m.row = &cp
	return nil
}

func (m *memPetFoodRepo) Delete(context.Context, int32) error {
	m.row = nil
	return nil
}

func TestFeedPetFollowsEddyFoodVolume(t *testing.T) {
	items := loadPetFoodItems(t)
	ws := world.NewState()
	player := &world.PlayerInfo{
		SessionID: 1,
		Session:   newSkillTestSession(t, 1),
		CharID:    11,
		Name:      "Aria",
		X:         100,
		Y:         100,
		MapID:     4,
		Inv:       world.NewInventory(),
	}
	ws.AddPlayer(player)
	repo := &memPetFoodRepo{}
	sys := NewPetSystem(&handler.Deps{
		World: ws,
		Items: items,
		PetTypes: data.NewPetTypeTable(&data.PetTypeInfo{
			BaseNpcID: 45034,
			Name:      "狼",
		}),
		PetRepo: repo,
		Log:     zap.NewNop(),
	})

	pet := &world.PetInfo{
		ID: 2001, OwnerCharID: player.CharID, ItemObjID: 900, NpcID: 45034,
		Food: 50, X: 100, Y: 100, MapID: 4,
	}
	meat := player.Inv.AddItemWithID(5001, 90001, 10, "meat", 0, 0, true, 1)
	sys.GiveToPet(player.Session, player, pet, meat, 10)
	if pet.Food != 100 || meat.Count != 5 {
		t.Fatalf("營養 100 從 50 起應吃 5 個到 100，food=%d left=%d", pet.Food, meat.Count)
	}
	if repo.row == nil || repo.row.Food != 100 || repo.row.ItemObjID != pet.ItemObjID {
		t.Fatalf("應把飽食度寫回項圈，row=%+v", repo.row)
	}

	repo.row = nil
	sys.GiveToPet(player.Session, player, pet, meat, 5)
	if pet.Food != 100 || meat.Count != 5 || repo.row != nil {
		t.Fatalf("已飽不應再吃，food=%d count=%d saved=%v", pet.Food, meat.Count, repo.row != nil)
	}

	pet.Food = 40
	empty := player.Inv.AddItemWithID(5003, 90002, 3, "empty", 0, 0, true, 1)
	sys.GiveToPet(player.Session, player, pet, empty, 3)
	if pet.Food != 40 || empty.Count != 3 {
		t.Fatalf("營養 0 不應消耗，food=%d count=%d", pet.Food, empty.Count)
	}

	thin := player.Inv.AddItemWithID(5004, 90003, 3, "thin", 0, 0, true, 1)
	sys.GiveToPet(player.Session, player, pet, thin, 3)
	if pet.Food != 40 || player.Inv.FindByObjectID(thin.ObjectID) != nil {
		t.Fatalf("營養不足 10 仍應吃完整疊且飽食度不變，food=%d", pet.Food)
	}

	pet.Food = 90
	stew := player.Inv.AddItemWithID(5005, 90004, 5, "stew", 0, 0, true, 1)
	sys.GiveToPet(player.Session, player, pet, stew, 5)
	if pet.Food != 100 || stew.Count != 1 {
		t.Fatalf("營養 30 從 90 起應吃 4 個，food=%d left=%d", pet.Food, stew.Count)
	}

	pet.Food = 10
	pet.Dead = true
	deadFood := player.Inv.AddItemWithID(5006, 90001, 2, "meat", 0, 0, true, 1)
	beforeDead := deadFood.Count
	sys.GiveToPet(player.Session, player, pet, deadFood, 2)
	if pet.Food != 10 || deadFood.Count != beforeDead {
		t.Fatalf("死亡寵物不應進食，food=%d count=%d", pet.Food, deadFood.Count)
	}

	pet.Dead = false
	other := player.Inv.AddItemWithID(5007, 90005, 4, "bone", 0, 0, true, 1)
	before := pet.Food
	sys.GiveToPet(player.Session, player, pet, other, 4)
	if other.Count != 3 || pet.Food != before {
		t.Fatalf("非食物仍只消耗 1 個且不改飽食度，count=%d food=%d", other.Count, pet.Food)
	}
}

func loadPetFoodItems(t *testing.T) *data.ItemTable {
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
  - item_id: 90001
    name: meat
    item_type: food
    use_type: none
    food_volume: 100
    stackable: true
  - item_id: 90002
    name: empty
    item_type: food
    use_type: none
    food_volume: 0
    stackable: true
  - item_id: 90003
    name: thin
    item_type: food
    use_type: none
    food_volume: 5
    stackable: true
  - item_id: 90004
    name: stew
    item_type: food
    use_type: none
    food_volume: 30
    stackable: true
  - item_id: 90005
    name: bone
    item_type: other
    use_type: none
    stackable: true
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
