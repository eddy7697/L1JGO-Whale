package handler

import (
	"math/rand"
	"time"

	"github.com/l1jgo/server/internal/net"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/world"
)

// survivalShoutIntn 讓測試固定 Eddy Random.nextInt 的結果。正式路徑用全域產生器。
var survivalShoutIntn = rand.Intn

// ==================== 封包處理器（薄層：解封包 → 委派 ClanSystem） ====================

// HandleCreateClan 處理 C_CREATE_PLEDGE (opcode 222) — 建立血盟。
// 封包：[S clanName]
func HandleCreateClan(sess *net.Session, r *packet.Reader, deps *Deps) {
	clanName := r.ReadS()

	player := deps.World.GetBySession(sess.ID)
	if player == nil {
		return
	}

	if deps.Clan != nil {
		deps.Clan.Create(sess, player, clanName)
	}
}

// HandleJoinClan 處理 C_JOIN_PLEDGE (opcode 194) — 申請加入血盟。
// 封包：（無額外資料）
func HandleJoinClan(sess *net.Session, r *packet.Reader, deps *Deps) {
	player := deps.World.GetBySession(sess.ID)
	if player == nil {
		return
	}

	if deps.Clan != nil {
		deps.Clan.JoinRequest(sess, player)
	}
}

// HandleClanJoinResponse 處理 C_Attr case 97（血盟加入 Y/N 回應）。
// 由 attr.go 呼叫。
func HandleClanJoinResponse(sess *net.Session, responder *world.PlayerInfo, applicantCharID int32, accepted bool, deps *Deps) {
	if deps.Clan != nil {
		deps.Clan.JoinResponse(sess, responder, applicantCharID, accepted)
	}
}

// HandleLeaveClan 處理 C_LEAVE_PLEDGE (opcode 61) — 離開或解散血盟。
// 封包：[S clanName]
func HandleLeaveClan(sess *net.Session, r *packet.Reader, deps *Deps) {
	clanNamePkt := r.ReadS()

	player := deps.World.GetBySession(sess.ID)
	if player == nil {
		return
	}

	if deps.Clan != nil {
		deps.Clan.Leave(sess, player, clanNamePkt)
	}
}

// HandleBanMember 處理 C_BAN_MEMBER (opcode 69) — 驅逐血盟成員。
// 封包：[S targetName]
func HandleBanMember(sess *net.Session, r *packet.Reader, deps *Deps) {
	targetName := r.ReadS()

	player := deps.World.GetBySession(sess.ID)
	if player == nil {
		return
	}

	if deps.Clan != nil {
		deps.Clan.BanMember(sess, player, targetName)
	}
}

// HandleWhoPledge 處理 C_WHO_PLEDGE (opcode 68) — 檢視血盟資訊。
// 封包：（無額外資料）
func HandleWhoPledge(sess *net.Session, r *packet.Reader, deps *Deps) {
	player := deps.World.GetBySession(sess.ID)
	if player == nil {
		return
	}

	if deps.Clan != nil {
		deps.Clan.ShowClanInfo(sess, player)
	}
}

// HandlePledgeWatch 處理 C_PLEDGE_WATCH (opcode 78) — 多用途封包。
// Java: C_PledgeContent — dataType 決定用途：
//   13 = 火神精煉（分解 → 結晶）
//   14 = 火神合成（材料 → 裝備）
//   15 = 寫入血盟公告
//   16 = 寫入個人備註
//
// 開窗封包格式（380 參考 S_EquipmentWindow.java type 48/49）：
//   opcode S_OPCODE_CHARRESET (64) + writeC(type) + writeD(npcObjID)
//   + writeC(0x95) + writeC(0x19)
func HandlePledgeWatch(sess *net.Session, r *packet.Reader, deps *Deps) {
	dataType := r.ReadC()

	player := deps.World.GetBySession(sess.ID)
	if player == nil {
		return
	}

	switch dataType {
	case 13:
		// 火神精煉（type 48）— Java: C_PledgeContent case 13
		// 380 客戶端原生介面：分解物品為結晶
		handleRefineResolve(sess, r, player, deps)
	case 14:
		// 火神合成（type 49）— Java: C_PledgeContent case 14
		// 380 客戶端原生介面：材料合成裝備
		handleRefineTransform(sess, r, player, deps)
	case 15, 16:
		// 血盟公告/個人備註
		content := r.ReadS()
		if deps.Clan != nil {
			deps.Clan.UpdateSettings(sess, player, dataType, content)
		}
	}
}

