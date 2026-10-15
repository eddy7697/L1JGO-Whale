package persist

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/l1jgo/server/internal/world"
)

// AuctionGold 是線上角色在遊戲迴圈內計算好的結算後金幣快照。
// DB 的背包可能尚未自動存檔，不能以 DB 的舊數量代替線上數量。
type AuctionGold struct {
	ObjectID int32
	Count    int32
	// Online gold changes must save the entire owned inventory, including trade
	// reservations, and checkpoint its WAL sides in the same transaction.
	Inventory    *world.Inventory
	Equipment    *world.Equipment
	ReservedGold int32
}

type AuctionSettlement struct {
	Entry      AuctionEntry
	Now        time.Time
	Deadline   time.Time    // 無人得標延期，或結標後新稅期
	SellerGold *AuctionGold // nil = 原屋主離線
}

type AuctionSettlementResult struct {
	ClanHouses map[int32]int32 // 已提交的 clan_id → has_house
}

// AuctionBid 包含遊戲迴圈中驗證後的扣款及退款快照。
type AuctionBid struct {
	Entry        AuctionEntry
	Now          time.Time
	Amount       int64
	BidderID     int32
	BidderName   string
	BidderGold   AuctionGold
	PreviousGold *AuctionGold // nil = 前一競標者離線
}

// Bid 同時保存新競標、扣款及前一競標者退款；失敗不得先退錢。
func (r *AuctionRepo) Bid(ctx context.Context, req AuctionBid) error {
	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var price int64
	var bidder int32
	var deadline time.Time
	if err = tx.QueryRow(ctx, `SELECT price,bidder_id,deadline FROM auction_board WHERE house_id=$1 FOR UPDATE`, req.Entry.HouseID).Scan(&price, &bidder, &deadline); err != nil {
		return err
	}
	if price != req.Entry.Price || bidder != req.Entry.BidderID || !deadline.Equal(req.Entry.Deadline) || req.Now.After(deadline) || req.BidderID == bidder || req.Amount < price || (bidder != 0 && req.Amount == price) || req.Amount <= 0 || req.Amount > 2_000_000_000 {
		return errors.New("invalid or stale auction bid")
	}
	if err = saveAuctionInventory(ctx, tx, req.BidderID, req.BidderGold); err != nil {
		return err
	}
	if bidder != 0 {
		if req.PreviousGold != nil {
			err = saveAuctionInventory(ctx, tx, bidder, *req.PreviousGold)
		} else {
			err = creditAuctionGold(ctx, tx, bidder, price)
		}
		if err != nil {
			return err
		}
	}
	if _, err = tx.Exec(ctx, `UPDATE auction_board SET price=$1,bidder=$2,bidder_id=$3 WHERE house_id=$4`, req.Amount, req.BidderName, req.BidderID, req.Entry.HouseID); err != nil {
		return err
	}
	return commitEconomyTx(ctx, tx)
}

