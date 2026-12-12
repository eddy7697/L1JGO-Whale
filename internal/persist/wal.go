package persist

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/l1jgo/server/internal/world"
)

const defaultWALGoldItemID int32 = 40308

const minGeneratedWALItemObjectID int32 = 500_000_000

const recoverWALItemDeleteSQL = `DELETE FROM character_items WHERE obj_id = $1 AND char_id = $2`

// WALEntry represents one economic write-ahead log entry.
type WALEntry struct {
	TxType     string // "trade", "shop", "auction"
	FromChar   int32
	ToChar     int32
	ItemID     int32
	Count      int32
	EnchantLvl int16
	GoldAmount int64
	Item       *world.InvItem // durable state, also usable after the sender saved its removal
}

func isWALItemTransfer(wal WALEntry) bool {
	return wal.GoldAmount == 0 && wal.ItemID >= minGeneratedWALItemObjectID && wal.FromChar > 0 && wal.ToChar > 0
}

func isWALStackItemTransfer(wal WALEntry) bool {
	return wal.GoldAmount == 0 && wal.ItemID > 0 && wal.ItemID < minGeneratedWALItemObjectID && wal.Count > 0 && wal.FromChar > 0 && wal.ToChar > 0
}

func walGoldItemID(wal WALEntry) int32 {
	if wal.ItemID > 0 {
		return wal.ItemID
	}
	return defaultWALGoldItemID
}

type WALRepo struct {
	db *DB
}

func NewWALRepo(db *DB) *WALRepo {
	return &WALRepo{db: db}
}

// WriteWAL atomically writes a batch of WAL entries in a single transaction.
// Returns nil on success. If it fails, the caller should cancel the operation.
func (r *WALRepo) WriteWAL(ctx context.Context, entries []WALEntry) error {
	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("wal begin: %w", err)
	}
	defer tx.Rollback(ctx)

	for _, e := range entries {
		var snapshot []byte
		if isWALItemTransfer(e) || isWALStackItemTransfer(e) {
			if e.Item == nil {
				return fmt.Errorf("wal item snapshot missing")
			}
			item := *e.Item
			item.Count, item.Equipped = e.Count, false
			snapshot, err = json.Marshal(item)
			if err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO economic_wal (tx_type, from_char, to_char, item_id, count, enchant_lvl, gold_amount, item_snapshot)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			e.TxType, e.FromChar, e.ToChar, e.ItemID, e.Count, e.EnchantLvl, e.GoldAmount, snapshot,
		); err != nil {
			return fmt.Errorf("wal insert: %w", err)
		}
	}

	return commitEconomyTx(ctx, tx)
}

const checkpointInventorySQL = `UPDATE economic_wal SET
		from_saved = from_saved OR from_char=$1,
		to_saved = to_saved OR to_char=$1,
		processed = (from_saved OR from_char=$1) AND (to_saved OR to_char=$1)
		WHERE NOT processed AND (from_char=$1 OR to_char=$1)`

// checkpointInventoryWAL acknowledges only this player's side, in the same
// transaction as its FULL inventory. A successful batch alone is not evidence
// that every participant's inventory was saved (e.g. disconnected/clean players).
func checkpointInventoryWAL(ctx context.Context, tx pgx.Tx, charID int32) error {
	_, err := tx.Exec(ctx, checkpointInventorySQL, charID)
	return err
}

// MarkProcessed never acknowledges unsaved participants.
func (r *WALRepo) MarkProcessed(ctx context.Context) error {
	_, err := r.db.Pool.Exec(ctx,
		`UPDATE economic_wal SET processed = TRUE WHERE NOT processed AND from_saved AND to_saved`,
	)
	return err
}

