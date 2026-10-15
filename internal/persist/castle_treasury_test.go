package persist

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/l1jgo/server/internal/world"
)

// Castle treasury deposits/withdrawals commit the balance with the player's
// complete inventory; a crash after the commit cannot leave adena in both.
func TestCastlePostgresRoundTrip(t *testing.T) {
	dsn := os.Getenv("L1JGO_TEST_POINTS_DSN")
	if dsn == "" {
		t.Skip("run scripts/test_java_house_tax.ps1 with disposable PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := fmt.Sprintf("codex_castle_test_%d", time.Now().UnixNano())
	if _, err = admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if _, err := admin.Exec(cleanup, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	}()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range append(append([]string{}, economyTestMigrations...), "026_castles.sql") {
		migration, err := migrations.ReadFile("migrations/" + file)
		if err != nil {
			t.Fatal(err)
		}
		exec(strings.Split(string(migration), "-- +goose Down")[0])
	}
	db := &DB{Pool: pool}
	items, wal, castles := NewItemRepo(db), NewWALRepo(db), NewCastleRepo(db)
	exec(`INSERT INTO accounts(name,password_hash) VALUES('recovery','unused');
		INSERT INTO characters(id,account_name,name,class_type,sex,class_id,str,dex,con,wis,cha,intel,hp,mp,max_hp,max_mp)
		VALUES(101,'recovery','receiver',0,0,0,12,12,12,12,12,12,20,10,20,10),
		(102,'recovery','sender',0,0,0,12,12,12,12,12,12,20,10,20,10)`)

	const charID = int32(101)
	reset := func() {
		exec(`DELETE FROM economic_wal; DELETE FROM character_items; UPDATE castles SET public_money=0`)
	}
	inv := func(gold int32) *world.Inventory {
		result := world.NewInventory()
		if gold > 0 {
			result.Items = append(result.Items, &world.InvItem{ObjectID: 500000101, ItemID: world.AdenaItemID, Count: gold, Stackable: true, Identified: true})
		}
		return result
	}
	save := func(inventory *world.Inventory) {
		t.Helper()
		if err := items.SaveInventory(ctx, charID, inventory, nil); err != nil {
			t.Fatal(err)
		}
	}
	gold := func() int64 {
		t.Helper()
		var n int64
		if err := pool.QueryRow(ctx, `SELECT COALESCE(SUM(count),0) FROM character_items WHERE char_id=$1 AND item_id=$2`, charID, world.AdenaItemID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	money := func(castleID int32) int64 {
		t.Helper()
		var n int64
		if err := pool.QueryRow(ctx, `SELECT public_money FROM castles WHERE castle_id=$1`, castleID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	t.Run("deposit commits treasury and adena removal together", func(t *testing.T) {
		reset()
		save(inv(3000))
		exec(`UPDATE castles SET public_money=700 WHERE castle_id=1`)
		// Memory balance 700 + unflushed tax 50 + deposit 1000.
		if err := castles.ApplyTreasury(ctx, CastleTreasuryTransfer{CastleID: 1, PublicMoney: 1750, CharID: charID, Inventory: inv(2000)}); err != nil {
			t.Fatal(err)
		}
		if money(1) != 1750 || gold() != 2000 {
			t.Fatalf("deposit not atomic: money=%d gold=%d", money(1), gold())
		}
	})
	t.Run("withdrawal commits treasury and adena credit together", func(t *testing.T) {
		reset()
		save(inv(3000))
		exec(`UPDATE castles SET public_money=1750 WHERE castle_id=1`)
		if err := castles.ApplyTreasury(ctx, CastleTreasuryTransfer{CastleID: 1, PublicMoney: 250, CharID: charID, Inventory: inv(4500)}); err != nil {
			t.Fatal(err)
		}
		if money(1) != 250 || gold() != 4500 {
			t.Fatalf("withdrawal not atomic: money=%d gold=%d", money(1), gold())
		}
	})
	t.Run("transfer acknowledges this player's WAL side", func(t *testing.T) {
		reset()
		save(inv(3000))
		if err := wal.WriteWAL(ctx, []WALEntry{{TxType: "trade", FromChar: 102, ToChar: charID, ItemID: world.AdenaItemID, GoldAmount: 100}}); err != nil {
			t.Fatal(err)
		}
		if err := castles.ApplyTreasury(ctx, CastleTreasuryTransfer{CastleID: 1, PublicMoney: 100, CharID: charID, Inventory: inv(3000)}); err != nil {
			t.Fatal(err)
		}
		var fromSaved, toSaved bool
		if err := pool.QueryRow(ctx, `SELECT from_saved,to_saved FROM economic_wal`).Scan(&fromSaved, &toSaved); err != nil {
			t.Fatal(err)
		}
		if fromSaved || !toSaved {
			t.Fatalf("WAL acknowledgement wrong: from=%v to=%v", fromSaved, toSaved)
		}
	})
	t.Run("missing castle or invalid request leaves inventory untouched", func(t *testing.T) {
		reset()
		save(inv(3000))
		err := castles.ApplyTreasury(ctx, CastleTreasuryTransfer{CastleID: 99, PublicMoney: 10, CharID: charID, Inventory: inv(2990)})
		if !errors.Is(err, ErrCastleNotFound) {
			t.Fatalf("missing castle accepted: %v", err)
		}
		if err := castles.ApplyTreasury(ctx, CastleTreasuryTransfer{CastleID: 1, PublicMoney: -1, CharID: charID, Inventory: inv(2990)}); err == nil {
			t.Fatal("negative balance accepted")
		}
		if err := castles.ApplyTreasury(ctx, CastleTreasuryTransfer{CastleID: 1, PublicMoney: 1, CharID: charID}); err == nil {
			t.Fatal("nil inventory accepted")
		}
		if gold() != 3000 || money(1) != 0 {
			t.Fatalf("rejected transfer changed state: gold=%d money=%d", gold(), money(1))
		}
	})
}
