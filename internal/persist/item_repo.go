package persist

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/l1jgo/server/internal/world"
)

// ItemRow represents a persisted inventory item.
type ItemRow struct {
	ID               int32
	CharID           int32
	ItemID           int32
	Count            int32
	EnchantLvl       int16
	Bless            int16
	Equipped         bool
	Identified       bool
	EquipSlot        int16
	ObjID            int32                // persisted ObjectID for shortcut bar stability
	Durability       int16                // weapon durability (0=perfect, higher=more damaged, range 0-127)
	AttrEnchantKind  int16                // 元素屬性種類 (0=無, 1=地, 2=火, 4=水, 8=風)
	AttrEnchantLevel int16                // 元素屬性強化階段 (0-5)
	InnKeyID         int32                // 旅館鑰匙 ID（0=非鑰匙）
	InnNpcID         int32                // 旅館 NPC 模板 ID
	InnHall          bool                 // 是否為會議室鑰匙
	InnDueTime       int64                // 租約到期時間（Unix 秒）
	ChargeCount      int16                // 魔杖充能次數
	LastUsedAt       int64                // delay_effect 上次使用時間（Unix 秒）
	Accessory        world.AccessoryBonus // 飾品強化累積加成（acc_* 欄位）
}

type ItemRepo struct {
	db *DB

	// Optional diagnostics owned by the caller's game-loop goroutine.
	// Configure before serving; nil performs no clock reads or reporting.
	ObserveInventoryPhase InventoryPhaseObserver
}

func NewItemRepo(db *DB) *ItemRepo {
	return &ItemRepo{db: db}
}