// RecoverWAL reads all unprocessed WAL entries and replays them.
// Called once at server startup before the game loop begins.
// Replay only the sides not atomically acknowledged by inventory saves:
//   - gold_amount > 0: deduct from from_char, add to to_char
//   - item_id > 0: transfer item ownership from from_char to to_char
//
// After replay, entries are marked processed.
func (r *WALRepo) RecoverWAL(ctx context.Context) (int, error) {
	tx, err := r.db.Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx,
		`SELECT id, tx_type, from_char, to_char, item_id, count, enchant_lvl, gold_amount,
		 from_saved, to_saved, item_snapshot
		 FROM economic_wal WHERE processed = FALSE ORDER BY id FOR UPDATE`)
	if err != nil {
		return 0, fmt.Errorf("wal recover query: %w", err)
	}
	defer rows.Close()

	type pendingEntry struct {
		id                 int64
		entry              WALEntry
		fromSaved, toSaved bool
	}
	var entries []pendingEntry
	for rows.Next() {
		var e pendingEntry
		var snapshot []byte
		if err := rows.Scan(&e.id, &e.entry.TxType, &e.entry.FromChar, &e.entry.ToChar,
			&e.entry.ItemID, &e.entry.Count, &e.entry.EnchantLvl, &e.entry.GoldAmount,
			&e.fromSaved, &e.toSaved, &snapshot); err != nil {
			return 0, fmt.Errorf("wal recover scan: %w", err)
		}
		if len(snapshot) > 0 {
			if err := json.Unmarshal(snapshot, &e.entry.Item); err != nil {
				return 0, err
			}
		}
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("wal recover rows: %w", err)
	}

	if len(entries) == 0 {
		return 0, nil
	}

	for _, e := range entries {
		wal := e.entry

		// Replay gold transfer
		if wal.GoldAmount > 0 && wal.FromChar > 0 && wal.ToChar > 0 {
			goldItemID := walGoldItemID(wal)
			if !e.fromSaved {
				if _, err := tx.Exec(ctx,
					`UPDATE character_items SET count = count - $1::INT WHERE char_id = $2 AND item_id = $3`,
					wal.GoldAmount, wal.FromChar, goldItemID); err != nil {
					return 0, fmt.Errorf("wal recover gold deduct (id=%d): %w", e.id, err)
				}
				if _, err := tx.Exec(ctx,
					`DELETE FROM character_items WHERE char_id = $1 AND item_id = $2 AND count <= 0`,
					wal.FromChar, goldItemID); err != nil {
					return 0, fmt.Errorf("wal recover gold cleanup (id=%d): %w", e.id, err)
				}
			}
			if !e.toSaved {
				tag, err := tx.Exec(ctx,
					`UPDATE character_items SET count = count + $1::INT WHERE char_id = $2 AND item_id = $3`,
					wal.GoldAmount, wal.ToChar, goldItemID)
				if err != nil {
					return 0, fmt.Errorf("wal recover gold add (id=%d): %w", e.id, err)
				}
				if tag.RowsAffected() == 0 {
					if _, err := tx.Exec(ctx,
						`INSERT INTO character_items (char_id, item_id, count, obj_id) VALUES ($1, $2, $3::INT, 0)`,
						wal.ToChar, goldItemID, wal.GoldAmount); err != nil {
						return 0, fmt.Errorf("wal recover gold insert (id=%d): %w", e.id, err)
					}
				}
			}
		}

		if isWALStackItemTransfer(wal) {
			if !e.fromSaved {
				if _, err := tx.Exec(ctx,
					`UPDATE character_items SET count = count - $1::INT WHERE char_id = $2 AND item_id = $3`,
					wal.Count, wal.FromChar, wal.ItemID); err != nil {
					return 0, fmt.Errorf("wal recover stack item deduct (id=%d): %w", e.id, err)
				}
				if _, err := tx.Exec(ctx,
					`DELETE FROM character_items WHERE char_id = $1 AND item_id = $2 AND count <= 0`,
					wal.FromChar, wal.ItemID); err != nil {
					return 0, fmt.Errorf("wal recover stack item cleanup (id=%d): %w", e.id, err)
				}
			}
			if !e.toSaved {
				tag, err := tx.Exec(ctx,
					`UPDATE character_items SET count = count + $1::INT WHERE char_id = $2 AND item_id = $3`,
					wal.Count, wal.ToChar, wal.ItemID)
				if err != nil {
					return 0, fmt.Errorf("wal recover stack item add (id=%d): %w", e.id, err)
				}
				if tag.RowsAffected() == 0 {
					if wal.Item == nil {
						return 0, fmt.Errorf("wal %d missing item snapshot", e.id)
					}
					// obj_id=0 is allocated safely at login, after startup computes MaxObjID.
					item := *wal.Item
					item.ObjectID = 0
					if err := insertInventoryItem(ctx, tx, wal.ToChar, &item, 0); err != nil {
						return 0, fmt.Errorf("wal recover stack item insert (id=%d): %w", e.id, err)
					}
				}
			}
		}

		// Replay item transfer
		if isWALItemTransfer(wal) {
			if !e.fromSaved {
				if _, err := tx.Exec(ctx, recoverWALItemDeleteSQL, wal.ItemID, wal.FromChar); err != nil {
					return 0, fmt.Errorf("wal recover item transfer (id=%d): %w", e.id, err)
				}
			}
			if !e.toSaved {
				if wal.Item == nil {
					return 0, fmt.Errorf("wal %d missing item snapshot", e.id)
				}
				if err := insertInventoryItem(ctx, tx, wal.ToChar, wal.Item, 0); err != nil {
					return 0, err
				}
			}
		}

		// Mark this entry as processed
		if _, err := tx.Exec(ctx,
			`UPDATE economic_wal SET processed = TRUE WHERE id = $1`, e.id); err != nil {
			return 0, fmt.Errorf("wal recover mark (id=%d): %w", e.id, err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("wal recover commit: %w", err)
	}

	return len(entries), nil
}
