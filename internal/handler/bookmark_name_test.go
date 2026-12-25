package handler

import (
	"bytes"
	"strings"
	"testing"

	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

func TestBookmarkNameFollowsEddyChecks(t *testing.T) {
	ws, player := newBookmarkPlayer(t, 0, 0, 4)
	deps := &Deps{World: ws, Log: zap.NewNop()}

	for _, name := range []string{"", "   ", `\fW`, `\fW   `} {
		before := len(player.Bookmarks)
		HandleBookmark(player.Session, bookmarkPacket(name), deps)
		pkts := drainHandlerTestPackets(player.Session)
		if len(player.Bookmarks) != before || !bookmarkSays(pkts, "書籤名稱不能只有空白或色碼。") {
			t.Fatalf("名稱 %q 應被拒絕", name)
		}
	}

	HandleBookmark(player.Session, bookmarkPacket(`\fWtown`), deps)
	if len(player.Bookmarks) != 1 || player.Bookmarks[0].Name != `\fWtown` {
		t.Fatal("開頭色碼應保留，並把後面的名稱存下來")
	}

	longOK := strings.Repeat("測", 16)
	HandleBookmark(player.Session, bookmarkPacket(longOK), deps)
	if len(player.Bookmarks) != 2 {
		t.Fatal("16 個 Big5 字應剛好 32 位元組，可以記憶")
	}
	HandleBookmark(player.Session, bookmarkPacket(strings.Repeat("測", 17)), deps)
	HandleBookmark(player.Session, bookmarkPacket("🙂"), deps)
	pkts := drainHandlerTestPackets(player.Session)
	if len(player.Bookmarks) != 2 || !bookmarkSays(pkts, "書籤名稱須為 Big5 文字，最多 32 位元組。") {
		t.Fatal("超過 32 位元組或無法編成 Big5 的名稱應被拒絕")
	}

	HandleBookmark(player.Session, bookmarkPacket(longOK), deps)
	if len(player.Bookmarks) != 2 || !giveHasMessage(drainHandlerTestPackets(player.Session), 327) {
		t.Fatal("重複名稱應回 327")
	}

	for len(player.Bookmarks) < maxBookmarks {
		player.Bookmarks = append(player.Bookmarks, world.Bookmark{ID: int32(len(player.Bookmarks) + 1), Name: strings.Repeat("a", len(player.Bookmarks)+1)})
	}
	HandleBookmark(player.Session, bookmarkPacket("another"), deps)
	HandleBookmark(player.Session, bookmarkPacket(longOK), deps)
	pkts = drainHandlerTestPackets(player.Session)
	if len(player.Bookmarks) != maxBookmarks || !bookmarkSays(pkts, "記憶空間已滿。") || giveHasMessage(pkts, 327) {
		t.Fatal("滿 50 本應先回記憶空間已滿，即使名稱重複")
	}
}

func bookmarkSays(pkts [][]byte, text string) bool {
	want := buildGlobalChat(9, text)
	for _, pkt := range pkts {
		if bytes.Equal(pkt, want) {
			return true
		}
	}
	return false
}