// LoadByCharID returns all items belonging to a character.
func (r *ItemRepo) LoadByCharID(ctx context.Context, charID int32) ([]ItemRow, error) {
	rows, err := r.db.Pool.Query(ctx,
		`SELECT id, char_id, item_id, count, enchant_lvl, bless, equipped, identified, equip_slot, obj_id,
		        COALESCE(durability, 0),
		        COALESCE(attr_enchant_kind, 0), COALESCE(attr_enchant_level, 0),
		        COALESCE(inn_key_id, 0), COALESCE(inn_npc_id, 0),
		        COALESCE(inn_hall, FALSE), COALESCE(EXTRACT(EPOCH FROM inn_due_time)::BIGINT, 0),
		        COALESCE(charge_count, 0), COALESCE(EXTRACT(EPOCH FROM last_used_at)::BIGINT, 0),
		        acc_add_hp, acc_add_mp, acc_hpr, acc_mpr, acc_add_sp, acc_m_def, acc_earth_mr, acc_fire_mr, acc_water_mr, acc_wind_mr
		 FROM character_items WHERE char_id = $1
		 ORDER BY (sort_order = 0), sort_order, id`, charID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []ItemRow
	for rows.Next() {
		var it ItemRow
		if err := rows.Scan(
			&it.ID, &it.CharID, &it.ItemID, &it.Count,
			&it.EnchantLvl, &it.Bless, &it.Equipped, &it.Identified, &it.EquipSlot,
			&it.ObjID, &it.Durability,
			&it.AttrEnchantKind, &it.AttrEnchantLevel,
			&it.InnKeyID, &it.InnNpcID, &it.InnHall, &it.InnDueTime,
			&it.ChargeCount, &it.LastUsedAt,
			&it.Accessory.AddHP, &it.Accessory.AddMP, &it.Accessory.HPR, &it.Accessory.MPR, &it.Accessory.AddSP, &it.Accessory.MDef, &it.Accessory.EarthMr, &it.Accessory.FireMr, &it.Accessory.WaterMr, &it.Accessory.WindMr,
		); err != nil {
			return nil, err
		}
		result = append(result, it)
	}
	return result, rows.Err()
}

// MaxObjID returns the maximum persisted object ID in inventories and warehouses.
// Used on startup to initialize the ObjectID counter above all persisted values.
func (r *ItemRepo) MaxObjID(ctx context.Context) (int32, error) {
	var maxID int32
	err := r.db.Pool.QueryRow(ctx,
		`SELECT GREATEST(COALESCE((SELECT MAX(obj_id) FROM character_items),0), COALESCE((SELECT MAX(item_obj_id) FROM warehouse_items),0))`,
	).Scan(&maxID)
	return maxID, err
}

// SaveInventory replaces all items for a character (delete + bulk insert).
// Persists item.ObjectID as obj_id for shortcut bar reference stability.
func (r *ItemRepo) SaveInventory(ctx context.Context, charID int32, inv *world.Inventory, equip *world.Equipment) error {
	return r.saveInventories(ctx, false, InventorySnapshot{charID, inv, equip})
}

// InventorySnapshot is a complete proposed inventory, including trade escrow
// when the trade has not completed. All participants commit together.
type InventorySnapshot struct {
	CharID    int32
	Inventory *world.Inventory
	Equipment *world.Equipment
}

// SaveInventoryMutation commits proposed economic state before making it
// visible in the world. An uncertain COMMIT must stop the process, not refund
// an operation which the database might already have accepted.
func (r *ItemRepo) SaveInventoryMutation(ctx context.Context, snapshots ...InventorySnapshot) error {
	return r.saveInventories(ctx, true, snapshots...)
}

func (r *ItemRepo) saveInventories(ctx context.Context, mutation bool, snapshots ...InventorySnapshot) error {
	observer := r.ObserveInventoryPhase
	prefix := "inventory.save"
	if mutation {
		prefix = "inventory.mutation"
	}
	if observer != nil {
		started := time.Now()
		defer func() { observer(prefix+".total", time.Since(started)) }()
	}
	var tx pgx.Tx
	if err := observeInventoryPhase(observer, prefix+".begin", func() error {
		var err error
		tx, err = r.db.Pool.Begin(ctx)
		return err
	}); err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	for _, snapshot := range snapshots {
		if err := saveInventoryTxObserved(ctx, tx, snapshot.CharID, snapshot.Inventory, snapshot.Equipment, observer, prefix); err != nil {
			return err
		}
	}
	return observeInventoryPhase(observer, prefix+".commit", func() error {
		if mutation {
			return commitEconomyTx(ctx, tx)
		}
		return tx.Commit(ctx)
	})
}

// SavePlayerInventoryOnExit must succeed before a character can be loaded
// again. Logging an error and discarding live state would allow stale items
// to be spent again while the receiver retains the completed transfer.
func (r *ItemRepo) SavePlayerInventoryOnExit(ctx context.Context, player *world.PlayerInfo) {
	if err := r.SavePlayerInventory(ctx, player); err != nil {
		panic(&InventoryExitError{CharID: player.CharID, Cause: err})
	}
}

type InventoryExitError struct {
	CharID int32
	Cause  error
}

func (e *InventoryExitError) Error() string {
	return fmt.Sprintf("inventory save failed for exiting character %d; stop before stale reload: %v", e.CharID, e.Cause)
}
func (e *InventoryExitError) UnrecoverableState() bool { return true }

// SavePlayerInventory preserves items held in an unfinished trade as well.
func (r *ItemRepo) SavePlayerInventory(ctx context.Context, player *world.PlayerInfo) error {
	inv, err := player.InventoryForSave()
	if err != nil {
		return err
	}
	return r.SaveInventory(ctx, player.CharID, inv, &player.Equip)
}

// SavePlayerInventoryMutation checkpoints consumed materials before a reward
// is published outside this player's inventory (for example, a ground drop).
func (r *ItemRepo) SavePlayerInventoryMutation(ctx context.Context, player *world.PlayerInfo) error {
	inv, err := player.InventoryForSave()
	if err != nil {
		return err
	}
	return r.SaveInventoryMutation(ctx, InventorySnapshot{CharID: player.CharID, Inventory: inv, Equipment: &player.Equip})
}

// The game loop calls this after all preceding WAL operations have been applied
// to memory. Inventory and acknowledgements commit together, even on disconnect.
func saveInventoryTx(ctx context.Context, tx pgx.Tx, charID int32, inv *world.Inventory, equip *world.Equipment) error {
	return saveInventoryTxObserved(ctx, tx, charID, inv, equip, nil, "")
}

func saveInventoryTxObserved(ctx context.Context, tx pgx.Tx, charID int32, inv *world.Inventory, equip *world.Equipment, observer InventoryPhaseObserver, prefix string) error {
	// Pipeline the replacement on this transaction's connection. Keeping each
	// INSERT unchanged preserves its constraints, triggers and generated IDs,
	// without waiting for a separate network round trip for every item.
	batch := &pgx.Batch{}
	queueInventory(batch, charID, inv, equip)
	// Close consumes every result and reports errors before checkpointing.
	// The connection stays in this transaction; the caller rolls back all
	// participants on any failure.
	if err := observeInventoryPhase(observer, prefix+".batch", func() error {
		return tx.SendBatch(ctx, batch).Close()
	}); err != nil {
		return err
	}
	return observeInventoryPhase(observer, prefix+".checkpoint", func() error {
		return checkpointInventoryWAL(ctx, tx, charID)
	})
}

func queueInventory(batch *pgx.Batch, charID int32, inv *world.Inventory, equip *world.Equipment) {
	batch.Queue(`DELETE FROM character_items WHERE char_id = $1`, charID)

	// Insert current inventory with persisted ObjectID
	for i, item := range inv.Items {
		equipSlot := int16(0)
		if item.Equipped && equip != nil {
			// Find which slot this item is in
			for s := world.EquipSlot(1); s < world.SlotMax; s++ {
				if equipped := equip.Get(s); equipped != nil && equipped.ObjectID == item.ObjectID {
					equipSlot = int16(s)
					break
				}
			}
		}
		batch.Queue(insertInventoryItemSQL, inventoryItemArgs(charID, item, equipSlot, i+1)...)
	}
}

const insertInventoryItemSQL = `INSERT INTO character_items (char_id, item_id, count, enchant_lvl, bless, equipped, identified, equip_slot, obj_id, durability, attr_enchant_kind, attr_enchant_level, inn_key_id, inn_npc_id, inn_hall, inn_due_time, charge_count, last_used_at,
			 acc_add_hp, acc_add_mp, acc_hpr, acc_mpr, acc_add_sp, acc_m_def, acc_earth_mr, acc_fire_mr, acc_water_mr, acc_wind_mr, sort_order)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18,
			         $19, $20, $21, $22, $23, $24, $25, $26, $27, $28, $29)`

func insertInventoryItem(ctx context.Context, tx pgx.Tx, charID int32, item *world.InvItem, equipSlot int16) error {
	_, err := tx.Exec(ctx, insertInventoryItemSQL, inventoryItemArgs(charID, item, equipSlot, 0)...)
	return err
}

func inventoryItemArgs(charID int32, item *world.InvItem, equipSlot int16, rank int) []any {
	// 旅館鑰匙到期時間：0 → NULL，非零 → 轉換為 timestamptz
	var innDueTime interface{}
	if item.InnDueTime != 0 {
		innDueTime = time.Unix(item.InnDueTime, 0)
	}
	var lastUsedAt interface{}
	if item.LastUsedAt != 0 {
		lastUsedAt = time.Unix(item.LastUsedAt, 0)
	}
	return []any{
		charID, item.ItemID, item.Count, int16(item.EnchantLvl), int16(item.Bless),
		item.Equipped, item.Identified, equipSlot, item.ObjectID, int16(item.Durability),
		int16(item.AttrEnchantKind), int16(item.AttrEnchantLevel),
		item.InnKeyID, item.InnNpcID, item.InnHall, innDueTime,
		item.ChargeCount, lastUsedAt,
		item.Accessory.AddHP, item.Accessory.AddMP, item.Accessory.HPR, item.Accessory.MPR, item.Accessory.AddSP, item.Accessory.MDef, item.Accessory.EarthMr, item.Accessory.FireMr, item.Accessory.WaterMr, item.Accessory.WindMr,
		rank,
	}
}
