package persist

import (
	"context"
	"fmt"
	"time"
)

// HouseTaxPayment carries the live inventory snapshot; unsaved online gold must
// not be replaced by a deduction from an older database balance.
type HouseTaxPayment struct {
	HouseID, ClanID, CharID    int32
	PreviousDeadline, Deadline time.Time
	Gold                       AuctionGold
}

// PayTax commits the charge and deadline together. The deadline comparison also
// prevents a duplicate request from charging twice after another renewal.
func (r *HouseRepo) PayTax(ctx context.Context, req HouseTaxPayment) error {
	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var houseID int32
	if err = tx.QueryRow(ctx, `SELECT has_house FROM clans WHERE clan_id=$1 FOR UPDATE`, req.ClanID).Scan(&houseID); err != nil {
		return err
	}
	if houseID != req.HouseID || houseID == 0 {
		return fmt.Errorf("house ownership changed")
	}
	var deadline time.Time
	if err = tx.QueryRow(ctx, `SELECT tax_deadline FROM houses WHERE house_id=$1 FOR UPDATE`, req.HouseID).Scan(&deadline); err != nil {
		return err
	}
	if !deadline.Equal(req.PreviousDeadline) || !req.Deadline.After(deadline) {
		return fmt.Errorf("house tax deadline changed")
	}
	if err = saveAuctionInventory(ctx, tx, req.CharID, req.Gold); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE houses SET tax_deadline=$1 WHERE house_id=$2`, req.Deadline, req.HouseID); err != nil {
		return err
	}
	return commitEconomyTx(ctx, tx)
}

type HouseTaxForeclosure struct {
	HouseID                           int32
	Now, AuctionDeadline, TaxDeadline time.Time
}

type HouseTaxForeclosureResult struct {
	Entry   *AuctionEntry // nil when the house is no longer eligible
	ClanIDs []int32
}

// Foreclose atomically lists an overdue house and clears every former owner.
// Existing auctions are never overwritten (including bids already paid).
// The game loop serializes this with auction settlement and voluntary sales;
// an unexpected external insertion fails the plain INSERT and rolls back.
func (r *HouseRepo) Foreclose(ctx context.Context, req HouseTaxForeclosure) (HouseTaxForeclosureResult, error) {
	var result HouseTaxForeclosureResult
	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return result, err
	}
	defer tx.Rollback(ctx)
	// Match PayTax's clan-before-house lock order.
	rows, err := tx.Query(ctx, `SELECT clan_id FROM clans WHERE has_house=$1 ORDER BY clan_id FOR UPDATE`, req.HouseID)
	if err != nil {
		return result, err
	}
	for rows.Next() {
		var id int32
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return result, err
		}
		result.ClanIDs = append(result.ClanIDs, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return result, err
	}
	entry := AuctionEntry{HouseID: req.HouseID, Price: 100000, Deadline: req.AuctionDeadline}
	var deadline time.Time
	if err = tx.QueryRow(ctx, `SELECT house_name, house_area, location, tax_deadline FROM houses WHERE house_id=$1 FOR UPDATE`, req.HouseID).Scan(&entry.HouseName, &entry.HouseArea, &entry.Location, &deadline); err != nil {
		return result, err
	}
	var onSale bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM auction_board WHERE house_id=$1)`, req.HouseID).Scan(&onSale); err != nil {
		return result, err
	}
	if onSale || !deadline.Before(req.Now) {
		return HouseTaxForeclosureResult{}, nil
	}
	if !req.AuctionDeadline.After(req.Now) || !req.TaxDeadline.After(req.AuctionDeadline) {
		return result, fmt.Errorf("invalid foreclosure deadlines")
	}
	if _, err = tx.Exec(ctx, `INSERT INTO auction_board(house_id,house_name,house_area,deadline,price,location,old_owner,old_owner_id,bidder,bidder_id)
		VALUES($1,$2,$3,$4,100000,$5,'',0,'',0)`, entry.HouseID, entry.HouseName, entry.HouseArea, entry.Deadline, entry.Location); err != nil {
		return result, err
	}
	// Java calls setPurchaseBasement(true), despite its contradictory comment.
	if _, err = tx.Exec(ctx, `UPDATE houses SET tax_deadline=$1,is_purchase_basement=true WHERE house_id=$2`, req.TaxDeadline, req.HouseID); err != nil {
		return result, err
	}
	if _, err = tx.Exec(ctx, `UPDATE clans SET has_house=0 WHERE has_house=$1`, req.HouseID); err != nil {
		return result, err
	}
	if err = commitEconomyTx(ctx, tx); err != nil {
		return result, err
	}
	result.Entry = &entry
	return result, nil
}
