package handler

import (
	"strconv"
	"time"

	"github.com/l1jgo/server/internal/net"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

// --- 盟屋稅：管家 NPC 動作 pay / payfee / expel / rem ---
// Java: C_NPCAction.java（pay / payfee / expel / rem 分支、makeHouseTaxStrings、payFee、expelOtherClan）
// 稅期控制器、持久化與扣款交易由 system 層 HouseTaxManager 負責，本檔只處理對話與封包。

// HouseTaxPayResult 為 HouseTaxManager.PayTax 的結果。
type HouseTaxPayResult int

const (
	// HouseTaxPayFailed 系統層失敗（找不到屋、持久化錯誤等），由 handler 關窗。
	HouseTaxPayFailed HouseTaxPayResult = iota
	// HouseTaxPayExempt 剩餘租期 ≥ 一半，免繳（Java payFee 直接 return true）。
	HouseTaxPayExempt
	// HouseTaxPayPaid 已扣 2000 金幣並延長稅期。
	HouseTaxPayPaid
	// HouseTaxPayNotEnoughAdena 金幣不足（Java 送 S_ServerMessage 189）。
	HouseTaxPayNotEnoughAdena
)

// HouseTaxManager 盟屋稅服務介面，由 system 層實作（含可注入時鐘與持久化）。
type HouseTaxManager interface {
	// TaxDeadline 回傳盟屋目前稅期；屋不存在時 ok=false。讀取持久化最新值，不保證快取。
	TaxDeadline(houseID int32) (time.Time, bool)
	// PayTax 執行 Java payFee：免繳判定、2000 金幣檢查與扣除、稅期延長與持久化。
	// 呼叫端已確認玩家血盟擁有 houseID 且管家相符。
	PayTax(player *world.PlayerInfo, houseID int32) HouseTaxPayResult
}

// houseTaxFee 為管家頁面顯示的租金（Java 固定字串 "2000"）。
const houseTaxFee = "2000"

// ownedHouseByKeeper 回傳玩家血盟擁有且管家為 npcID 的 houseID；不符合回 0。
// Java 各分支共用的條件：clan != null → houseId != 0 → npcId == house.keeperId。
func ownedHouseByKeeper(player *world.PlayerInfo, npcID int32, deps *Deps) int32 {
	if player.ClanID == 0 || deps.Houses == nil {
		return 0
	}
	clan := deps.World.Clans.GetClan(player.ClanID)
	if clan == nil || clan.HasHouse == 0 {
		return 0
	}
	houseLoc := deps.Houses.GetByKeeper(npcID)
	if houseLoc == nil || houseLoc.HouseID != clan.HasHouse {
		return 0
	}
	return clan.HasHouse
}

// keeperNpcName 取得管家 NPC 模板名稱（Java npc.getNpcTemplate().get_name()）。
func keeperNpcName(npcID int32, deps *Deps) string {
	if deps.Npcs == nil {
		return ""
	}
	if tmpl := deps.Npcs.Get(npcID); tmpl != nil {
		return tmpl.Name
	}
	return ""
}

// makeHouseTaxStrings 組裝 agpay 頁面參數（Java: C_NPCAction.makeHouseTaxStrings）。
// 預設 {管家名, "2000", "1", "1", "00"}；玩家血盟擁有此管家的屋時改為真實稅期的月／日／時。
func makeHouseTaxStrings(player *world.PlayerInfo, npcID int32, deps *Deps) []string {
	name := keeperNpcName(npcID, deps)
	result := []string{name, houseTaxFee, "1", "1", "00"}
	houseID := ownedHouseByKeeper(player, npcID, deps)
	if houseID == 0 || deps.HouseTax == nil {
		return result
	}
	deadline, ok := deps.HouseTax.TaxDeadline(houseID)
	if !ok {
		return result
	}
	return []string{
		name,
		houseTaxFee,
		strconv.Itoa(int(deadline.Month())),
		strconv.Itoa(deadline.Day()),
		strconv.Itoa(deadline.Hour()),
	}
}

// handleHousePay 處理「繳稅說明」動作（Java: "pay" → htmlid "agpay"）。
// Java 對任何點管家的玩家都送 agpay，非所有者只拿到預設參數。
func handleHousePay(sess *net.Session, player *world.PlayerInfo, npcObjID int32, npcID int32, deps *Deps) bool {
	sendHypertextWithData(sess, npcObjID, "agpay", makeHouseTaxStrings(player, npcID, deps))
	return true
}

// handleHousePayFee 處理「繳稅」動作（Java: "payfee" → payFee()）。
// Java 先設 htmldata={管家名,"2000"}、htmlid=""，payFee 成功才改為 "agpayfee"；
// 最後 htmlid != null 一律送 S_NPCTalkReturn，因此失敗分支送 htmlid "" 的關窗封包（仍帶資料）。
// 免繳或已繳：agpayfee；金幣不足：189 再關窗；非所有者、管家不符或系統失敗：只關窗。
func handleHousePayFee(sess *net.Session, player *world.PlayerInfo, npcObjID int32, npcID int32, deps *Deps) bool {
	htmlData := []string{keeperNpcName(npcID, deps), houseTaxFee}
	htmlID := ""
	if houseID := ownedHouseByKeeper(player, npcID, deps); houseID != 0 && deps.HouseTax != nil {
		switch deps.HouseTax.PayTax(player, houseID) {
		case HouseTaxPayExempt, HouseTaxPayPaid:
			htmlID = "agpayfee"
		case HouseTaxPayNotEnoughAdena:
			SendServerMessage(sess, 189) // 金幣不足
		default:
			// HouseTaxPayFailed：等同 Java payFee 回 false，只關窗
		}
	}
	sendHypertextWithData(sess, npcObjID, htmlID, htmlData)
	return true
}

// handleHouseExpel 處理「驅逐外人」動作（Java: "expel" → expelOtherClan）。
// Java 不檢查施令者身分或血盟：依管家找屋，把屋範圍內（含地下室地圖）所有
// clanId 不同於施令者的玩家傳送到該屋 tel0（倉庫）座標。
// 施令者 clanId=0 時，其他 clanId=0 的玩家與 Java 一樣不被驅逐（0 != 0 為 false）。
// Java 明設 htmlid=""，結尾一律送 S_NPCTalkReturn 關窗（無資料）。
func handleHouseExpel(sess *net.Session, player *world.PlayerInfo, npcObjID int32, npcID int32, deps *Deps) bool {
	defer sendHypertext(sess, npcObjID, "")
	if deps.Houses == nil {
		return true
	}
	houseLoc := deps.Houses.GetByKeeper(npcID)
	if houseLoc == nil {
		return true
	}
	x, y, mapID := getHouseTeleportLoc(houseLoc.HouseID, 0)
	if x == 0 && y == 0 {
		return true
	}

	// 先收集再傳送：傳送會變動玩家索引，不在 AllPlayers 迭代中直接操作。
	var targets []*world.PlayerInfo
	deps.World.AllPlayers(func(p *world.PlayerInfo) {
		if p.ClanID == player.ClanID {
			return
		}
		if !houseLoc.IsInBounds(p.X, p.Y, p.MapID) {
			return
		}
		targets = append(targets, p)
	})
	for _, p := range targets {
		if p.Session == nil {
			continue
		}
		teleportPlayer(p.Session, p, x, y, mapID, 5, deps)
		if deps.Log != nil {
			deps.Log.Info("盟屋驅逐外人",
				zap.Int32("houseID", houseLoc.HouseID),
				zap.String("by", player.Name),
				zap.String("target", p.Name))
		}
	}
	return true
}

// handleHouseRem 處理「移除家具」動作（Java: "rem" 分支為空）。
// Java 該分支不設 htmlid（維持初始 null），結尾不送任何封包；刻意不實作家具移除。
func handleHouseRem() bool {
	return true
}