// HandleRankControl 處理 C_RANK_CONTROL (opcode 63)。
// 封包：[C data][C giverank][S name]
// Java: C_Rank.java — 多用途封包：data=1 血盟階級, data=9 地圖計時器(Ctrl+Q) 等。
func HandleRankControl(sess *net.Session, r *packet.Reader, deps *Deps) {
	data := r.ReadC()
	giveRank := int16(r.ReadC())
	targetName := r.ReadS()

	player := deps.World.GetBySession(sess.ID)
	if player == nil {
		return
	}

	switch data {
	case 1:
		// 血盟階級變更
		if deps.Clan != nil {
			deps.Clan.ChangeRank(sess, player, giveRank, targetName)
		}
	case 2:
		// 查詢聯盟目錄（Java: C_Rank case 2）
		handleAllianceQuery(sess, player, deps)
	case 3:
		// 聯盟邀請（Java: C_Rank case 3）
		handleAllianceInvite(sess, player, deps)
	case 4:
		// 退出聯盟（Java: C_Rank case 4）
		handleAllianceLeave(sess, player, deps)
	case 5:
		// CTRL+E 施放生存吶喊（Java: C_RestartMenu data 5）
		handleSurvivalShout(sess, player, deps)
	case 6:
		// ALT+0 只播放頭頂特效（Java: C_RestartMenu data 6）
		handleSurvivalShoutPreview(sess, player, deps)
	case 9:
		// Ctrl+Q 查詢限時地圖剩餘時間
		// Java: pc.sendPackets(new S_PacketBoxMapTimer(pc))
		SendMapTimerOut(sess, player)
	}
}

// handleSurvivalShout 施放生存吶喊。順序跟 Eddy 相同：沒武器 1973、HP 已滿 1974、
// 飽食未滿 225 則不回應、經過分鐘數不足 1 則 1974。兩段特效一定播放；
// 回復量被截成 0 時不消耗飽食，也不清掉計時。
func handleSurvivalShout(sess *net.Session, player *world.PlayerInfo, deps *Deps) {
	weapon := player.Equip.Weapon()
	if weapon == nil {
		SendServerMessage(sess, 1973)
		return
	}
	if player.HP >= player.MaxHP {
		SendServerMessage(sess, 1974)
		return
	}
	if player.Food < 225 {
		return
	}
	minutes := survivalShoutMinutes(player.FoodFullTime, time.Now().Unix())
	if minutes <= 0 {
		SendServerMessage(sess, 1974)
		return
	}
	addHP, gfx1, gfx2 := survivalShoutBonus(player.MaxHP, minutes, int(weapon.EnchantLvl))
	broadcastSurvivalGfx(sess, player, deps, gfx1)
	broadcastSurvivalGfx(sess, player, deps, gfx2)
	ApplySurvivalShoutHeal(sess, player, deps, addHP)
}

// handleSurvivalShoutPreview 只播頭頂特效。不看飽食、HP，也不改狀態。
// 未滿 30 分鐘固定 8683；滿 30 分鐘才依武器強化換圖。
func handleSurvivalShoutPreview(sess *net.Session, player *world.PlayerInfo, deps *Deps) {
	weapon := player.Equip.Weapon()
	if weapon == nil {
		SendServerMessage(sess, 1973)
		return
	}
	minutes := survivalShoutMinutes(player.FoodFullTime, time.Now().Unix())
	broadcastSurvivalGfx(sess, player, deps, survivalPreviewGfx(minutes, int(weapon.EnchantLvl)))
}

func survivalShoutMinutes(fullTime, now int64) int {
	return int((now - fullTime) / 60)
}

func survivalPreviewGfx(minutes, enchant int) int32 {
	if minutes < 30 {
		return 8683
	}
	switch {
	case enchant <= 6:
		return 8684
	case enchant <= 8:
		return 8685
	case enchant <= 10:
		return 8773
	default:
		return 8686
	}
}

// survivalShoutBonus 複製 C_RestartMenu data 5 的回復量與兩段特效。
// 強化 6 以下的原式是 20 + nextInt(20)/100，約 20 倍 MaxHP，不是 20%。
func survivalShoutBonus(maxHP int32, minutes, enchant int) (add, gfx1, gfx2 int32) {
	gfx1, gfx2 = 8683, 829
	if minutes <= 0 {
		return 0, gfx1, gfx2
	}
	if minutes < 30 {
		return int32(float64(maxHP) * (float64(minutes) / 100.0)), gfx1, gfx2
	}
	switch {
	case enchant <= 6:
		gfx1, gfx2 = 8684, 8907
		roll := survivalShoutIntn(20)
		add = int32(float64(maxHP) * (20 + float64(roll)/100.0))
	case enchant <= 8:
		gfx1, gfx2 = 8685, 8909
		add = int32(float64(maxHP) * (float64(30+survivalShoutIntn(20)) / 100.0))
	case enchant <= 10:
		gfx1, gfx2 = 8773, 8910
		add = int32(float64(maxHP) * (float64(50+survivalShoutIntn(10)) / 100.0))
	default:
		gfx1, gfx2 = 8686, 8908
		add = int32(float64(maxHP) * 0.7)
	}
	return add, gfx1, gfx2
}

