package handler

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/net"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
	"golang.org/x/text/encoding/traditionalchinese"
)

const (
	maxBookmarks        = 50
	bookmarkNameMaxByte = 32
)

// Eddy L1BookMark：色碼是 \f 再加一個 0x30–0x5e 的字元。
var bookmarkColor = regexp.MustCompile(`\\f[\x30-\x5e]`)

// HandleBookmark processes C_BOOKMARK (opcode 165) — player adds a bookmark at current location.
// Format: [S name]
func HandleBookmark(sess *net.Session, r *packet.Reader, deps *Deps) {
	name := r.ReadS()

	player := deps.World.GetBySession(sess.ID)
	if player == nil || player.Dead {
		return
	}

	// Eddy：不可標記的地圖連 GM 也不行。攻城區域與血盟小屋只擋一般玩家。
	if bookmarkLocationBlocked(player, deps) {
		sendServerMessage(sess, 214)
		return
	}
	if reason := bookmarkNameError(name); reason != "" {
		SendSystemMessage(sess, reason)
		return
	}

	if len(player.Bookmarks) >= bookmarkLimit(player) {
		SendSystemMessage(sess, "記憶空間已滿。")
		return
	}

	for _, bm := range player.Bookmarks {
		if bm.Name == name {
			sendServerMessage(sess, 327)
			return
		}
	}

	// Generate a unique ID based on max existing ID + 1
	var bmID int32
	for _, bm := range player.Bookmarks {
		if bm.ID > bmID {
			bmID = bm.ID
		}
	}
	bmID++

	bm := world.Bookmark{
		ID:    bmID,
		Name:  name,
		X:     player.X,
		Y:     player.Y,
		MapID: player.MapID,
	}
	player.Bookmarks = append(player.Bookmarks, bm)

	// Send confirmation to client
	sendAddBookmark(sess, &bm)

	deps.Log.Info(fmt.Sprintf("書籤已新增  角色=%s  書籤=%s  x=%d  y=%d  地圖=%d", player.Name, name, bm.X, bm.Y, bm.MapID))
}

// bookmarkLocationBlocked 對應 C_AddBookmark 與 L1BookMark.addBookmark 的地點限制。
func bookmarkLocationBlocked(player *world.PlayerInfo, deps *Deps) bool {
	if !mapIsMarkable(player.MapID, deps.MapData) {
		return true
	}
	if player.IsGM() {
		return false
	}
	if deps.Castles != nil && deps.Castles.GetCastleIDByArea(player.X, player.Y, player.MapID) != 0 {
		return true
	}
	return deps.Houses != nil && deps.Houses.FindHouseAt(player.X, player.Y, player.MapID) != nil
}

func bookmarkNameError(name string) string {
	if strings.TrimSpace(bookmarkColor.ReplaceAllString(name, "")) == "" {
		return "書籤名稱不能只有空白或色碼。"
	}
	text := name
	if loc := bookmarkColor.FindStringIndex(name); loc != nil && loc[0] == 0 {
		text = name[loc[1]:]
	}
	encoded, err := traditionalchinese.Big5.NewEncoder().Bytes([]byte(text))
	if err != nil || len(encoded) > bookmarkNameMaxByte {
		return "書籤名稱須為 Big5 文字，最多 32 位元組。"
	}
	return ""
}

func mapIsMarkable(mapID int16, maps *data.MapDataTable) bool {
	if maps == nil {
		return true
	}
	info := maps.GetInfo(mapID)
	return info != nil && info.Markable
}

// HandleDeleteBookmark processes C_DELETE_BOOKMARK (opcode 3) — player deletes a bookmark.
// Format: [S name]
func HandleDeleteBookmark(sess *net.Session, r *packet.Reader, deps *Deps) {
	name := r.ReadS()
	if name == "" {
		return
	}

	player := deps.World.GetBySession(sess.ID)
	if player == nil {
		return
	}

	// Find and remove bookmark by name
	for i, bm := range player.Bookmarks {
		if bm.Name == name {
			player.Bookmarks = append(player.Bookmarks[:i], player.Bookmarks[i+1:]...)
			deps.Log.Debug("bookmark deleted",
				zap.String("player", player.Name),
				zap.String("bookmark", name),
			)
			return
		}
	}
}

// SendAllBookmarks sends all of a player's bookmarks to the client on login.
// Uses the bulk-load format (opcode 64 / S_OPCODE_CHARRESET) so the client
// silently populates the bookmark list without showing the "added" popup.
func SendAllBookmarks(sess *net.Session, bookmarks []world.Bookmark) {
	count := len(bookmarks)
	if count > 127 {
		count = 127
	}

	w := packet.NewWriterWithOpcode(packet.S_OPCODE_CHARSYNACK) // S_OPCODE_CHARRESET = 64
	w.WriteC(0x2a)
	w.WriteC(0x80)
	w.WriteC(0x00)
	w.WriteC(0x02)

	// 127-byte slot occupancy array: slot index if occupied, 0x00 if empty
	for i := 0; i <= 126; i++ {
		if i < count {
			w.WriteC(byte(i))
		} else {
			w.WriteC(0x00)
		}
	}

	w.WriteC(0x3c)
	w.WriteC(0)
	w.WriteC(byte(count))
	w.WriteC(0)

	// Each bookmark: [H x][H y][S name][H mapID][D id]
	for i := 0; i < count; i++ {
		bm := &bookmarks[i]
		w.WriteH(uint16(bm.X))
		w.WriteH(uint16(bm.Y))
		w.WriteS(bm.Name)
		w.WriteH(uint16(bm.MapID))
		w.WriteD(bm.ID)
	}

	sess.Send(w.Bytes())
}

// sendAddBookmark sends S_ADD_BOOKMARK (opcode 92) for a single bookmark.
// Format: [S name][H mapID][D bookmarkID][H x][H y]
func sendAddBookmark(sess *net.Session, bm *world.Bookmark) {
	w := packet.NewWriterWithOpcode(packet.S_OPCODE_ADD_BOOKMARK)
	w.WriteS(bm.Name)
	w.WriteH(uint16(bm.MapID))
	w.WriteD(bm.ID)
	w.WriteH(uint16(bm.X))
	w.WriteH(uint16(bm.Y))
	sess.Send(w.Bytes())
}
