package handler

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

func TestBookmarkPlaceFollowsEddyMapCastleAndHouse(t *testing.T) {
	maps := newBookmarkMapData(t)
	castles := newBookmarkCastles(t)
	houses := newBookmarkHouses(t)

	ws, player := newBookmarkPlayer(t, 0, 0, 4)
	deps := &Deps{World: ws, MapData: maps, Castles: castles, Houses: houses, Log: zap.NewNop()}
	HandleBookmark(player.Session, bookmarkPacket("field"), deps)
	if len(player.Bookmarks) != 1 || giveHasMessage(drainHandlerTestPackets(player.Session), 214) {
		t.Fatal("可標記的野外應能新增書籤")
	}

	player.MapID = 9
	HandleBookmark(player.Session, bookmarkPacket("cave"), deps)
	if len(player.Bookmarks) != 1 || !giveHasMessage(drainHandlerTestPackets(player.Session), 214) {
		t.Fatal("不可標記的地圖應回 214")
	}

	player.AccessLevel = world.AccessLevelGM
	HandleBookmark(player.Session, bookmarkPacket("gm cave"), deps)
	if len(player.Bookmarks) != 1 || !giveHasMessage(drainHandlerTestPackets(player.Session), 214) {
		t.Fatal("GM 也不能在不可標記的地圖記憶")
	}

	player.MapID = 4
	player.X, player.Y = 33005, 32705
	player.AccessLevel = 0
	HandleBookmark(player.Session, bookmarkPacket("siege"), deps)
	if len(player.Bookmarks) != 1 || !giveHasMessage(drainHandlerTestPackets(player.Session), 214) {
		t.Fatal("攻城區域應回 214")
	}

	player.AccessLevel = world.AccessLevelGM
	player.GMModeOff = true
	HandleBookmark(player.Session, bookmarkPacket("hidden siege"), deps)
	if len(player.Bookmarks) != 1 || !giveHasMessage(drainHandlerTestPackets(player.Session), 214) {
		t.Fatal("關閉 GM 特權後仍應被攻城區域擋住")
	}
	player.GMModeOff = false
	HandleBookmark(player.Session, bookmarkPacket("gm siege"), deps)
	if len(player.Bookmarks) != 2 {
		t.Fatal("GM 應可在攻城區域記憶")
	}

	player.MapID = 15
	player.X, player.Y = 10, 10
	player.AccessLevel = 0
	HandleBookmark(player.Session, bookmarkPacket("inner"), deps)
	if len(player.Bookmarks) != 2 || !giveHasMessage(drainHandlerTestPackets(player.Session), 214) {
		t.Fatal("城堡內城應視為攻城區域")
	}

	player.MapID = 4
	player.X, player.Y = 34010, 32010
	HandleBookmark(player.Session, bookmarkPacket("house"), deps)
	if len(player.Bookmarks) != 2 || !giveHasMessage(drainHandlerTestPackets(player.Session), 214) {
		t.Fatal("血盟小屋應回 214")
	}
	player.AccessLevel = world.AccessLevelGM
	HandleBookmark(player.Session, bookmarkPacket("gm house"), deps)
	if len(player.Bookmarks) != 3 {
		t.Fatal("GM 應可在血盟小屋記憶")
	}

	player.Dead = true
	player.X, player.Y = 0, 0
	HandleBookmark(player.Session, bookmarkPacket("ghost"), deps)
	if len(player.Bookmarks) != 3 || giveHasMessage(drainHandlerTestPackets(player.Session), 214) {
		t.Fatal("死亡狀態不應新增書籤，也不回 214")
	}
}

func newBookmarkPlayer(t *testing.T, x, y int32, mapID int16) (*world.State, *world.PlayerInfo) {
	t.Helper()
	ws := world.NewState()
	player := &world.PlayerInfo{
		Session: newRecallSession(t, 1), CharID: 11, Name: "Aria",
		X: x, Y: y, MapID: mapID, Inv: world.NewInventory(),
	}
	player.SessionID = player.Session.ID
	ws.AddPlayer(player)
	return ws, player
}

func bookmarkPacket(name string) *packet.Reader {
	w := packet.NewWriter()
	w.WriteC(packet.C_OPCODE_BOOKMARK)
	w.WriteS(name)
	return packet.NewReader(w.RawBytes())
}

func newBookmarkMapData(t *testing.T) *data.MapDataTable {
	t.Helper()
	dir := t.TempDir()
	tileDir := filepath.Join(dir, "maps")
	if err := os.Mkdir(tileDir, 0o755); err != nil {
		t.Fatal(err)
	}
	yaml := "maps:\n"
	for _, row := range []struct {
		id       int
		markable bool
	}{{4, true}, {9, false}, {15, true}} {
		yaml += fmt.Sprintf("  - {map_id: %d, name: m%d, start_x: 0, end_x: 0, start_y: 0, end_y: 0, markable: %t}\n", row.id, row.id, row.markable)
		if err := os.WriteFile(filepath.Join(tileDir, fmt.Sprintf("%d.txt", row.id)), []byte("0\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "map_list.yaml")
	if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	maps, err := data.LoadMapData(path, tileDir)
	if err != nil {
		t.Fatal(err)
	}
	return maps
}

func newBookmarkCastles(t *testing.T) *data.CastleTable {
	t.Helper()
	path := filepath.Join(t.TempDir(), "castles.yaml")
	body := []byte("castles:\n  - {id: 1, name: kent, inner_map: 15, war_area: {x1: 33000, x2: 33010, y1: 32700, y2: 32710, map: 4}}\n")
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
	castles, err := data.LoadCastleTable(path)
	if err != nil {
		t.Fatal(err)
	}
	return castles
}

func newBookmarkHouses(t *testing.T) *data.HouseTable {
	t.Helper()
	path := filepath.Join(t.TempDir(), "houses.yaml")
	body := []byte("houses:\n  - {house_id: 1, keeper_id: 1, map_id: 4, x1: 34000, y1: 32000, x2: 34020, y2: 32020}\n")
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
	houses, err := data.LoadHouseTable(path)
	if err != nil {
		t.Fatal(err)
	}
	return houses
}