func broadcastSurvivalGfx(sess *net.Session, player *world.PlayerInfo, deps *Deps, gfx int32) {
	SendSkillEffect(sess, player.CharID, gfx)
	if deps == nil || deps.World == nil {
		return
	}
	BroadcastToVisiblePlayers(deps.World, player.X, player.Y, player.MapID, player.SessionID, player.ShowID, BuildSkillEffect(player.CharID, gfx))
}

// ApplySurvivalShoutHeal 在 Eddy 算出的回復量不為 0 時清空飽食並補 HP。
// set_food(0) 不會重設吶喊計時，所以 FoodFullTime 保留。
func ApplySurvivalShoutHeal(sess *net.Session, player *world.PlayerInfo, deps *Deps, addHP int32) {
	if player == nil || addHP <= 0 {
		return
	}
	player.Food = 0
	player.HP += addHP
	if player.HP > player.MaxHP {
		player.HP = player.MaxHP
	}
	player.Dirty = true
	if sess != nil {
		SendFoodUpdate(sess, player.Food)
		SendHpUpdate(sess, player)
	}
	if deps != nil {
		UpdatePartyMiniHP(player, deps)
	}
}

// HandleTitle 處理 C_TITLE (opcode 90) — 設定稱號。
// 封包：[S charName][S title]
func HandleTitle(sess *net.Session, r *packet.Reader, deps *Deps) {
	charName := r.ReadS()
	title := r.ReadS()

	player := deps.World.GetBySession(sess.ID)
	if player == nil {
		return
	}

	if deps.Clan != nil {
		deps.Clan.SetTitle(sess, player, charName, title)
	}
}

// HandleEmblemUpload 處理 C_UPLOAD_EMBLEM (opcode 18) — 上傳盟徽。
// 封包：[384 bytes 盟徽資料]
func HandleEmblemUpload(sess *net.Session, r *packet.Reader, deps *Deps) {
	player := deps.World.GetBySession(sess.ID)
	if player == nil {
		return
	}

	emblemData := r.ReadBytes(384)

	if deps.Clan != nil {
		deps.Clan.UploadEmblem(sess, player, emblemData)
	}
}

// HandleEmblemDownload 處理 C_ALT_ATTACK / C_EMBLEM_DOWNLOAD (opcode 72) — 下載盟徽。
// 封包：[D emblemId]
func HandleEmblemDownload(sess *net.Session, r *packet.Reader, deps *Deps) {
	emblemID := r.ReadD()

	if deps.Clan != nil {
		deps.Clan.DownloadEmblem(sess, emblemID)
	}
}

// ==================== 封包建構（enterworld.go 等需要） ====================

// sendClanName 發送 S_OPCODE_CLANNAME (72) — 更新血盟名稱顯示。
// join=true → flag 0x0a (啟用), join=false → flag 0x0b (離開)
func sendClanName(sess *net.Session, objID int32, clanName string, clanID int32, join bool) {
	w := packet.NewWriterWithOpcode(packet.S_OPCODE_CLANNAME)
	w.WriteD(objID)
	w.WriteS(clanName)
	w.WriteD(0)
	w.WriteC(0)
	if join {
		w.WriteC(0x0a)
		w.WriteD(0)
	} else {
		w.WriteC(0x0b)
		w.WriteD(clanID)
	}
	sess.Send(w.Bytes())
}

// sendPledgeEmblemStatus 發送 S_PacketBox(173) — 盟徽狀態通知。
// Eddy 只有值 1 寫開啟；其他值在補滿 8 byte 後與關閉相同。
func sendPledgeEmblemStatus(sess *net.Session, emblemStatus int) {
	w := packet.NewWriterWithOpcode(packet.S_OPCODE_EVENT)
	w.WriteC(173)
	w.WriteC(1)
	if emblemStatus == 1 {
		w.WriteC(1)
	} else {
		w.WriteC(0)
	}
	w.WriteD(0)
	sess.Send(w.Bytes())
}

// sendClanAttention 發送 S_OPCODE_CLANATTENTION (200) — 血盟狀態通知。
func sendClanAttention(sess *net.Session) {
	w := packet.NewWriterWithOpcode(packet.S_OPCODE_CLANATTENTION)
	w.WriteD(2)
	sess.Send(w.Bytes())
}

// ==================== 匯出包裝器（供 system 套件使用） ====================

// SendClanName 匯出 sendClanName。
func SendClanName(sess *net.Session, objID int32, clanName string, clanID int32, join bool) {
	sendClanName(sess, objID, clanName, clanID, join)
}

// SendPledgeEmblemStatus 匯出 sendPledgeEmblemStatus。
func SendPledgeEmblemStatus(sess *net.Session, emblemStatus int) {
	sendPledgeEmblemStatus(sess, emblemStatus)
}

// SendClanAttention 匯出 sendClanAttention。
func SendClanAttention(sess *net.Session) {
	sendClanAttention(sess)
}
