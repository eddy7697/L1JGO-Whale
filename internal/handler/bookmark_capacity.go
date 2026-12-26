package handler

import (
	"context"
	"fmt"
	"time"

	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/net"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/persist"
	"github.com/l1jgo/server/internal/world"
)

const bookmarkExpandPrice int32 = 40000

// bookmarkLimit 對應 Eddy BookmarkCapacity.limit。沒讀到合法容量時，新增書籤仍用 50。
func bookmarkLimit(player *world.PlayerInfo) int {
	if player == nil || !persist.ValidBookmarkCapacity(player.BookmarkCapacity) {
		return maxBookmarks
	}
	return player.BookmarkCapacity
}

func sendBookmarkCapacityOnLogin(sess *net.Session, player *world.PlayerInfo) {
	if player == nil || !persist.ValidBookmarkCapacity(player.BookmarkCapacity) {
		SendSystemMessage(sess, "無法讀取記憶空間，暫停擴展，請稍後重新登入。")
		return
	}
	sendBookmarkCapacity(sess, player.BookmarkCapacity)
}

func sendBookmarkCapacity(sess *net.Session, capacity int) {
	w := packet.NewWriterWithOpcode(packet.S_OPCODE_EVENT)
	w.WriteC(245)
	w.WriteC(1)
	w.WriteC(byte(capacity))
	sess.Send(w.Bytes())
}

// expandBookmarkCapacity 處理 C_NPCAction 的 bmexpand。動作必須正好是目前容量。
func expandBookmarkCapacity(sess *net.Session, player *world.PlayerInfo, action string, deps *Deps) {
	errText := purchaseBookmarkCapacity(sess, player, action, deps)
	if persist.ValidBookmarkCapacity(player.BookmarkCapacity) {
		sendBookmarkCapacity(sess, player.BookmarkCapacity)
	}
	if errText != "" {
		SendSystemMessage(sess, errText)
	}
}

func purchaseBookmarkCapacity(sess *net.Session, player *world.PlayerInfo, action string, deps *Deps) string {
	before := player.BookmarkCapacity
	if !persist.ValidBookmarkCapacity(before) {
		return "無法讀取記憶空間，請重新登入。"
	}
	if action != fmt.Sprintf("bmexpand %d", before) {
		return "記憶空間已變更，請重新確認。"
	}
	if before >= persist.BookmarkCapacityMax {
		return "不可再擴充記憶空間了。"
	}
	if bookmarkExpandBlocked(player) {
		return "目前無法擴展記憶空間。"
	}
	var items *data.ItemTable
	if deps != nil {
		items = deps.Items
	}
	payments, ok := planBookmarkGold(player, bookmarkExpandPrice, items)
	if !ok {
		return "可用金幣不足。"
	}
	next := before + persist.BookmarkCapacityStep
	if deps != nil && deps.CharRepo != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		applied, err := deps.CharRepo.CompareAndSwapBookmarkCapacity(ctx, player.CharID, before, next)
		if err != nil {
			return "未能擴展記憶空間，請稍後重試。"
		}
		if !applied {
			stored, readErr := deps.CharRepo.LoadBookmarkCapacity(ctx, player.CharID)
			if readErr != nil || !persist.ValidBookmarkCapacity(stored) {
				return "未能擴展記憶空間，請稍後重試。"
			}
			player.BookmarkCapacity = stored
			return "記憶空間已變更，請重新確認。"
		}
	}
	applyBookmarkGold(sess, player, payments)
	player.BookmarkCapacity = next
	player.Dirty = true
	return ""
}

// bookmarkExpandBlocked 對應 Eddy 的死亡、擺攤與交易限制。
// Go 沒有幽靈狀態；個人商店交易進行中用 ShopTradingLocked。
func bookmarkExpandBlocked(player *world.PlayerInfo) bool {
	return player.Dead || player.PrivateShop || player.ShopTradingLocked || player.TradePartnerID != 0
}

type bookmarkDebit struct {
	item *world.InvItem
	take int32
}

func planBookmarkGold(player *world.PlayerInfo, price int32, items *data.ItemTable) ([]bookmarkDebit, bool) {
	if player == nil || player.Inv == nil || price <= 0 {
		return nil, false
	}
	remaining := price
	var payments []bookmarkDebit
	for _, gold := range player.Inv.Items {
		if !bookmarkGoldUsable(gold, items) {
			continue
		}
		take := gold.Count
		if take > remaining {
			take = remaining
		}
		payments = append(payments, bookmarkDebit{item: gold, take: take})
		remaining -= take
		if remaining == 0 {
			return payments, true
		}
	}
	return nil, false
}

func bookmarkGoldUsable(gold *world.InvItem, items *data.ItemTable) bool {
	if gold == nil || gold.ItemID != world.AdenaItemID || gold.Count <= 0 || gold.Equipped || !gold.Stackable || gold.EnchantLvl != 0 {
		return false
	}
	if items != nil {
		if info := items.Get(gold.ItemID); info != nil && int(gold.Bless) != info.Bless {
			return false
		}
	}
	return true
}

func applyBookmarkGold(sess *net.Session, player *world.PlayerInfo, payments []bookmarkDebit) {
	for _, payment := range payments {
		if player.Inv.RemoveItem(payment.item.ObjectID, payment.take) {
			SendRemoveInventoryItem(sess, payment.item.ObjectID)
		} else {
			SendItemCountUpdate(sess, payment.item)
		}
	}
	SendWeightUpdate(sess, player)
	player.Dirty = true
}
