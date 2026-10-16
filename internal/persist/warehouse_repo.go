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

// WarehouseItem represents a single item stored in the warehouse.
type WarehouseItem struct {
	ID               int32
	AccountName      string
	CharName         string
	WhType           int16 // 3=personal, 4=elf, 5=clan, 6=character
	ItemObjID        int32
	ItemID           int32
	Count            int32
	EnchantLvl       int16
	Bless            int16
	Identified       bool
	ChargeCount      int16
	Durability       int16
	AttrEnchantKind  int16
	AttrEnchantLevel int16
	InnKeyID         int32
	InnNpcID         int32
	InnHall          bool
	InnDueTime       int64
	LastUsedAt       int64
	Accessory        world.AccessoryBonus // 飾品強化累積加成（acc_* 欄位）
}

type WarehouseRepo struct {
	db *DB
	// Opt-in bounded phase names and durations; configured before serving requests.
	ObserveTransferPhase InventoryPhaseObserver
}

func NewWarehouseRepo(db *DB) *WarehouseRepo {
	return &WarehouseRepo{db: db}
}

// Load returns all warehouse items for an account + warehouse type.
func (r *WarehouseRepo) Load(ctx context.Context, accountName string, whType int16) ([]WarehouseItem, error) {
	rows, err := r.db.Pool.Query(ctx,
		`SELECT id, account_name, char_name, wh_type, item_id, count, enchant_lvl, bless, identified,
			item_obj_id, charge_count, durability, attr_enchant_kind, attr_enchant_level,
			inn_key_id, inn_npc_id, inn_hall, inn_due_time, last_used_at,
			acc_add_hp, acc_add_mp, acc_hpr, acc_mpr, acc_add_sp, acc_m_def, acc_earth_mr, acc_fire_mr, acc_water_mr, acc_wind_mr
		 FROM warehouse_items WHERE account_name = $1 AND wh_type = $2`, accountName, whType,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []WarehouseItem
	for rows.Next() {
		var it WarehouseItem
		if err := rows.Scan(
			&it.ID, &it.AccountName, &it.CharName, &it.WhType,
			&it.ItemID, &it.Count, &it.EnchantLvl, &it.Bless, &it.Identified,
			&it.ItemObjID, &it.ChargeCount, &it.Durability, &it.AttrEnchantKind, &it.AttrEnchantLevel,
			&it.InnKeyID, &it.InnNpcID, &it.InnHall, &it.InnDueTime, &it.LastUsedAt,
			&it.Accessory.AddHP, &it.Accessory.AddMP, &it.Accessory.HPR, &it.Accessory.MPR, &it.Accessory.AddSP, &it.Accessory.MDef, &it.Accessory.EarthMr, &it.Accessory.FireMr, &it.Accessory.WaterMr, &it.Accessory.WindMr,
		); err != nil {
			return nil, err
		}
		result = append(result, it)
	}
	return result, rows.Err()
}

// Deposit inserts a new item into the warehouse.
func (r *WarehouseRepo) Deposit(ctx context.Context, item WarehouseItem) (int32, error) {
	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	id, err := insertWarehouseItemTx(ctx, tx, item)
	if err != nil {
		return 0, err
	}
	return id, tx.Commit(ctx)
}

// AddToStack increases the count of a stackable warehouse item.
func (r *WarehouseRepo) AddToStack(ctx context.Context, whItemID int32, addCount int32) error {
	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := addToWarehouseStackTx(ctx, tx, WarehouseStackChange{ID: whItemID, Count: addCount}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Withdraw removes a warehouse item or decrements count for stackable.
// Returns true if fully removed.
func (r *WarehouseRepo) Withdraw(ctx context.Context, whItemID int32, count int32) (bool, error) {
	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	fullyRemoved, err := withdrawFromWarehouseTx(ctx, tx, WarehouseStackChange{ID: whItemID, Count: count})
	if err != nil {
		return false, err
	}
	return fullyRemoved, tx.Commit(ctx)
}

// ErrWarehouseCountMismatch means the live warehouse rows no longer match the
// caller's cached view (another clan member moved the stack, or the row is gone).
// The whole transfer is rolled back; the caller must reload its cache.
var ErrWarehouseCountMismatch = errors.New("warehouse row count does not match cached view")

// WarehouseStackChange adds to or removes from one warehouse_items row.
type WarehouseStackChange struct {
	ID    int32
	Count int32
}

// WarehouseTransfer is one deposit or withdraw packet applied as a single
// transaction together with the player's COMPLETE post-transfer inventory.
// Java saves the inventory right after a deposit for the same reason
// (C_Result: 強制儲存一次身上道具, 避免物品複製); without it a crash leaves
// the item both in warehouse_items and in the last character_items save.
type WarehouseTransfer struct {
	CharID      int32
	Inventory   *world.Inventory // post-transfer snapshot, including trade escrow (InventoryForSave)
	Equipment   *world.Equipment
	Deposits    []WarehouseItem
	StackAdds   []WarehouseStackChange
	Withdrawals []WarehouseStackChange
}

// WarehouseTransferResult reports generated row IDs and which withdrawals emptied their row.
type WarehouseTransferResult struct {
	DepositIDs   []int32
	FullyRemoved []bool
}

// ApplyTransfer commits warehouse row changes, the inventory snapshot and the
// player's WAL acknowledgement atomically. Withdrawals that exceed the stored
// count fail with ErrWarehouseCountMismatch and nothing is written.
func (r *WarehouseRepo) ApplyTransfer(ctx context.Context, req WarehouseTransfer) (WarehouseTransferResult, error) {
	var result WarehouseTransferResult
	if req.CharID <= 0 || req.Inventory == nil {
		return result, errors.New("warehouse transfer requires a character and its complete inventory")
	}
	if len(req.Deposits)+len(req.StackAdds)+len(req.Withdrawals) == 0 {
		return result, errors.New("empty warehouse transfer")
	}
	for _, d := range req.Deposits {
		if d.Count <= 0 {
			return result, fmt.Errorf("invalid warehouse deposit count %d", d.Count)
		}
	}
	for _, c := range append(append([]WarehouseStackChange{}, req.StackAdds...), req.Withdrawals...) {
		if c.ID <= 0 || c.Count <= 0 {
			return result, fmt.Errorf("invalid warehouse stack change %+v", c)
		}
	}

	observer := r.ObserveTransferPhase
	if observer != nil {
		started := time.Now()
		defer func() { observer("warehouse.transfer.total", time.Since(started)) }()
	}
	var tx pgx.Tx
	if err := observeInventoryPhase(observer, "warehouse.transfer.begin", func() error {
		var err error
		tx, err = r.db.Pool.Begin(ctx)
		return err
	}); err != nil {
		return result, err
	}
	defer tx.Rollback(ctx)

	result.DepositIDs = make([]int32, 0, len(req.Deposits))
	for _, d := range req.Deposits {
		var id int32
		if err := observeInventoryPhase(observer, "warehouse.transfer.deposit", func() error {
			var err error
			id, err = insertWarehouseItemTx(ctx, tx, d)
			return err
		}); err != nil {
			return WarehouseTransferResult{}, err
		}
		result.DepositIDs = append(result.DepositIDs, id)
	}
	for _, c := range req.StackAdds {
		if err := observeInventoryPhase(observer, "warehouse.transfer.stack", func() error {
			return addToWarehouseStackTx(ctx, tx, c)
		}); err != nil {
			return WarehouseTransferResult{}, err
		}
	}
	result.FullyRemoved = make([]bool, 0, len(req.Withdrawals))
	for _, c := range req.Withdrawals {
		var removed bool
		if err := observeInventoryPhase(observer, "warehouse.transfer.withdraw", func() error {
			var err error
			removed, err = withdrawFromWarehouseTx(ctx, tx, c)
			return err
		}); err != nil {
			return WarehouseTransferResult{}, err
		}
		result.FullyRemoved = append(result.FullyRemoved, removed)
	}
	if err := saveInventoryTxObserved(ctx, tx, req.CharID, req.Inventory, req.Equipment, observer, "warehouse.transfer.inventory"); err != nil {
		return WarehouseTransferResult{}, err
	}
	if err := observeInventoryPhase(observer, "warehouse.transfer.commit", func() error {
		return commitEconomyTx(ctx, tx)
	}); err != nil {
		return WarehouseTransferResult{}, err
	}
	return result, nil
}

func insertWarehouseItemTx(ctx context.Context, tx pgx.Tx, item WarehouseItem) (int32, error) {
	var id int32
	err := tx.QueryRow(ctx,
		`INSERT INTO warehouse_items (
			account_name, char_name, wh_type, item_id, count, enchant_lvl, bless, identified,
			item_obj_id, charge_count, durability, attr_enchant_kind, attr_enchant_level,
			inn_key_id, inn_npc_id, inn_hall, inn_due_time, last_used_at,
			acc_add_hp, acc_add_mp, acc_hpr, acc_mpr, acc_add_sp, acc_m_def, acc_earth_mr, acc_fire_mr, acc_water_mr, acc_wind_mr
		)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18,
		         $19, $20, $21, $22, $23, $24, $25, $26, $27, $28) RETURNING id`,
		item.AccountName, item.CharName, item.WhType, item.ItemID, item.Count,
		item.EnchantLvl, item.Bless, item.Identified,
		item.ItemObjID, item.ChargeCount, item.Durability, item.AttrEnchantKind, item.AttrEnchantLevel,
		item.InnKeyID, item.InnNpcID, item.InnHall, item.InnDueTime, item.LastUsedAt,
		item.Accessory.AddHP, item.Accessory.AddMP, item.Accessory.HPR, item.Accessory.MPR, item.Accessory.AddSP, item.Accessory.MDef, item.Accessory.EarthMr, item.Accessory.FireMr, item.Accessory.WaterMr, item.Accessory.WindMr,
	).Scan(&id)
	return id, err
}

// addToWarehouseStackTx refuses to overflow the INT column or touch a missing row.
func addToWarehouseStackTx(ctx context.Context, tx pgx.Tx, c WarehouseStackChange) error {
	tag, err := tx.Exec(ctx,
		`UPDATE warehouse_items SET count = count + $1 WHERE id = $2 AND count <= $3::int4 - $1::int4`,
		c.Count, c.ID, int32(math.MaxInt32),
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrWarehouseCountMismatch
	}
	return nil
}

// withdrawFromWarehouseTx only decrements rows that still hold the requested
// count; a stale cache can therefore never mint items from a negative balance.
func withdrawFromWarehouseTx(ctx context.Context, tx pgx.Tx, c WarehouseStackChange) (bool, error) {
	var remaining int32
	err := tx.QueryRow(ctx,
		`UPDATE warehouse_items SET count = count - $1 WHERE id = $2 AND count >= $1 RETURNING count`,
		c.Count, c.ID,
	).Scan(&remaining)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrWarehouseCountMismatch
	}
	if err != nil {
		return false, err
	}
	if remaining <= 0 {
		_, err = tx.Exec(ctx, `DELETE FROM warehouse_items WHERE id = $1`, c.ID)
		return true, err
	}
	return false, nil
}

// LoadByCharName 載入角色專屬倉庫（wh_type=6），以 char_name 為主鍵。
// Java 角色倉庫以 character ID 為鍵，每個角色獨立。
func (r *WarehouseRepo) LoadByCharName(ctx context.Context, charName string, whType int16) ([]WarehouseItem, error) {
	rows, err := r.db.Pool.Query(ctx,
		`SELECT id, account_name, char_name, wh_type, item_id, count, enchant_lvl, bless, identified,
			item_obj_id, charge_count, durability, attr_enchant_kind, attr_enchant_level,
			inn_key_id, inn_npc_id, inn_hall, inn_due_time, last_used_at,
			acc_add_hp, acc_add_mp, acc_hpr, acc_mpr, acc_add_sp, acc_m_def, acc_earth_mr, acc_fire_mr, acc_water_mr, acc_wind_mr
		 FROM warehouse_items WHERE char_name = $1 AND wh_type = $2`, charName, whType,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []WarehouseItem
	for rows.Next() {
		var it WarehouseItem
		if err := rows.Scan(
			&it.ID, &it.AccountName, &it.CharName, &it.WhType,
			&it.ItemID, &it.Count, &it.EnchantLvl, &it.Bless, &it.Identified,
			&it.ItemObjID, &it.ChargeCount, &it.Durability, &it.AttrEnchantKind, &it.AttrEnchantLevel,
			&it.InnKeyID, &it.InnNpcID, &it.InnHall, &it.InnDueTime, &it.LastUsedAt,
			&it.Accessory.AddHP, &it.Accessory.AddMP, &it.Accessory.HPR, &it.Accessory.MPR, &it.Accessory.AddSP, &it.Accessory.MDef, &it.Accessory.EarthMr, &it.Accessory.FireMr, &it.Accessory.WaterMr, &it.Accessory.WindMr,
		); err != nil {
			return nil, err
		}
		result = append(result, it)
	}
	return result, rows.Err()
}

// InsertClanWarehouseHistory 寫入血盟倉庫操作歷史。
// Java: L1DwarfForClanInventory.writeHistory()
// histType: 0=存入, 1=領出
func (r *WarehouseRepo) InsertClanWarehouseHistory(ctx context.Context, clanID int32, charName string, histType int, itemName string, itemCount int32) error {
	_, err := r.db.Pool.Exec(ctx,
		`INSERT INTO clan_warehouse_history (clan_id, char_name, type, item_name, item_count)
		 VALUES ($1, $2, $3, $4, $5)`,
		clanID, charName, histType, itemName, itemCount,
	)
	return err
}

// ClanWarehouseHistoryEntry 是血盟倉庫歷史記錄。
type ClanWarehouseHistoryEntry struct {
	CharName   string
	Type       int // 0=存入, 1=領出
	ItemName   string
	ItemCount  int32
	MinutesAgo int32 // 距今多少分鐘
}

// LoadClanWarehouseHistory 載入血盟倉庫歷史（最近 3 天），並清理過期記錄。
// Java: S_PledgeWarehouseHistory — 自動刪除超過 3 天（259200000ms）的記錄。
func (r *WarehouseRepo) LoadClanWarehouseHistory(ctx context.Context, clanID int32) ([]ClanWarehouseHistoryEntry, error) {
	// 先刪除超過 3 天的記錄
	_, err := r.db.Pool.Exec(ctx,
		`DELETE FROM clan_warehouse_history WHERE clan_id = $1 AND record_time < NOW() - INTERVAL '3 days'`,
		clanID,
	)
	if err != nil {
		return nil, err
	}

	rows, err := r.db.Pool.Query(ctx,
		`SELECT char_name, type, item_name, item_count,
		        EXTRACT(EPOCH FROM (NOW() - record_time))::int / 60 AS minutes_ago
		 FROM clan_warehouse_history WHERE clan_id = $1 ORDER BY id DESC`,
		clanID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []ClanWarehouseHistoryEntry
	for rows.Next() {
		var e ClanWarehouseHistoryEntry
		if err := rows.Scan(&e.CharName, &e.Type, &e.ItemName, &e.ItemCount, &e.MinutesAgo); err != nil {
			return nil, err
		}
		result = append(result, e)
	}
	return result, rows.Err()
}
