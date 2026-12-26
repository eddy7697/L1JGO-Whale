package persist

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// PlayerSnapshot is borrowed from the game loop for one synchronous save.
// A missing buff repository means leave buffs alone, whereas a save with no
// active buffs must delete any prior rows.
type PlayerSnapshot struct {
	Character        CharacterRow
	Inventory        InventorySnapshot
	Bookmarks        []BookmarkRow
	KnownSpells      []int32
	MapTimes         map[int]int
	SaveBuffs        bool
	Buffs            []BuffRow
	BookmarkCapacity int32
}

// SavePlayerSnapshot holds a single connection until all of one player's
// state and WAL acknowledgement have committed. No work escapes the call,
// so subsequent trades, saves or logins cannot race an older snapshot.
func (r *CharacterRepo) SavePlayerSnapshot(ctx context.Context, s PlayerSnapshot, observe InventoryPhaseObserver) error {
	c, inv := &s.Character, s.Inventory
	if c.ID <= 0 || c.ID != inv.CharID || inv.Inventory == nil {
		return fmt.Errorf("invalid player snapshot: character=%d inventory=%d", c.ID, inv.CharID)
	}
	if observe != nil {
		started := time.Now()
		defer func() { observe("player.save.total", time.Since(started)) }()
	}
	bookmarks, err := json.Marshal(s.Bookmarks)
	if err != nil {
		return err
	}
	if s.KnownSpells == nil {
		s.KnownSpells = []int32{}
	}
	spells, err := json.Marshal(s.KnownSpells)
	if err != nil {
		return err
	}
	// As in SaveMapTimes, integer map keys are encoded as JSON strings.
	// A missing map preserves the existing column rather than resetting it.
	var mapTimes []byte
	if len(s.MapTimes) > 0 {
		mapTimes, err = json.Marshal(s.MapTimes)
		if err != nil {
			return err
		}
	}

	// Every save locks one character first, then replaces its inventory,
	// acknowledges only its own WAL side, and finally replaces buffs. This
	// preserves the economic path's inventory-before-WAL order.
	batch := &pgx.Batch{}
	args := append(characterSaveArgs(c), bookmarks, spells, mapTimes, c.ID, s.BookmarkCapacity)
	batch.Queue(updateCharacterSQL+`,
        bookmarks = $32, known_spells = $33, map_times = COALESCE($34::jsonb, map_times),
        bookmark_capacity = CASE WHEN $36 >= 50 AND $36 <= 125 AND $36 % 5 = 0 THEN $36 ELSE bookmark_capacity END
        WHERE name = $27 AND id = $35 AND deleted_at IS NULL`, args...)
	queueInventory(batch, c.ID, inv.Inventory, inv.Equipment)
	batch.Queue(checkpointInventorySQL, c.ID)
	if s.SaveBuffs {
		queueBuffs(batch, c.ID, s.Buffs)
	}

	var tx pgx.Tx
	if err := observeInventoryPhase(observe, "player.save.begin", func() error {
		var err error
		tx, err = r.db.Pool.Begin(ctx)
		return err
	}); err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	if err := observeInventoryPhase(observe, "player.save.batch", func() error {
		results := tx.SendBatch(ctx, batch)
		tag, err := results.Exec()
		closeErr := results.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("active character %d no longer matches snapshot", c.ID)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("save player batch: %w", err)
	}

	// A save republishes existing state, never an economic mutation. On any
	// error the loop leaves this player dirty and retries with current data.
	return observeInventoryPhase(observe, "player.save.commit", func() error {
		return tx.Commit(ctx)
	})
}
