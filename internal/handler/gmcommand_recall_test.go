package handler

import (
	"bytes"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/l1jgo/server/internal/data"
	l1net "github.com/l1jgo/server/internal/net"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

func TestRecallFrontMatchesEddyHeading(t *testing.T) {
	want := [][2]int32{
		{100, 98},
		{102, 98},
		{102, 100},
		{102, 102},
		{100, 102},
		{98, 102},
		{98, 100},
		{98, 98},
	}
	for heading, dest := range want {
		x, y := recallFront(100, 100, int16(heading), 2)
		if x != dest[0] || y != dest[1] {
			t.Fatalf("面向 %d 應落到 (%d,%d)，實際 (%d,%d)", heading, dest[0], dest[1], x, y)
		}
	}
	x, y := recallFront(100, 100, 9, 2)
	if x != 100 || y != 100 {
		t.Fatalf("不認識的面向應留在原點，實際 (%d,%d)", x, y)
	}
}

func TestRecallAllSkipsGMsAndLandsTwoTilesAhead(t *testing.T) {
	ws := world.NewState()
	gm := addNpcActionShowIDPlayer(ws, &world.PlayerInfo{
		Session: newRecallSession(t, 1), SessionID: 1, CharID: 1, Name: "Eddy",
		AccessLevel: 200, X: 100, Y: 100, Heading: 2, MapID: 4, ShowID: 10, Inv: world.NewInventory(),
	})
	otherGM := addNpcActionShowIDPlayer(ws, &world.PlayerInfo{
		Session: newRecallSession(t, 2), SessionID: 2, CharID: 2, Name: "Hidden",
		AccessLevel: 200, X: 50, Y: 50, MapID: 4, ShowID: 3, Inv: world.NewInventory(),
	})
	plain := addNpcActionShowIDPlayer(ws, &world.PlayerInfo{
		Session: newRecallSession(t, 3), SessionID: 3, CharID: 3, Name: "Aria",
		X: 10, Y: 10, Heading: 4, MapID: 4, ShowID: 1, Inv: world.NewInventory(),
	})
	monitor := addNpcActionShowIDPlayer(ws, &world.PlayerInfo{
		Session: newRecallSession(t, 4), SessionID: 4, CharID: 4, Name: "Watch",
		AccessLevel: 100, X: 20, Y: 20, Heading: 1, MapID: 4, ShowID: 2, Inv: world.NewInventory(),
	})
	deps := &Deps{World: ws}

	HandleGMCommand(gm.Session, gm, ".recall ALL", deps)

	if plain.X != 102 || plain.Y != 100 || plain.MapID != 4 || plain.ShowID != 10 || plain.Heading != 4 {
		t.Fatalf("一般玩家應到 GM 東方 2 格並保留自己面向，實際 (%d,%d) map %d show %d heading %d",
			plain.X, plain.Y, plain.MapID, plain.ShowID, plain.Heading)
	}
	if monitor.X != 102 || monitor.Y != 100 || monitor.ShowID != 10 {
		t.Fatalf("監控員不是 GM，應一併召回，實際 (%d,%d) show %d", monitor.X, monitor.Y, monitor.ShowID)
	}
	if otherGM.X != 50 || otherGM.Y != 50 || otherGM.ShowID != 3 || gm.X != 100 || gm.Y != 100 {
		t.Fatal("recall all 不應移動 GM")
	}
	gmPackets := drainHandlerTestPackets(gm.Session)
	if !recallHas(gmPackets, "Aria成功被您召喚回來。") || !recallHas(gmPackets, "Watch成功被您召喚回來。") {
		t.Fatal("GM 應收到每位非 GM 的召喚成功訊息")
	}
	if recallHas(gmPackets, "Hidden成功被您召喚回來。") || recallHas(gmPackets, "Eddy成功被您召喚回來。") {
		t.Fatal("不應回報被略過的 GM")
	}
	if !recallHas(drainHandlerTestPackets(plain.Session), "您被召喚到GM身邊。") {
		t.Fatal("被召回的玩家應收到 Eddy 的召喚訊息")
	}
}

func TestRecallNameIsCaseInsensitiveAndSkipsAGM(t *testing.T) {
	ws := world.NewState()
	gm := addNpcActionShowIDPlayer(ws, &world.PlayerInfo{
		Session: newRecallSession(t, 1), SessionID: 1, CharID: 1, Name: "Eddy",
		AccessLevel: 200, X: 100, Y: 100, Heading: 0, MapID: 4, ShowID: 8, Inv: world.NewInventory(),
	})
	target := addNpcActionShowIDPlayer(ws, &world.PlayerInfo{
		Session: newRecallSession(t, 2), SessionID: 2, CharID: 2, Name: "Aria",
		X: 10, Y: 10, Heading: 6, MapID: 4, ShowID: 1, Inv: world.NewInventory(),
	})
	deps := &Deps{World: ws}

	HandleGMCommand(gm.Session, gm, ".recall aria", deps)
	if target.X != 100 || target.Y != 98 || target.ShowID != 8 || target.Heading != 6 {
		t.Fatalf("名稱不分大小寫，應落到 GM 北方 2 格，實際 (%d,%d) show %d heading %d",
			target.X, target.Y, target.ShowID, target.Heading)
	}

	HandleGMCommand(gm.Session, gm, ".recall hidden", deps)
	if !recallHas(drainHandlerTestPackets(gm.Session), "ID不存在。") {
		t.Fatal("找不到玩家應回 ID不存在。")
	}

	HandleGMCommand(gm.Session, gm, ".recall Eddy", deps)
	if gm.X != 100 || gm.Y != 100 {
		t.Fatal("點名 GM 應略過，不傳送到自己面前")
	}
}

func TestRecallBlockedFrontDoesNotMoveButStillReports(t *testing.T) {
	ws := world.NewState()
	maps := loadRecallMap(t)
	maps.SetImpassable(900, 102, 100, true)
	gm := addNpcActionShowIDPlayer(ws, &world.PlayerInfo{
		Session: newRecallSession(t, 1), SessionID: 1, CharID: 1, Name: "Eddy",
		AccessLevel: 200, X: 100, Y: 100, Heading: 2, MapID: 900, ShowID: 4, Inv: world.NewInventory(),
	})
	target := addNpcActionShowIDPlayer(ws, &world.PlayerInfo{
		Session: newRecallSession(t, 2), SessionID: 2, CharID: 2, Name: "Aria",
		X: 10, Y: 10, MapID: 900, ShowID: 1, Inv: world.NewInventory(),
	})

	HandleGMCommand(gm.Session, gm, ".recall Aria", &Deps{World: ws, MapData: maps})

	if target.X != 10 || target.Y != 10 || target.ShowID != 1 {
		t.Fatal("面前 2 格不可走時不應傳送")
	}
	if !recallHas(drainHandlerTestPackets(gm.Session), "Aria成功被您召喚回來。") || !recallHas(drainHandlerTestPackets(target.Session), "您被召喚到GM身邊。") {
		t.Fatal("不可走時 Eddy 仍送召喚訊息")
	}
}

func TestRecallWithoutArgumentShowsEddyUsage(t *testing.T) {
	ws := world.NewState()
	gm := addNpcActionShowIDPlayer(ws, &world.PlayerInfo{
		Session: newRecallSession(t, 1), SessionID: 1, CharID: 1, Name: "Eddy",
		AccessLevel: 200, X: 100, Y: 100, MapID: 4, Inv: world.NewInventory(),
	})
	HandleGMCommand(gm.Session, gm, ".recall", &Deps{World: ws})
	if !recallHas(drainHandlerTestPackets(gm.Session), "請輸入: .recall all|玩家名稱。") {
		t.Fatal("缺少參數應顯示 Eddy 用法")
	}
}

func newRecallSession(t *testing.T, id uint64) *l1net.Session {
	t.Helper()
	client, server := net.Pipe()
	t.Cleanup(func() { _ = client.Close() })
	sess := l1net.NewSession(server, id, 8, 256, 0, zap.NewNop())
	t.Cleanup(sess.Close)
	return sess
}

func recallHas(packets [][]byte, msg string) bool {
	want := buildGlobalChat(9, msg)
	for _, pkt := range packets {
		if bytes.Equal(pkt, want) {
			return true
		}
	}
	return false
}

func loadRecallMap(t *testing.T) *data.MapDataTable {
	t.Helper()
	dir := t.TempDir()
	yamlPath := filepath.Join(dir, "map_list.yaml")
	tileDir := filepath.Join(dir, "tiles")
	if err := os.Mkdir(tileDir, 0o755); err != nil {
		t.Fatalf("建立測試地圖目錄失敗: %v", err)
	}
	yaml := []byte(`maps:
  - map_id: 900
    name: recall
    start_x: 98
    end_x: 102
    start_y: 98
    end_y: 102
`)
	if err := os.WriteFile(yamlPath, yaml, 0o644); err != nil {
		t.Fatalf("寫入測試地圖清單失敗: %v", err)
	}
	var rows string
	for y := 0; y < 5; y++ {
		rows += "15,15,15,15,15\n"
	}
	if err := os.WriteFile(filepath.Join(tileDir, "900.txt"), []byte(rows), 0o644); err != nil {
		t.Fatalf("寫入測試地圖格資料失敗: %v", err)
	}
	maps, err := data.LoadMapData(yamlPath, tileDir)
	if err != nil {
		t.Fatalf("載入測試地圖失敗: %v", err)
	}
	if !maps.IsPassablePoint(900, 102, 100) {
		t.Fatal("測試地圖的前方格在封鎖前應可走")
	}
	return maps
}
