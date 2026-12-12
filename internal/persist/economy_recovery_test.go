package persist

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/l1jgo/server/internal/world"
)

var economyTestMigrations = []string{
	"001_phase1.sql", "002_items.sql", "005_warehouse.sql", "006_wal.sql", "007_clans.sql",
	"008_item_objid.sql", "010_durability.sql", "021_attr_enchant.sql", "023_auction.sql",
	"024_houses_extend.sql", "025_inns.sql", "028_charge_count.sql", "029_warehouse_item_state.sql",
	"030_item_last_used.sql", "040_accessory_enchant.sql", "041_economy_inventory_checkpoint.sql",
	"042_inventory_order.sql",
}

// These tests simulate process loss by discarding live inventories at each save
// boundary and invoking the actual startup recovery against a fresh repository.
func TestEconomyRecoveryPostgresRoundTrip(t *testing.T) {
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
	schema := fmt.Sprintf("codex_economy_test_%d", time.Now().UnixNano())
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
		up := strings.Split(string(migration), "-- +goose Down")[0]
		if strings.HasPrefix(file, "041_") {
			exec(`INSERT INTO economic_wal(tx_type,from_char,to_char,item_id,gold_amount) VALUES('trade',1,2,40308,100)`)
			if _, err := pool.Exec(ctx, up); err == nil {
				t.Fatal("upgrade accepted ambiguous legacy WAL")
			}
			exec(`DELETE FROM economic_wal`)
		}
		exec(up)
	}
	db := &DB{Pool: pool}
	items, wal, houses, auctions := NewItemRepo(db), NewWALRepo(db), NewHouseRepo(db), NewAuctionRepo(db)
	exec(`INSERT INTO accounts(name,password_hash) VALUES('recovery','unused');
		INSERT INTO characters(id,account_name,name,class_type,sex,class_id,str,dex,con,wis,cha,intel,hp,mp,max_hp,max_mp)
		VALUES(101,'recovery','receiver',0,0,0,12,12,12,12,12,12,20,10,20,10),
		(102,'recovery','sender',0,0,0,12,12,12,12,12,12,20,10,20,10);
		INSERT INTO clans(clan_id,clan_name,leader_id,leader_name,has_house)
		VALUES(1,'receiver',101,'receiver',262145),(2,'sender',102,'sender',0)`)
	now := time.Date(2026, 10, 15, 19, 0, 0, 0, time.UTC)
	reset := func() {
		exec(`DELETE FROM economic_wal; DELETE FROM character_items; DELETE FROM auction_board`)
		exec(`UPDATE houses SET tax_deadline=$1`, now)
		exec(`UPDATE clans SET has_house=CASE WHEN clan_id=1 THEN 262145 ELSE 0 END`)
	}
	inv := func(charID, gold int32, extra ...*world.InvItem) *world.Inventory {
		result := world.NewInventory()
		if gold > 0 {
			result.Items = append(result.Items, &world.InvItem{ObjectID: 500000000 + charID, ItemID: 40308, Count: gold, Stackable: true, Identified: true})
		}
		result.Items = append(result.Items, extra...)
		return result
	}
	save := func(charID int32, inventory *world.Inventory) {
		t.Helper()
		if err := items.SaveInventory(ctx, charID, inventory, nil); err != nil {
			t.Fatal(err)
		}
	}
	gold := func(charID int32) int64 {
		t.Helper()
		var n int64
		if err := pool.QueryRow(ctx, `SELECT COALESCE(SUM(count),0) FROM character_items WHERE char_id=$1 AND item_id=40308`, charID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	transfer := func(amount int64) {
		t.Helper()
		if err := wal.WriteWAL(ctx, []WALEntry{{TxType: "trade", FromChar: 102, ToChar: 101, ItemID: 40308, GoldAmount: amount}}); err != nil {
			t.Fatal(err)
		}
	}
	fullInventory := func() *world.Inventory {
		result := inv(101, 300)
		for i := 1; i < world.MaxInventorySize; i++ {
			result.Items = append(result.Items, &world.InvItem{
				ObjectID: 600000000 + int32(i), ItemID: 20000 + int32(i), Count: int32(i),
				EnchantLvl: int8(i % 12), Identified: i%2 == 0,
				ChargeCount: int16(i), LastUsedAt: 1700000000 + int64(i),
				Accessory: world.AccessoryBonus{AddHP: int16(i)},
			})
		}
		return result
	}
	payment := func(live *world.Inventory, remaining int32) HouseTaxPayment {
		return HouseTaxPayment{HouseID: 262145, ClanID: 1, CharID: 101, PreviousDeadline: now, Deadline: now.AddDate(0, 0, 10),
			Gold: AuctionGold{ObjectID: 500000101, Count: remaining, Inventory: live}}
	}
	recoverTwice := func() {
		t.Helper()
		if _, err := NewWALRepo(db).RecoverWAL(ctx); err != nil {
			t.Fatal(err)
		}
		if n, err := NewWALRepo(db).RecoverWAL(ctx); err != nil || n != 0 {
			t.Fatalf("second startup: %d, %v", n, err)
		}
	}
	t.Run("saved backpack ranks survive reload and new unranked rows follow", func(t *testing.T) {
		reset()
		inventory := inv(101, 0,
			&world.InvItem{ObjectID: 503, ItemID: 1, Count: 1},
			&world.InvItem{ObjectID: 501, ItemID: 2, Count: 2},
			&world.InvItem{ObjectID: 502, ItemID: 3, Count: 3})
		if err := items.SavePlayerInventory(ctx, &world.PlayerInfo{CharID: 101, Inv: inventory}); err != nil {
			t.Fatal(err)
		}
		var rank int
		if err := pool.QueryRow(ctx, "SELECT sort_order FROM character_items WHERE obj_id=501").Scan(&rank); err != nil || rank != 2 {
			t.Fatalf("saved rank=%d, err=%v", rank, err)
		}
		// Physical insertion order must not override a player's saved order.
		exec("UPDATE character_items SET sort_order = CASE obj_id WHEN 503 THEN 3 WHEN 501 THEN 1 ELSE 2 END")
		exec("INSERT INTO character_items(char_id,item_id,obj_id) VALUES(101,4,505),(101,5,504)")
		got, err := items.LoadByCharID(ctx, 101)
		if err != nil || len(got) != 5 {
			t.Fatalf("reload: %v, %v", got, err)
		}
		for i, want := range []int32{501, 502, 503, 505, 504} {
			if got[i].ObjID != want {
				t.Fatalf("slot %d object %d, want %d", i, got[i].ObjID, want)
			}
		}
	})
	t.Run("full inventory batch preserves distinct rows and copied equipment", func(t *testing.T) {
		reset()
		inventory := fullInventory()
		last := inventory.Items[len(inventory.Items)-1]
		last.Equipped = true
		// Save snapshots contain copies, while Equipment still references live items.
		equippedCopy := *last
		equip := &world.Equipment{}
		equip.Set(world.SlotRing1, &equippedCopy)
		if err := items.SaveInventory(ctx, 101, inventory, equip); err != nil {
			t.Fatal(err)
		}
		rows, err := items.LoadByCharID(ctx, 101)
		if err != nil || len(rows) != world.MaxInventorySize {
			t.Fatalf("full inventory: %d rows, %v", len(rows), err)
		}
		seen := make(map[int32]bool, len(rows))
		for _, row := range rows {
			want := inventory.FindByObjectID(row.ObjID)
			if seen[row.ObjID] || want == nil || row.ItemID != want.ItemID || row.Count != want.Count ||
				row.EnchantLvl != int16(want.EnchantLvl) || row.Identified != want.Identified ||
				row.ChargeCount != want.ChargeCount || row.LastUsedAt != want.LastUsedAt ||
				row.Accessory != want.Accessory || row.Equipped != want.Equipped {
				t.Fatalf("batch row changed: %+v, want %+v", row, want)
			}
			seen[row.ObjID] = true
			if row.ObjID == last.ObjectID && row.EquipSlot != int16(world.SlotRing1) {
				t.Fatalf("copied equipment lost slot: %+v", row)
			}
		}
	})
	for _, failAt := range []int{0, world.MaxInventorySize / 2, world.MaxInventorySize - 1} {
		t.Run(fmt.Sprintf("batch insert failure at %d rolls back both inventories and checkpoints", failAt), func(t *testing.T) {
			reset()
			save(102, inv(102, 500))
			save(101, inv(101, 100))
			transfer(200)
			inventory := fullInventory()
			exec(fmt.Sprintf(`ALTER TABLE character_items ADD CONSTRAINT fail_batch CHECK(obj_id<>%d) NOT VALID`, inventory.Items[failAt].ObjectID))
			defer exec(`ALTER TABLE character_items DROP CONSTRAINT IF EXISTS fail_batch`)
			err := items.SaveInventoryMutation(ctx,
				InventorySnapshot{CharID: 102, Inventory: inv(102, 300)},
				InventorySnapshot{CharID: 101, Inventory: inventory})
			var constraintError *pgconn.PgError
			if !errors.As(err, &constraintError) || constraintError.Code != "23514" || constraintError.ConstraintName != "fail_batch" {
				t.Fatalf("want injected check violation, got %v", err)
			}
			var rows, saved int
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM character_items`).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM economic_wal WHERE from_saved OR to_saved OR processed`).Scan(&saved); err != nil {
				t.Fatal(err)
			}
			if rows != 2 || gold(102) != 500 || gold(101) != 100 || saved != 0 {
				t.Fatalf("batch failure leaked rows or checkpoints: rows=%d saved=%d", rows, saved)
			}
			exec(`ALTER TABLE character_items DROP CONSTRAINT fail_batch`)
			recoverTwice()
			if gold(102) != 300 || gold(101) != 300 {
				t.Fatal("batch failure prevented exactly-once recovery")
			}
		})
	}
	t.Run("empty inventory batch deletes old rows and checkpoints debit", func(t *testing.T) {
		reset()
		save(102, inv(102, 100))
		save(101, inv(101, 100))
		transfer(100)
		if err := items.SaveInventoryMutation(ctx, InventorySnapshot{CharID: 102, Inventory: world.NewInventory()}); err != nil {
			t.Fatal(err)
		}
		recoverTwice()
		rows, err := items.LoadByCharID(ctx, 102)
		if err != nil || len(rows) != 0 || gold(101) != 200 {
			t.Fatalf("empty inventory not checkpointed: %+v, %v", rows, err)
		}
	})
	t.Run("drop removal commits before another character can save pickup", func(t *testing.T) {
		reset()
		item := &world.InvItem{ObjectID: 500000777, ItemID: 1, Count: 1, EnchantLvl: 7, ChargeCount: 5}
		save(102, inv(102, 1000, item))
		if err := items.SaveInventoryMutation(ctx, InventorySnapshot{CharID: 102, Inventory: inv(102, 1000)}); err != nil {
			t.Fatal(err)
		}
		// Only the recipient subsequently saves; sender never logs out cleanly.
		save(101, inv(101, 0, item))
		recoverTwice()
		var copies int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM character_items WHERE obj_id=500000777`).Scan(&copies); err != nil {
			t.Fatal(err)
		}
		if copies != 1 {
			t.Fatalf("dropped item has %d copies after restart", copies)
		}
	})
	t.Run("exchange snapshots include unsaved purchases and both participants", func(t *testing.T) {
		reset()
		save(102, inv(102, 1000))
		save(101, inv(101, 100))
		// Sender bought a sword for 400 after its last save, then sold it to
		// receiver for 50. A delta replay against 1000 would refund the cost.
		item := &world.InvItem{ObjectID: 500000778, ItemID: 1, Count: 1, EnchantLvl: 6}
		if err := items.SaveInventoryMutation(ctx,
			InventorySnapshot{CharID: 102, Inventory: inv(102, 650)},
			InventorySnapshot{CharID: 101, Inventory: inv(101, 50, item)}); err != nil {
			t.Fatal(err)
		}
		recoverTwice()
		if gold(102) != 650 || gold(101) != 50 {
			t.Fatal("exchange replay refunded unsaved consumption")
		}
		rows, err := items.LoadByCharID(ctx, 101)
		if err != nil || len(rows) != 2 {
			t.Fatalf("lost purchased item: %+v %v", rows, err)
		}
	})
	t.Run("failed second endpoint rolls back first and its WAL checkpoint", func(t *testing.T) {
		reset()
		save(102, inv(102, 1000))
		save(101, inv(101, 100))
		transfer(10)
		err := items.SaveInventoryMutation(ctx,
			InventorySnapshot{CharID: 102, Inventory: inv(102, 990)},
			InventorySnapshot{CharID: 999999, Inventory: inv(999999, 110)}) // missing character FK
		if err == nil {
			t.Fatal("accepted missing recipient")
		}
		if gold(102) != 1000 {
			t.Fatal("first endpoint committed despite second failure")
		}
		recoverTwice()
		if gold(102) != 990 || gold(101) != 110 {
			t.Fatal("failed transfer acknowledged an unsaved WAL side")
		}
	})
	t.Run("trade receipt then tax then crash cannot replay receipt twice", func(t *testing.T) {
		reset()
		save(102, inv(102, 100000))
		save(101, inv(101, 3000))
		transfer(100000)
		if err := houses.PayTax(ctx, payment(inv(101, 103000), 101000)); err != nil {
			t.Fatal(err)
		}
		// No sender save, no global batch completion, and no graceful shutdown.
		recoverTwice()
		if gold(102) != 0 || gold(101) != 101000 {
			t.Fatalf("inflated balances: sender=%d receiver=%d", gold(102), gold(101))
		}
	})
	t.Run("NPC sale then tax saves removed goods with proceeds", func(t *testing.T) {
		reset()
		sold := &world.InvItem{ObjectID: 500000777, ItemID: 1, Count: 1, EnchantLvl: 7}
		save(101, inv(101, 3000, sold))
		// SellToNpc has removed the sword and credited 50000 in the live inventory.
		if err := houses.PayTax(ctx, payment(inv(101, 53000), 51000)); err != nil {
			t.Fatal(err)
		}
		recoverTwice()
		rows, err := items.LoadByCharID(ctx, 101)
		if err != nil || len(rows) != 1 || rows[0].ItemID != 40308 || rows[0].Count != 51000 {
			t.Fatalf("sold item resurrected: %+v %v", rows, err)
		}
	})
	t.Run("failed tax rolls back inventory and WAL acknowledgement together", func(t *testing.T) {
		reset()
		save(102, inv(102, 100000))
		save(101, inv(101, 3000))
		transfer(100000)
		exec(`ALTER TABLE houses ADD CONSTRAINT fail_recovery_tax CHECK(house_id<>262145 OR tax_deadline<'2026-10-20') NOT VALID`)
		if err := houses.PayTax(ctx, payment(inv(101, 103000), 101000)); err == nil {
			t.Fatal("expected rollback")
		}
		exec(`ALTER TABLE houses DROP CONSTRAINT fail_recovery_tax`)
		if gold(101) != 3000 {
			t.Fatal("failed tax leaked inventory")
		}
		recoverTwice()
		if gold(101) != 103000 || gold(102) != 0 {
			t.Fatal("failed tax acknowledged unapplied gold")
		}
	})
	t.Run("auction bid snapshots also checkpoint prior trade", func(t *testing.T) {
		reset()
		save(102, inv(102, 100000))
		save(101, inv(101, 3000))
		transfer(100000)
		entry := AuctionEntry{HouseID: 262145, Price: 100000, Deadline: now.Add(time.Hour)}
		if err := auctions.InsertAuction(ctx, &entry); err != nil {
			t.Fatal(err)
		}
		if err := auctions.Bid(ctx, AuctionBid{Entry: entry, Now: now, Amount: 100000, BidderID: 101, BidderName: "receiver", BidderGold: payment(inv(101, 103000), 3000).Gold}); err != nil {
			t.Fatal(err)
		}
		recoverTwice()
		if gold(101) != 3000 || gold(102) != 0 {
			t.Fatal("bid receipt replayed")
		}
	})
	t.Run("gold-only online snapshots are rejected", func(t *testing.T) {
		reset()
		save(101, inv(101, 3000))
		req := payment(nil, 1000)
		if err := houses.PayTax(ctx, req); err == nil {
			t.Fatal("unsafe partial inventory accepted")
		}
		if gold(101) != 3000 {
			t.Fatal("rejected request changed gold")
		}
	})
	for _, state := range []struct {
		name             string
		sender, receiver bool
	}{
		{"neither saved", false, false}, {"sender saved", true, false}, {"receiver saved", false, true}, {"both saved", true, true},
	} {
		t.Run(state.name+" preserves gold stack and unique item", func(t *testing.T) {
			reset()
			unique := &world.InvItem{ObjectID: 500000999, ItemID: 20280, Count: 1, EnchantLvl: 7, Bless: 1, Identified: true, Durability: 2, AttrEnchantKind: 2, AttrEnchantLevel: 3, Accessory: world.AccessoryBonus{AddHP: 50}, ChargeCount: 9, LastUsedAt: 1000}
			stack := &world.InvItem{ObjectID: 500000888, ItemID: 40001, Count: 5, Stackable: true, Bless: 1, Identified: true}
			save(102, inv(102, 500, stack, unique))
			save(101, inv(101, 100))
			entries := []WALEntry{
				{TxType: "private_shop", FromChar: 102, ToChar: 101, ItemID: 40308, GoldAmount: 200},
				{TxType: "private_shop", FromChar: 102, ToChar: 101, ItemID: stack.ItemID, Count: 3, Item: stack},
				{TxType: "private_shop", FromChar: 102, ToChar: 101, ItemID: unique.ObjectID, Count: 1, Item: unique},
			}
			if err := wal.WriteWAL(ctx, entries); err != nil {
				t.Fatal(err)
			}
			remaining, received := *stack, *stack
			remaining.Count = 2
			received.Count = 3
			received.ObjectID = 500000889
			if state.sender {
				save(102, inv(102, 300, &remaining))
			}
			if state.receiver {
				save(101, inv(101, 300, &received, unique))
			}
			// A global batch marker must never suppress an unsaved side.
			if err := wal.MarkProcessed(ctx); err != nil {
				t.Fatal(err)
			}
			recoverTwice()
			if gold(101) != 300 || gold(102) != 300 {
				t.Fatalf("gold mismatch: %d %d", gold(101), gold(102))
			}
			for _, id := range []int32{101, 102} {
				rows, err := items.LoadByCharID(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				var stackCount, uniqueCount int
				for _, row := range rows {
					if row.ItemID == 40001 {
						stackCount += int(row.Count)
						if row.Bless != 1 {
							t.Fatal("stack attributes lost")
						}
					}
					if row.ObjID == unique.ObjectID {
						uniqueCount++
						if row.EnchantLvl != 7 || row.Accessory.AddHP != 50 || row.ChargeCount != 9 || row.LastUsedAt != 1000 || row.AttrEnchantLevel != 3 {
							t.Fatalf("unique state lost: %+v", row)
						}
					}
				}
				if id == 101 && (stackCount != 3 || uniqueCount != 1) || id == 102 && (stackCount != 2 || uniqueCount != 0) {
					t.Fatalf("inventory %d: %+v", id, rows)
				}
			}
		})
	}
	t.Run("failed inventory save cannot advance checkpoint", func(t *testing.T) {
		reset()
		save(102, inv(102, 500))
		save(101, inv(101, 100))
		transfer(200)
		exec(`ALTER TABLE character_items ADD CONSTRAINT fail_inventory CHECK(char_id<>101 OR count<300) NOT VALID`)
		if err := items.SaveInventory(ctx, 101, inv(101, 300), nil); err == nil {
			t.Fatal("expected rollback")
		}
		exec(`ALTER TABLE character_items DROP CONSTRAINT fail_inventory`)
		recoverTwice()
		if gold(101) != 300 || gold(102) != 300 {
			t.Fatal("failed save lost transfer")
		}
	})
	t.Run("interrupted recovery rolls debit back before retry", func(t *testing.T) {
		reset()
		save(102, inv(102, 500))
		save(101, inv(101, 100))
		transfer(200)
		exec(`ALTER TABLE character_items ADD CONSTRAINT fail_replay CHECK(char_id<>101 OR count<300) NOT VALID`)
		if _, err := NewWALRepo(db).RecoverWAL(ctx); err == nil {
			t.Fatal("expected replay failure after sender debit")
		}
		if gold(102) != 500 || gold(101) != 100 {
			t.Fatal("partial replay committed")
		}
		exec(`ALTER TABLE character_items DROP CONSTRAINT fail_replay`)
		recoverTwice()
		if gold(102) != 300 || gold(101) != 300 {
			t.Fatal("recovery retry duplicated money")
		}
	})
	t.Run("autosave includes unfinished trade and equipment", func(t *testing.T) {
		reset()
		armor := &world.InvItem{ObjectID: 500000555, ItemID: 20280, Count: 1, Equipped: true, EnchantLvl: 5, Accessory: world.AccessoryBonus{AddHP: 50}}
		p := &world.PlayerInfo{CharID: 101, Inv: inv(101, 1000, armor), TradeGold: 2000, TradeItems: []*world.InvItem{{ObjectID: 500000666, ItemID: 1, Count: 1, EnchantLvl: 7}}}
		p.Equip.Set(world.SlotRing1, armor)
		if err := items.SavePlayerInventory(ctx, p); err != nil {
			t.Fatal(err)
		}
		recoverTwice()
		rows, err := items.LoadByCharID(ctx, 101)
		if err != nil {
			t.Fatal(err)
		}
		if gold(101) != 3000 || len(rows) != 3 {
			t.Fatalf("reserved assets lost: %+v", rows)
		}
		for _, row := range rows {
			if row.ObjID == armor.ObjectID && (!row.Equipped || row.EquipSlot != int16(world.SlotRing1) || row.Accessory.AddHP != 50) {
				t.Fatalf("equipment state lost: %+v", row)
			}
		}
		if p.Inv.GetAdena() != 1000 || p.Inv.FindByObjectID(500000666) != nil {
			t.Fatal("saving changed active trade")
		}
	})
}
