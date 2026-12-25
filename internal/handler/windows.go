package handler

import (
	"strings"

	"github.com/l1jgo/server/internal/net"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

// HandleWindows 處理 C_WINDOWS（opcode 254）。
// Java: C_Windows.java — 多用途封包，依 type 欄位分派不同功能。
// 封包格式：[C type][依 type 而定的後續欄位]
func HandleWindows(sess *net.Session, r *packet.Reader, deps *Deps) {
	windowType := r.ReadC()

	player := deps.World.GetBySession(sess.ID)
	if player == nil {
		return
	}

	switch windowType {
	case 9:
		// Ctrl+Q 查詢限時地圖剩餘時間
		// Java: pc.sendPackets(new S_MapTimerOut(pc))
		SendMapTimerOut(sess, player)

	case 0x0b:
		// Eddy C_SendLocation：把客戶端座標轉給在線玩家。
		sendLocationToPlayer(sess, player, r, deps)

	case 0x2e:
		// 盟徽顯示開關。只有君主與聯盟君主，由 ClanSystem 檢查。
		if deps.Clan != nil {
			deps.Clan.SetEmblemStatus(sess, player, int(r.ReadC()))
		}

	case 0x30:
		// 村莊便利傳送。落在同一張地圖的隨機矩形內。
		handleTownTeleport(sess, player, r, deps)

	case 0x22:
		// 書籤排序（記憶場所順序配置）
		// Java: readBytes() → CharBookConfigReading.storeCharBookConfig
		// TODO: 實作書籤排序持久化

	case 0x27:
		// 變更書籤名稱
		// Java: readD(changeCount) → loop { readD(bookId), readS(newName) }
		// TODO: 實作書籤名稱修改

	case 6:
		// 龍門（副本傳送門）
		// Java: C_Windows.java case 6 — readD(itemObjID) + readD(selectDoor) → 消耗鑰匙 + 生成門衛
		HandleDragonDoorSelect(sess, player, r, deps)

	case 13:
		// 多用途：原版 Java 在點 NPC 時送、靜默忽略。
		// 觀察 @dynamic 對話下，<a action="cancel"> 等「關閉/取消」類按鈕被客戶端 patch
		// 處理為純本地關閉，不送 C_HACTION，但會送 C_Windows type 13（疑似 click 通知）。
		// 因此：收到 type 13 時，若該玩家有 live dialog，視為「玩家關閉了對話」並停止刷新。
		if player.LiveDialog != nil {
			player.LiveDialog = nil
			deps.Log.Info("dialog: cleared live dialog by C_Windows type 13",
				zap.Int32("char_id", player.CharID),
			)
		}

	default:
		deps.Log.Debug("C_Windows 未處理的 type",
			zap.Uint8("type", windowType),
			zap.String("角色", player.Name),
		)
	}
}

// sendLocationToPlayer 轉送地圖座標。空名稱或對方不在線上時不回任何封包。
// 座標用客戶端帶來的值。1783 的參數是對方輸入的名字，圖示上的名字是寄件者角色名。
func sendLocationToPlayer(sess *net.Session, player *world.PlayerInfo, r *packet.Reader, deps *Deps) {
	name := r.ReadS()
	mapID := r.ReadH()
	x := r.ReadH()
	y := r.ReadH()
	msgID := r.ReadC()
	if name == "" || deps == nil || deps.World == nil {
		return
	}
	target := findOnlinePlayer(deps.World, name)
	if target == nil || target.Session == nil {
		return
	}
	sendLocationPin(target.Session, player.Name, mapID, x, y, msgID)
	SendServerMessageArgs(sess, 1783, name)
}

func findOnlinePlayer(ws *world.State, name string) *world.PlayerInfo {
	if p := ws.GetByName(name); p != nil {
		return p
	}
	var found *world.PlayerInfo
	ws.AllPlayers(func(p *world.PlayerInfo) {
		if found == nil && p != nil && strings.EqualFold(p.Name, name) {
			found = p
		}
	})
	return found
}

// townTeleportRoll 讓測試固定矩形內的偏移。正式環境用 world.RandInt。
var townTeleportRoll = world.RandInt

type townTeleportRect struct {
	mapIndex int
	point    int
	x        int32
	y        int32
	width    int
	height   int
}

// Eddy C_SendLocation 0x30 的矩形。寬高是 Math.random()*n 的上界，不含端點。
var townTeleportRects = []townTeleportRect{
	{1, 0, 34079, 33136, 12, 15},
	{1, 1, 33970, 33243, 10, 14},
	{1, 2, 33925, 33351, 14, 9},
	{2, 0, 32615, 32719, 11, 7},
	{2, 1, 32621, 32788, 9, 13},
	{3, 0, 33501, 32765, 11, 9},
	{3, 1, 33440, 32784, 11, 11},
}

func townTeleportXY(mapIndex, point int) (x, y int32) {
	for _, rect := range townTeleportRects {
		if rect.mapIndex == mapIndex && rect.point == point {
			return rect.x + int32(townTeleportRoll(rect.width)), rect.y + int32(townTeleportRoll(rect.height))
		}
	}
	return 0, 0
}

func handleTownTeleport(sess *net.Session, player *world.PlayerInfo, r *packet.Reader, deps *Deps) {
	mapIndex := int(r.ReadH())
	point := int(r.ReadH())
	x, y := townTeleportXY(mapIndex, point)
	TeleportPlayer(sess, player, x, y, player.MapID, player.Heading, deps)
	sendTownTeleportBox(sess, player.X, player.Y)
}

func sendTownTeleportBox(sess *net.Session, x, y int32) {
	w := packet.NewWriterWithOpcode(packet.S_OPCODE_EVENT)
	w.WriteC(176)
	w.WriteC(1)
	w.WriteH(uint16(x))
	w.WriteH(uint16(y))
	sess.Send(w.Bytes())
}

func sendLocationPin(sess *net.Session, sender string, mapID, x, y uint16, msgID byte) {
	w := packet.NewWriterWithOpcode(packet.S_OPCODE_EVENT)
	w.WriteC(0x6f)
	w.WriteS(sender)
	w.WriteH(mapID)
	w.WriteH(x)
	w.WriteH(y)
	w.WriteC(msgID)
	sess.Send(w.Bytes())
}
