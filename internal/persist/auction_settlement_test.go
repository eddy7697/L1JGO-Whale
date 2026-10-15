package persist

import (
	"context"
	"fmt"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/l1jgo/server/internal/world"
)

func TestAuctionPostgresRoundTrip(t *testing.T) {
	dsn := os.Getenv("L1JGO_TEST_POINTS_DSN")
	if dsn == "" {
		t.Skip("run scripts/test_java_auction.ps1 for isolated PostgreSQL verification")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := fmt.Sprintf("codex_auction_test_%d", time.Now().UnixNano())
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
	for _, file := range economyTestMigrations {
		migration, err := migrations.ReadFile("migrations/" + file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = pool.Exec(ctx, strings.Split(string(migration), "-- +goose Down")[0]); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
	}
	db := &DB{Pool: pool}
	repo := NewAuctionRepo(db)
	now := time.Date(2026, 10, 15, 19, 42, 0, 0, time.UTC)
	tax := time.Date(2026, 10, 25, 19, 0, 0, 0, time.UTC)
	initialTax := now.Add(-24 * time.Hour)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO accounts(name,password_hash) VALUES('auction-fixture','unused');
		INSERT INTO characters(id,account_name,name,class_type,sex,class_id,str,dex,con,wis,cha,intel,hp,mp,max_hp,max_mp)
		VALUES(101,'auction-fixture','seller',0,0,0,12,12,12,12,12,12,20,10,20,10),
		(102,'auction-fixture','buyer',0,0,0,12,12,12,12,12,12,20,10,20,10);
		INSERT INTO clans(clan_id,clan_name,leader_id,leader_name,has_house) VALUES(1,'old',101,'seller',262145),(2,'new',102,'buyer',0)`)
	reset := func() {
		exec(`DELETE FROM auction_board; DELETE FROM character_items; UPDATE clans SET has_house=CASE WHEN clan_id=1 THEN 262145 ELSE 0 END`)
		exec(`UPDATE houses SET tax_deadline=$1`, initialTax)
	}
	gold := func() int64 {
		var n int64
		if err := pool.QueryRow(ctx, `SELECT COALESCE(SUM(count),0) FROM character_items WHERE char_id=101 AND item_id=40308`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	house := func() HouseState {
		states, err := NewHouseRepo(db).LoadAll(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range states {
			if h.HouseID == 262145 {
				return h
			}
		}
		t.Fatal("house missing")
		return HouseState{}
	}
	checkClans := func(wantOld, wantNew int32) {
		var oldID, newID int32
		if err := pool.QueryRow(ctx, `SELECT has_house FROM clans WHERE clan_id=1`).Scan(&oldID); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `SELECT has_house FROM clans WHERE clan_id=2`).Scan(&newID); err != nil {
			t.Fatal(err)
		}
		if oldID != wantOld || newID != wantNew {
			t.Fatalf("clans %d/%d != %d/%d", oldID, newID, wantOld, wantNew)
		}
	}
	for _, tc := range []struct {
		name          string
		owner, bidder bool
		existing      bool
		online        bool
	}{
		{"offline transfer empty inventory", true, true, false, false},
		{"offline transfer existing stack", true, true, true, false},
		{"online snapshot overrides stale DB", true, true, true, true},
		{"offline new owner", false, true, false, false},
		{"cancel keeps owner", true, false, true, false},
		{"unowned extends five days", false, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reset()
			entry := AuctionEntry{HouseID: 262145, Price: 100001, Deadline: now.Add(-time.Second), Bidder: "buyer"}
			if tc.owner {
				entry.OldOwnerID = 101
			}
			if tc.bidder {
				entry.BidderID = 102
			}
			if tc.existing {
				exec(`INSERT INTO character_items(char_id,item_id,count,obj_id) VALUES(101,40308,100,777)`)
			}
			if err := repo.InsertAuction(ctx, &entry); err != nil {
				t.Fatal(err)
			}
			if !house().OnSale {
				t.Fatal("listing not reported on sale")
			}
			req := AuctionSettlement{Entry: entry, Now: now, Deadline: tax}
			if !tc.owner && !tc.bidder {
				req.Deadline = time.Date(2026, 10, 20, 19, 0, 0, 0, time.UTC)
			}
			if tc.online {
				req.SellerGold = &AuctionGold{ObjectID: 888, Count: 90037, Inventory: world.NewInventory()}
			}
			result, err := repo.Settle(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			wantGold := int64(0)
			if tc.existing {
				wantGold = 100
			}
			if tc.owner && tc.bidder {
				wantGold += 90000
			}
			if tc.online {
				wantGold = 90037
			}
			if got := gold(); got != wantGold {
				t.Fatalf("gold=%d want %d", got, wantGold)
			}
			if tc.owner && tc.bidder {
				var objID int32
				if err := pool.QueryRow(ctx, `SELECT obj_id FROM character_items WHERE char_id=101 AND item_id=40308`).Scan(&objID); err != nil || objID <= 0 {
					t.Fatalf("object ID %d err %v", objID, err)
				}
				if tc.online && objID != 888 {
					t.Fatal("snapshot object ID lost")
				}
			}
			if tc.bidder {
				checkClans(0, 262145)
				if result.ClanHouses[2] != 262145 {
					t.Fatal("missing committed winner")
				}
			} else {
				checkClans(262145, 0)
			}
			h := house()
			entries, err := NewAuctionRepo(db).LoadAll(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.owner && !tc.bidder {
				if len(entries) != 1 || !entries[0].Deadline.Equal(req.Deadline) || !h.OnSale || !h.TaxDeadline.Equal(initialTax) {
					t.Fatal("incorrect extension", entries, h)
				}
			} else if len(entries) != 0 || h.OnSale || !h.TaxDeadline.Equal(tax) {
				t.Fatal("settlement not persisted", entries, h)
			}
			if _, err = repo.Settle(ctx, req); err == nil {
				t.Fatal("duplicate/stale settlement accepted")
			}
			if gold() != wantGold {
				t.Fatal("duplicate payout")
			}
		})
	}

	t.Run("failure after payout and ownership rolls everything back", func(t *testing.T) {
		reset()
		entry := AuctionEntry{HouseID: 262145, Price: 100000, OldOwnerID: 101, BidderID: 102, Deadline: now.Add(-time.Second)}
		if err := repo.InsertAuction(ctx, &entry); err != nil {
			t.Fatal(err)
		}
		exec(`ALTER TABLE houses ADD CONSTRAINT fail_auction_tax CHECK(house_id<>262145 OR tax_deadline<'2026-10-20') NOT VALID`)
		req := AuctionSettlement{Entry: entry, Now: now, Deadline: tax}
		if _, err := repo.Settle(ctx, req); err == nil {
			t.Fatal("expected failure")
		}
		if gold() != 0 || !house().OnSale || !house().TaxDeadline.Equal(initialTax) {
			t.Fatal("partial transaction leaked")
		}
		checkClans(262145, 0)
		exec(`ALTER TABLE houses DROP CONSTRAINT fail_auction_tax`)
		if _, err := repo.Settle(ctx, req); err != nil {
			t.Fatal(err)
		}
		if gold() != 90000 {
			t.Fatal("retry payout")
		}
		checkClans(0, 262145)
	})
	t.Run("invalid winner and overflow preserve listing", func(t *testing.T) {
		reset()
		entry := AuctionEntry{HouseID: 262145, Price: 100000, OldOwnerID: 101, BidderID: 999, Deadline: now.Add(-time.Second)}
		if err := repo.InsertAuction(ctx, &entry); err != nil {
			t.Fatal(err)
		}
		req := AuctionSettlement{Entry: entry, Now: now, Deadline: tax}
		if _, err := repo.Settle(ctx, req); err == nil {
			t.Fatal("winner without clan accepted")
		}
		if gold() != 0 || !house().OnSale {
			t.Fatal("invalid winner lost state")
		}
		checkClans(262145, 0)
		entry.BidderID = 102
		req.Entry = entry
		if err := repo.UpdateBid(ctx, entry.HouseID, entry.Price, "buyer", 102); err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO character_items(char_id,item_id,count,obj_id) VALUES(101,40308,$1,777)`, int64(math.MaxInt32))
		if _, err := repo.Settle(ctx, req); err == nil {
			t.Fatal("overflow accepted")
		}
		if gold() != math.MaxInt32 || !house().OnSale {
			t.Fatal("overflow lost state")
		}
		checkClans(262145, 0)
	})
	t.Run("offline bid refund uses item inventory", func(t *testing.T) {
		reset()
		if err := repo.RefundOfflineGold(ctx, 101, 123); err != nil {
			t.Fatal(err)
		}
		if err := repo.RefundOfflineGold(ctx, 101, 456); err != nil {
			t.Fatal(err)
		}
		if gold() != 579 {
			t.Fatal("refund not persisted")
		}
	})
	t.Run("outbid transaction rollback and offline refund", func(t *testing.T) {
		reset()
		entry := AuctionEntry{HouseID: 262145, Price: 100, OldOwnerID: 0, BidderID: 101, Bidder: "seller", Deadline: now.Add(time.Hour)}
		if err := repo.InsertAuction(ctx, &entry); err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO character_items(char_id,item_id,count,obj_id) VALUES(102,40308,300,888)`)
		req := AuctionBid{Entry: entry, Now: now, Amount: 200, BidderID: 102, BidderName: "buyer", BidderGold: AuctionGold{ObjectID: 888, Count: 100, Inventory: world.NewInventory()}}
		exec(`ALTER TABLE auction_board ADD CONSTRAINT fail_bid CHECK(price<=100)`)
		if err := repo.Bid(ctx, req); err == nil {
			t.Fatal("expected bid failure")
		}
		var buyerGold int32
		if err := pool.QueryRow(ctx, `SELECT count FROM character_items WHERE char_id=102`).Scan(&buyerGold); err != nil {
			t.Fatal(err)
		}
		if buyerGold != 300 || gold() != 0 {
			t.Fatal("failed bid changed inventories")
		}
		exec(`ALTER TABLE auction_board DROP CONSTRAINT fail_bid`)
		if err := repo.Bid(ctx, req); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `SELECT count FROM character_items WHERE char_id=102`).Scan(&buyerGold); err != nil {
			t.Fatal(err)
		}
		if buyerGold != 100 || gold() != 100 {
			t.Fatal("bid money not persisted")
		}
		entries, err := repo.LoadAll(ctx)
		if err != nil || len(entries) != 1 || entries[0].BidderID != 102 || entries[0].Price != 200 {
			t.Fatal(entries, err)
		}
		if err := repo.Bid(ctx, req); err == nil {
			t.Fatal("stale bid accepted")
		}
		if gold() != 100 {
			t.Fatal("duplicate refund")
		}
	})
}