// Settle 把結標的金幣、血盟所有權、稅期和公告刪除放在同一交易。
// 鎖定並核對公告快照；失敗、重複呼叫或已被更新時不能再次發錢。
func (r *AuctionRepo) Settle(ctx context.Context, req AuctionSettlement) (AuctionSettlementResult, error) {
	result := AuctionSettlementResult{ClanHouses: make(map[int32]int32)}
	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return result, err
	}
	defer tx.Rollback(ctx)
	e := req.Entry
	var price int64
	var owner, bidder int32
	var deadline time.Time
	err = tx.QueryRow(ctx, `SELECT price, old_owner_id, bidder_id, deadline FROM auction_board WHERE house_id=$1 FOR UPDATE`, e.HouseID).Scan(&price, &owner, &bidder, &deadline)
	if err != nil {
		return result, err
	}
	if price != e.Price || owner != e.OldOwnerID || bidder != e.BidderID || !deadline.Equal(e.Deadline) || !req.Now.After(deadline) {
		return result, errors.New("auction changed or not expired")
	}
	if price < 0 || price > 2_000_000_000 {
		return result, errors.New("invalid auction price")
	}
	if owner == 0 && bidder == 0 {
		_, err = tx.Exec(ctx, `UPDATE auction_board SET deadline=$1 WHERE house_id=$2`, req.Deadline, e.HouseID)
		if err != nil {
			return result, err
		}
		return result, commitEconomyTx(ctx, tx)
	}
	if owner != 0 && bidder != 0 {
		if req.SellerGold != nil {
			if err = saveAuctionInventory(ctx, tx, owner, *req.SellerGold); err != nil {
				return result, err
			}
		} else if err = creditAuctionGold(ctx, tx, owner, price*9/10); err != nil {
			return result, err
		}
	}
	if bidder != 0 {
		// Java 依盟主 ID 遍歷所有血盟，與盟主是否在線無關。
		// 缺少有效買方時保留公告等待修復，不吞掉金幣或把房子變成無主。
		var winner int32
		if err = tx.QueryRow(ctx, `SELECT clan_id FROM clans WHERE leader_id=$1 ORDER BY clan_id LIMIT 1 FOR UPDATE`, bidder).Scan(&winner); err != nil {
			return result, fmt.Errorf("auction winner has no clan: %w", err)
		}
		rows, err := tx.Query(ctx, `UPDATE clans SET has_house=0 WHERE has_house=$1 RETURNING clan_id`, e.HouseID)
		if err != nil {
			return result, err
		}
		for rows.Next() {
			var id int32
			if err = rows.Scan(&id); err != nil {
				rows.Close()
				return result, err
			}
			result.ClanHouses[id] = 0
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return result, err
		}
		if _, err = tx.Exec(ctx, `UPDATE clans SET has_house=$1 WHERE clan_id=$2`, e.HouseID, winner); err != nil {
			return result, err
		}
		result.ClanHouses[winner] = e.HouseID
	}
	// Go 以 auction_board 是否存在表示 onSale；刪除公告即清除出售狀態。
	if _, err = tx.Exec(ctx, `UPDATE houses SET tax_deadline=$1 WHERE house_id=$2`, req.Deadline, e.HouseID); err != nil {
		return result, err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM auction_board WHERE house_id=$1`, e.HouseID); err != nil {
		return result, err
	}
	return result, commitEconomyTx(ctx, tx)
}

func saveAuctionInventory(ctx context.Context, tx pgx.Tx, charID int32, gold AuctionGold) error {
	if gold.Inventory == nil || gold.ReservedGold < 0 || gold.Count < 0 || int64(gold.Count)+int64(gold.ReservedGold) > math.MaxInt32 {
		return errors.New("missing or invalid complete auction inventory")
	}
	if err := saveInventoryTx(ctx, tx, charID, gold.Inventory, gold.Equipment); err != nil {
		return err
	}
	gold.Count += gold.ReservedGold
	return replaceAuctionGold(ctx, tx, charID, gold)
}

// Only offline credits may update gold without a complete online inventory.
func replaceAuctionGold(ctx context.Context, tx pgx.Tx, charID int32, gold AuctionGold) error {
	if gold.ObjectID <= 0 || gold.Count < 0 {
		return errors.New("invalid auction gold snapshot")
	}
	if _, err := tx.Exec(ctx, `DELETE FROM character_items WHERE char_id=$1 AND item_id=$2`, charID, world.AdenaItemID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO character_items(char_id,item_id,count,obj_id) VALUES($1,$2,$3,$4)`, charID, world.AdenaItemID, gold.Count, gold.ObjectID)
	return err
}

// 金幣是 character_items 的物品 40308；characters 沒有 adena 欄位。
func creditAuctionGold(ctx context.Context, tx pgx.Tx, charID int32, amount int64) error {
	if amount < 0 || amount > math.MaxInt32 {
		return errors.New("invalid auction refund")
	}
	var total int64
	var objectID int32
	if err := tx.QueryRow(ctx, `SELECT COALESCE(SUM(count),0), COALESCE(MIN(NULLIF(obj_id,0)),0) FROM character_items WHERE char_id=$1 AND item_id=$2`, charID, world.AdenaItemID).Scan(&total, &objectID); err != nil {
		return err
	}
	if total < 0 || total+amount > math.MaxInt32 {
		return errors.New("auction refund exceeds gold capacity")
	}
	if objectID == 0 {
		objectID = world.NextItemObjID()
	}
	return replaceAuctionGold(ctx, tx, charID, AuctionGold{ObjectID: objectID, Count: int32(total + amount)})
}
