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
