package handler

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/world"
)

func doorClick(t *testing.T, deps *Deps, player *world.PlayerInfo, door *world.DoorInfo) {
	t.Helper()
	w := packet.NewWriterWithOpcode(packet.C_OPCODE_OPEN)
	w.WriteH(0)
	w.WriteH(0)
	w.WriteD(door.ID)
	HandleOpen(player.Session, packet.NewReader(w.Bytes()), deps)
}

func addDoorKeyPlayer(t *testing.T, ws *world.State, clanID int32) *world.PlayerInfo {
	t.Helper()
	return addNpcActionShowIDPlayer(ws, &world.PlayerInfo{
		Session:   newHandlerTestSession(t, 1),
		SessionID: 1,
		CharID:    1,
		Name:      "keyuser",
		ClanID:    clanID,
		X:         1,
		Y:         1,
		MapID:     4,
		Inv:       world.NewInventory(),
	})
}

func closedDoor(id, spawnID, keeper int32) *world.DoorInfo {
	return &world.DoorInfo{
		ID:         id,
		DoorID:     spawnID,
		X:          80,
		Y:          80,
		MapID:      4,
		KeeperID:   keeper,
		OpenStatus: world.DoorActionClose,
	}
}

func loadDoorKeyHouses(t *testing.T) *data.HouseTable {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "house_list.yaml")
	content := `houses:
  - house_id: 262145
    keeper_id: 50501
    map_id: 4
  - house_id: 262146
    keeper_id: 50502
    map_id: 4
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("寫入 house_list.yaml: %v", err)
	}
	tbl, err := data.LoadHouseTable(path)
	if err != nil {
		t.Fatalf("LoadHouseTable: %v", err)
	}
	return tbl
}

func TestCrystalCaveClickStaysClosed(t *testing.T) {
	ws := world.NewState()
	player := addDoorKeyPlayer(t, ws, 0)
	deps := &Deps{World: ws}
	for _, spawnID := range []int32{5001, 5010} {
		door := closedDoor(spawnID, spawnID, 0)
		ws.AddDoor(door)
		doorClick(t, deps, player, door)
		if door.OpenStatus != world.DoorActionClose || !door.KeyCloseAt.IsZero() {
			t.Fatalf("crystal door %d was toggled", spawnID)
		}
	}
	public := closedDoor(5000, 5000, 0)
	ws.AddDoor(public)
	doorClick(t, deps, player, public)
	if public.OpenStatus != world.DoorActionOpen {
		t.Fatal("door 5000 is a public door and should open")
	}
}

func TestGoldKeyOpensAndSchedulesClose(t *testing.T) {
	ws := world.NewState()
	player := addDoorKeyPlayer(t, ws, 0)
	door := closedDoor(6006, goldKeyDoorID, 0)
	ws.AddDoor(door)
	deps := &Deps{World: ws}

	doorClick(t, deps, player, door)
	if door.OpenStatus != world.DoorActionClose || player.Dirty {
		t.Fatal("a gold door without a key must stay closed")
	}

	player.Inv.AddItem(goldKeyItemID, 3, "黃金鑰匙", 59, 3000, true, 1)
	before := time.Now()
	doorClick(t, deps, player, door)
	item := player.Inv.FindByItemID(goldKeyItemID)
	if door.OpenStatus != world.DoorActionOpen || item == nil || item.Count != 2 || !player.Dirty {
		t.Fatalf("gold key should open the door and leave 2 keys, status=%d count=%v dirty=%v", door.OpenStatus, item, player.Dirty)
	}
	delay := door.KeyCloseAt.Sub(before)
	if delay < 4*time.Second || delay > 6*time.Second {
		t.Fatalf("close deadline %s", delay)
	}

	doorClick(t, deps, player, door)
	if item.Count != 2 || door.OpenStatus != world.DoorActionOpen {
		t.Fatal("a second click while open consumed another key")
	}
}

func TestGoldKeyRemovesASingleKey(t *testing.T) {
	ws := world.NewState()
	player := addDoorKeyPlayer(t, ws, 0)
	door := closedDoor(6006, goldKeyDoorID, 0)
	ws.AddDoor(door)
	player.Inv.AddItem(goldKeyItemID, 1, "黃金鑰匙", 59, 3000, false, 1)
	player.Inv.AddItem(goldKeyItemID, 1, "黃金鑰匙", 59, 3000, false, 1)
	doorClick(t, &Deps{World: ws}, player, door)
	if player.Inv.Size() != 1 || door.OpenStatus != world.DoorActionOpen {
		t.Fatalf("one non-stackable key should be removed, size=%d status=%d", player.Inv.Size(), door.OpenStatus)
	}
	doorClick(t, &Deps{World: ws}, player, door)
	if player.Inv.Size() != 1 {
		t.Fatal("the spare key was consumed while the door was open")
	}
}

func TestSilverKeyRejectsTheGoldKey(t *testing.T) {
	ws := world.NewState()
	player := addDoorKeyPlayer(t, ws, 0)
	door := closedDoor(6007, silverKeyDoorID, 0)
	ws.AddDoor(door)
	player.Inv.AddItem(goldKeyItemID, 1, "黃金鑰匙", 59, 3000, false, 1)
	deps := &Deps{World: ws}
	doorClick(t, deps, player, door)
	if door.OpenStatus != world.DoorActionClose || player.Inv.Size() != 1 {
		t.Fatal("a gold key opened the silver door")
	}
	player.Inv.AddItem(silverKeyItemID, 1, "銀鑰匙", 59, 3000, false, 1)
	doorClick(t, deps, player, door)
	if door.OpenStatus != world.DoorActionOpen || player.Inv.FindByItemID(silverKeyItemID) != nil {
		t.Fatal("the silver key should open door 6007 and be consumed")
	}
	if player.Inv.FindByItemID(goldKeyItemID) == nil {
		t.Fatal("the unused gold key was consumed")
	}
}

func TestDeadKeyDoorDoesNotConsume(t *testing.T) {
	ws := world.NewState()
	player := addDoorKeyPlayer(t, ws, 0)
	door := closedDoor(6006, goldKeyDoorID, 0)
	door.Dead = true
	door.OpenStatus = world.DoorActionOpen
	ws.AddDoor(door)
	player.Inv.AddItem(goldKeyItemID, 1, "黃金鑰匙", 59, 3000, false, 1)
	doorClick(t, &Deps{World: ws}, player, door)
	if player.Inv.Size() != 1 || !door.KeyCloseAt.IsZero() {
		t.Fatal("a destroyed key door consumed a key")
	}
}

func TestKeeperDoorAccess(t *testing.T) {
	houses := loadDoorKeyHouses(t)
	ws := world.NewState()
	ws.Clans.AddClan(&world.ClanInfo{ClanID: 7, ClanName: "owners", HasHouse: 262145})
	ws.Clans.AddClan(&world.ClanInfo{ClanID: 8, ClanName: "other", HasHouse: 262146})
	owner := addDoorKeyPlayer(t, ws, 7)
	door := closedDoor(70, 70, 50501)
	ws.AddDoor(door)

	outsider := addNpcActionShowIDPlayer(ws, &world.PlayerInfo{
		Session: newHandlerTestSession(t, 2), SessionID: 2, CharID: 2, Name: "outsider",
		X: 1, Y: 1, MapID: 4, Inv: world.NewInventory(),
	})
	doorClick(t, &Deps{World: ws, Houses: houses}, outsider, door)
	if door.OpenStatus != world.DoorActionClose {
		t.Fatal("an outsider opened a keeper door")
	}

	wrong := addNpcActionShowIDPlayer(ws, &world.PlayerInfo{
		Session: newHandlerTestSession(t, 3), SessionID: 3, CharID: 3, Name: "wronghouse",
		ClanID: 8, X: 1, Y: 1, MapID: 4, Inv: world.NewInventory(),
	})
	doorClick(t, &Deps{World: ws, Houses: houses}, wrong, door)
	if door.OpenStatus != world.DoorActionClose {
		t.Fatal("the wrong house opened the door")
	}

	doorClick(t, &Deps{World: ws}, owner, door)
	if door.OpenStatus != world.DoorActionClose {
		t.Fatal("a nil house table allowed the owner")
	}

	doorClick(t, &Deps{World: ws, Houses: houses}, owner, door)
	if door.OpenStatus != world.DoorActionOpen {
		t.Fatal("the owning clan should open its keeper door")
	}
	doorClick(t, &Deps{World: ws, Houses: houses}, owner, door)
	if door.OpenStatus != world.DoorActionClose {
		t.Fatal("the owning clan should be able to close its keeper door")
	}

	public := closedDoor(71, 71, 0)
	ws.AddDoor(public)
	doorClick(t, &Deps{World: ws}, outsider, public)
	if public.OpenStatus != world.DoorActionOpen {
		t.Fatal("a public door should toggle without a house table")
	}
}

func TestCrystalCaveNpcOpensMatchingDoors(t *testing.T) {
	ws := world.NewState()
	first := closedDoor(1, 5001, 0)
	second := closedDoor(2, 5001, 0)
	other := closedDoor(3, 5002, 0)
	last := closedDoor(4, 5010, 0)
	ws.AddDoor(first)
	ws.AddDoor(second)
	ws.AddDoor(other)
	ws.AddDoor(last)
	deps := &Deps{World: ws}

	OpenCrystalCaveDoors(46143, deps)
	if first.OpenStatus != world.DoorActionOpen || second.OpenStatus != world.DoorActionOpen {
		t.Fatal("NPC 46143 should open every door 5001")
	}
	if other.OpenStatus != world.DoorActionClose || last.OpenStatus != world.DoorActionClose {
		t.Fatal("NPC 46143 opened a different crystal door")
	}
	OpenCrystalCaveDoors(46142, deps)
	OpenCrystalCaveDoors(46153, deps)
	if other.OpenStatus != world.DoorActionClose {
		t.Fatal("an NPC outside 46143–46152 opened a door")
	}
	OpenCrystalCaveDoors(46152, deps)
	if last.OpenStatus != world.DoorActionOpen || other.OpenStatus != world.DoorActionClose {
		t.Fatal("NPC 46152 should open only door 5010")
	}
}
