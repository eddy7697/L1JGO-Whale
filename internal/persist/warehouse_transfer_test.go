package persist

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/l1jgo/server/internal/world"
)

// A warehouse packet must commit its rows and the player's complete inventory
// together: a crash right after the commit may neither duplicate a deposited
// item (left in the last character_items save) nor lose a withdrawn one.
func TestWarehousePostgresRoundTrip(t *testing.T) {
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
	schema := fmt.Sprintf("codex_warehouse_test_%d", time.Now().UnixNano())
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
	for _, file := range economyTestMigrations {
		migration, err := migrations.ReadFile("migrations/" + file)
		if err != nil {
			t.Fatal(err)
		}
		exec(strings.Split(string(migration), "-- +goose Down")[0])
	}
	db := &DB{Pool: pool}
	items, wal, warehouse := NewItemRepo(db), NewWALRepo(db), NewWarehouseRepo(db)
	phases := make(map[string]int)
	warehouse.ObserveTransferPhase = func(name string, elapsed time.Duration) {
		if elapsed < 0 {
			t.Errorf("negative warehouse phase duration: %s", name)
		}
		phases[name]++
	}
	t.Cleanup(func() {
		for _, phase := range []string{"total", "begin", "deposit", "stack", "withdraw", "inventory.batch", "inventory.checkpoint", "commit"} {
			if phases["warehouse.transfer."+phase] == 0 {
				t.Errorf("missing warehouse phase observation: %s", phase)
			}
		}
	})
	exec(`INSERT INTO accounts(name,password_hash) VALUES('recovery','unused');
		INSERT INTO characters(id,account_name,name,class_type,sex,class_id,str,dex,con,wis,cha,intel,hp,mp,max_hp,max_mp)
		VALUES(101,'recovery','receiver',0,0,0,12,12,12,12,12,12,20,10,20,10),
		(102,'recovery','sender',0,0,0,12,12,12,12,12,12,20,10,20,10)`)

	const charID, account = int32(101), "recovery"
	reset := func() {
		exec(`DELETE FROM economic_wal; DELETE FROM character_items; DELETE FROM warehouse_items`)
	}
	inv := func(gold int32, extra ...*world.InvItem) *world.Inventory {
		result := world.NewInventory()
		if gold > 0 {
			result.Items = append(result.Items, &world.InvItem{ObjectID: 500000101, ItemID: world.AdenaItemID, Count: gold, Stackable: true, Identified: true})
		}
		result.Items = append(result.Items, extra...)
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
	rowCount := func(id int32) (int32, bool) {
		t.Helper()
		var n int32
		err := pool.QueryRow(ctx, `SELECT count FROM warehouse_items WHERE id=$1`, id).Scan(&n)
		if err != nil {
			if strings.Contains(err.Error(), "no rows") {
				return 0, false
			}
			t.Fatal(err)
		}
		return n, true
	}
	transfer := func(req WarehouseTransfer) WarehouseTransferResult {
		t.Helper()
		req.CharID = charID
		result, err := warehouse.ApplyTransfer(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	whGold := func(count int32) WarehouseItem {
		return WarehouseItem{AccountName: account, CharName: "receiver", WhType: 3, ItemObjID: world.NextItemObjID(), ItemID: world.AdenaItemID, Count: count, Identified: true}
	}

	t.Run("deposit commits warehouse row and inventory removal together", func(t *testing.T) {
		reset()
		sword := &world.InvItem{ObjectID: 500000777, ItemID: 1, Count: 1, EnchantLvl: 7, Identified: true}
		save(inv(3000, sword))
		deposited := WarehouseItem{AccountName: account, CharName: "receiver", WhType: 3, ItemObjID: sword.ObjectID, ItemID: 1, Count: 1, EnchantLvl: 7, Identified: true}
		result := transfer(WarehouseTransfer{Inventory: inv(3000), Deposits: []WarehouseItem{deposited}})
		// Simulated crash: no further inventory save happens.
		rows, err := items.LoadByCharID(ctx, charID)
		if err != nil || len(rows) != 1 || rows[0].ItemID != world.AdenaItemID {
			t.Fatalf("deposited sword still in character_items: %+v %v", rows, err)
		}
		stored, err := warehouse.Load(ctx, account, 3)
		if err != nil || len(stored) != 1 || stored[0].ID != result.DepositIDs[0] || stored[0].EnchantLvl != 7 || stored[0].ItemObjID != sword.ObjectID {
			t.Fatalf("warehouse row missing or wrong: %+v %v", stored, err)
		}
	})
	t.Run("deposit acknowledges this player's WAL side only", func(t *testing.T) {
		reset()
		save(inv(3000))
		if err := wal.WriteWAL(ctx, []WALEntry{{TxType: "trade", FromChar: 102, ToChar: charID, ItemID: world.AdenaItemID, GoldAmount: 100}}); err != nil {
			t.Fatal(err)
		}
		transfer(WarehouseTransfer{Inventory: inv(3000), Deposits: []WarehouseItem{whGold(100)}})
		var fromSaved, toSaved, processed bool
		if err := pool.QueryRow(ctx, `SELECT from_saved,to_saved,processed FROM economic_wal`).Scan(&fromSaved, &toSaved, &processed); err != nil {
			t.Fatal(err)
		}
		if fromSaved || !toSaved || processed {
			t.Fatalf("WAL acknowledgement wrong: from=%v to=%v processed=%v", fromSaved, toSaved, processed)
		}
	})
	t.Run("stale cache cannot withdraw more than the row holds", func(t *testing.T) {
		reset()
		save(inv(2900))
		id := transfer(WarehouseTransfer{Inventory: inv(2900), Deposits: []WarehouseItem{whGold(100)}}).DepositIDs[0]
		// Another clan member (or an earlier packet) already took 50.
		result := transfer(WarehouseTransfer{Inventory: inv(2950), Withdrawals: []WarehouseStackChange{{ID: id, Count: 50}}})
		if result.FullyRemoved[0] {
			t.Fatal("partial withdrawal reported as emptied")
		}
		// Stale view still believes 100 are stored and asks for all of them.
		_, err := warehouse.ApplyTransfer(ctx, WarehouseTransfer{CharID: charID, Inventory: inv(3050), Withdrawals: []WarehouseStackChange{{ID: id, Count: 100}}})
		if !errors.Is(err, ErrWarehouseCountMismatch) {
			t.Fatalf("over-withdrawal accepted: %v", err)
		}
		if n, ok := rowCount(id); !ok || n != 50 {
			t.Fatalf("row changed by rejected withdrawal: %d %v", n, ok)
		}
		if gold() != 2950 {
			t.Fatalf("rejected withdrawal replaced inventory: gold=%d", gold())
		}
		// The remaining 50 can still be taken, emptying the row.
		result = transfer(WarehouseTransfer{Inventory: inv(3000), Withdrawals: []WarehouseStackChange{{ID: id, Count: 50}}})
		if !result.FullyRemoved[0] {
			t.Fatal("exact withdrawal should empty the row")
		}
		if _, ok := rowCount(id); ok {
			t.Fatal("emptied row still present")
		}
		if gold() != 3000 {
			t.Fatalf("withdrawn gold not persisted: gold=%d", gold())
		}
	})
	t.Run("withdrawal of a deleted row is rejected", func(t *testing.T) {
		reset()
		save(inv(3000))
		_, err := warehouse.ApplyTransfer(ctx, WarehouseTransfer{CharID: charID, Inventory: inv(3100), Withdrawals: []WarehouseStackChange{{ID: 424242, Count: 1}}})
		if !errors.Is(err, ErrWarehouseCountMismatch) {
			t.Fatalf("missing row accepted: %v", err)
		}
		if gold() != 3000 {
			t.Fatalf("rejected withdrawal replaced inventory: gold=%d", gold())
		}
	})
	t.Run("stack add refuses int32 overflow and keeps inventory", func(t *testing.T) {
		reset()
		save(inv(3000))
		id := transfer(WarehouseTransfer{Inventory: inv(3000), Deposits: []WarehouseItem{whGold(math.MaxInt32 - 10)}}).DepositIDs[0]
		_, err := warehouse.ApplyTransfer(ctx, WarehouseTransfer{CharID: charID, Inventory: inv(2989), StackAdds: []WarehouseStackChange{{ID: id, Count: 11}}})
		if !errors.Is(err, ErrWarehouseCountMismatch) {
			t.Fatalf("overflowing stack add accepted: %v", err)
		}
		if n, _ := rowCount(id); n != math.MaxInt32-10 {
			t.Fatalf("row changed by rejected add: %d", n)
		}
		if gold() != 3000 {
			t.Fatalf("rejected add replaced inventory: gold=%d", gold())
		}
		transfer(WarehouseTransfer{Inventory: inv(2990), StackAdds: []WarehouseStackChange{{ID: id, Count: 10}}})
		if n, _ := rowCount(id); n != math.MaxInt32 {
			t.Fatalf("exact fill rejected: %d", n)
		}
	})
	t.Run("transfers without a complete inventory are rejected", func(t *testing.T) {
		reset()
		if _, err := warehouse.ApplyTransfer(ctx, WarehouseTransfer{CharID: charID, Deposits: []WarehouseItem{whGold(1)}}); err == nil {
			t.Fatal("nil inventory accepted")
		}
		if _, err := warehouse.ApplyTransfer(ctx, WarehouseTransfer{CharID: charID, Inventory: inv(1)}); err == nil {
			t.Fatal("empty transfer accepted")
		}
		if _, err := warehouse.ApplyTransfer(ctx, WarehouseTransfer{CharID: charID, Inventory: inv(1), Withdrawals: []WarehouseStackChange{{ID: 1, Count: 0}}}); err == nil {
			t.Fatal("zero-count change accepted")
		}
	})
}
