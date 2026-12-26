package handler

import (
	"bytes"
	"strconv"
	"testing"

	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/persist"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

func TestBookmarkCapacityFollowsPaidLimit(t *testing.T) {
	ws, player := newBookmarkPlayer(t, 0, 0, 4)
	deps := &Deps{World: ws, Log: zap.NewNop()}
	fillBookmarks(player, maxBookmarks)
	HandleBookmark(player.Session, bookmarkPacket("extra"), deps)
	if len(player.Bookmarks) != maxBookmarks || !bookmarkSays(drainHandlerTestPackets(player.Session), "記憶空間已滿。") {
		t.Fatal("未讀到容量時，第 51 本應回記憶空間已滿")
	}

	player.BookmarkCapacity = 55
	HandleBookmark(player.Session, bookmarkPacket("extra"), deps)
	if len(player.Bookmarks) != maxBookmarks+1 {
		t.Fatal("容量 55 應收下第 51 本")
	}
	fillBookmarks(player, 124)
	player.BookmarkCapacity = 125
	HandleBookmark(player.Session, bookmarkPacket("last"), deps)
	if len(player.Bookmarks) != 125 {
		t.Fatal("容量 125 應收下第 125 本")
	}
	HandleBookmark(player.Session, bookmarkPacket("over"), deps)
	if len(player.Bookmarks) != 125 || !bookmarkSays(drainHandlerTestPackets(player.Session), "記憶空間已滿。") {
		t.Fatal("第 126 本應回記憶空間已滿")
	}
}

func TestBookmarkExpandChargesUsableAdena(t *testing.T) {
	ws, player := newBookmarkPlayer(t, 0, 0, 4)
	player.BookmarkCapacity = 50
	player.Inv.AddItem(world.AdenaItemID, 25000, "金幣", 0, 0, true, 1)
	second := &world.InvItem{ObjectID: 910, ItemID: world.AdenaItemID, Name: "金幣", Count: 20000, Stackable: true, Bless: 1}
	player.Inv.Items = append(player.Inv.Items, second)
	deps := &Deps{World: ws, Log: zap.NewNop()}
	HandleNpcAction(player.Session, npcActionPacket(player.CharID, "bmexpand 50"), deps)
	pkts := drainHandlerTestPackets(player.Session)
	if player.BookmarkCapacity != 55 || player.Inv.GetAdena() != 5000 || !bytes.Equal(findPacket(pkts, bookmarkCapacityPacket(55)), bookmarkCapacityPacket(55)) {
		t.Fatalf("應扣 4 萬並擴到 55，capacity=%d gold=%d", player.BookmarkCapacity, player.Inv.GetAdena())
	}
	if bookmarkSays(pkts, "可用金幣不足。") {
		t.Fatal("成功擴充不應送錯誤訊息")
	}
	if second.Count != 5000 {
		t.Fatalf("第二疊應剩下 5000，left=%d", second.Count)
	}
}

func TestBookmarkExpandRefusesStaleOrBlockedPurchase(t *testing.T) {
	ws, player := newBookmarkPlayer(t, 0, 0, 4)
	player.BookmarkCapacity = 50
	gold := player.Inv.AddItem(world.AdenaItemID, 80000, "金幣", 0, 0, true, 1)
	deps := &Deps{World: ws, Log: zap.NewNop()}

	HandleNpcAction(player.Session, npcActionPacket(player.CharID, "bmexpand 45"), deps)
	pkts := drainHandlerTestPackets(player.Session)
	if player.BookmarkCapacity != 50 || gold.Count != 80000 || !bookmarkSays(pkts, "記憶空間已變更，請重新確認。") || !hasBookmarkCapacity(pkts, 50) {
		t.Fatal("容量與動作不符應拒絕並重送目前容量")
	}

	player.BookmarkCapacity = 0
	HandleNpcAction(player.Session, npcActionPacket(player.CharID, "bmexpand 50"), deps)
	pkts = drainHandlerTestPackets(player.Session)
	if gold.Count != 80000 || !bookmarkSays(pkts, "無法讀取記憶空間，請重新登入。") || hasBookmarkCapacity(pkts, 50) {
		t.Fatal("尚未讀到容量時不能扣款，也不送容量封包")
	}

	player.BookmarkCapacity = 125
	HandleNpcAction(player.Session, npcActionPacket(player.CharID, "bmexpand 125"), deps)
	if player.BookmarkCapacity != 125 || gold.Count != 80000 || !bookmarkSays(drainHandlerTestPackets(player.Session), "不可再擴充記憶空間了。") {
		t.Fatal("125 不能再擴充")
	}

	player.BookmarkCapacity = 50
	for _, block := range []func(){
		func() { player.Dead = true },
		func() { player.Dead = false; player.PrivateShop = true },
		func() { player.PrivateShop = false; player.ShopTradingLocked = true },
		func() { player.ShopTradingLocked = false; player.TradePartnerID = 9 },
	} {
		block()
		HandleNpcAction(player.Session, npcActionPacket(player.CharID, "bmexpand 50"), deps)
		if player.BookmarkCapacity != 50 || gold.Count != 80000 || !bookmarkSays(drainHandlerTestPackets(player.Session), "目前無法擴展記憶空間。") {
			t.Fatal("死亡、擺攤或交易中不能擴充")
		}
	}
	player.TradePartnerID = 0

	gold.Count = 39999
	HandleNpcAction(player.Session, npcActionPacket(player.CharID, "bmexpand 50"), deps)
	if player.BookmarkCapacity != 50 || player.Inv.GetAdena() != 39999 || !bookmarkSays(drainHandlerTestPackets(player.Session), "可用金幣不足。") {
		t.Fatal("可用金幣不足 4 萬應拒絕")
	}
}

func TestBookmarkExpandSkipsUnusableAdena(t *testing.T) {
	ws, player := newBookmarkPlayer(t, 0, 0, 4)
	player.BookmarkCapacity = 50
	sealed := &world.InvItem{ObjectID: 911, ItemID: world.AdenaItemID, Count: 40000, Stackable: true, Bless: 0}
	usable := &world.InvItem{ObjectID: 912, ItemID: world.AdenaItemID, Count: 40000, Stackable: true, Bless: 1}
	player.Inv.Items = append(player.Inv.Items, sealed, usable)
	deps := &Deps{World: ws, Log: zap.NewNop(), Items: loadAdenaBless(t)}
	HandleNpcAction(player.Session, npcActionPacket(player.CharID, "bmexpand 50"), deps)
	if player.BookmarkCapacity != 55 || sealed.Count != 40000 || player.Inv.FindByObjectID(usable.ObjectID) != nil {
		t.Fatalf("祝福不符的金幣應跳過，capacity=%d sealed=%d", player.BookmarkCapacity, sealed.Count)
	}

	HandleNpcAction(player.Session, npcActionPacket(player.CharID+1, "bmexpand 55"), deps)
	if player.BookmarkCapacity != 55 {
		t.Fatal("對象不是自己時不擴充")
	}
}

func TestBookmarkCapacityLoginPacket(t *testing.T) {
	player := &world.PlayerInfo{Session: newRecallSession(t, 1)}
	sendBookmarkCapacityOnLogin(player.Session, player)
	pkts := drainHandlerTestPackets(player.Session)
	if !bookmarkSays(pkts, "無法讀取記憶空間，暫停擴展，請稍後重新登入。") || hasBookmarkCapacity(pkts, 50) {
		t.Fatal("登入讀不到容量應提示並暫停擴展")
	}
	player.BookmarkCapacity = 50
	sendBookmarkCapacityOnLogin(player.Session, player)
	pkts = drainHandlerTestPackets(player.Session)
	if !hasBookmarkCapacity(pkts, 50) || bookmarkSays(pkts, "無法讀取記憶空間，暫停擴展，請稍後重新登入。") {
		t.Fatal("合法容量登入應送 PacketBox 245")
	}
	if !persist.ValidBookmarkCapacity(50) || persist.ValidBookmarkCapacity(51) || persist.ValidBookmarkCapacity(130) {
		t.Fatal("容量只接受 50 到 125 的 5 的倍數")
	}
}

func fillBookmarks(player *world.PlayerInfo, n int) {
	for len(player.Bookmarks) < n {
		player.Bookmarks = append(player.Bookmarks, world.Bookmark{
			ID: int32(len(player.Bookmarks) + 1), Name: "b" + strconv.Itoa(len(player.Bookmarks)),
		})
	}
}

func npcActionPacket(objID int32, action string) *packet.Reader {
	w := packet.NewWriter()
	w.WriteC(packet.C_OPCODE_HACTION)
	w.WriteD(objID)
	w.WriteS(action)
	return packet.NewReader(w.RawBytes())
}

func bookmarkCapacityPacket(capacity byte) []byte {
	w := packet.NewWriterWithOpcode(packet.S_OPCODE_EVENT)
	w.WriteC(245)
	w.WriteC(1)
	w.WriteC(capacity)
	return w.Bytes()
}

func hasBookmarkCapacity(pkts [][]byte, capacity byte) bool {
	want := bookmarkCapacityPacket(capacity)
	for _, pkt := range pkts {
		if bytes.Equal(pkt, want) {
			return true
		}
	}
	return false
}

func findPacket(pkts [][]byte, want []byte) []byte {
	for _, pkt := range pkts {
		if bytes.Equal(pkt, want) {
			return pkt
		}
	}
	return nil
}

func loadAdenaBless(t *testing.T) *data.ItemTable {
	t.Helper()
	dir := t.TempDir()
	weaponPath := writeHandlerTestYAML(t, dir, "weapon_list.yaml", "weapons: []\n")
	armorPath := writeHandlerTestYAML(t, dir, "armor_list.yaml", "armors: []\n")
	etcPath := writeHandlerTestYAML(t, dir, "etcitem_list.yaml", `
items:
  - item_id: 40308
    name: 金幣
    item_type: other
    use_type: normal
    stackable: true
    bless: 1
    tradeable: true
`)
	table, err := data.LoadItemTable(weaponPath, armorPath, etcPath)
	if err != nil {
		t.Fatalf("載入金幣模板失敗: %v", err)
	}
	return table
}
