package persist

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestHouseTaxPostgresRoundTrip(t *testing.T) {
	dsn := os.Getenv("L1JGO_TEST_POINTS_DSN")
	if dsn == "" {
		t.Skip("run scripts/test_java_house_tax.ps1 for isolated PostgreSQL verification")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := fmt.Sprintf("codex_house_tax_test_%d", time.Now().UnixNano())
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
	for _, file := range []string{"001_phase1.sql", "002_items.sql", "007_clans.sql", "008_item_objid.sql", "023_auction.sql", "024_houses_extend.sql"} {
		migration, err := migrations.ReadFile("migrations/" + file)
		if err != nil {
			t.Fatal(err)
		}
		exec(strings.Split(string(migration), "-- +goose Down")[0])
	}
	db := &DB{Pool: pool}
	repo := NewHouseRepo(db)
	now := time.Date(2026, 10, 15, 19, 42, 0, 0, time.UTC)
	exec(`INSERT INTO accounts(name,password_hash) VALUES('tax-fixture','unused');
		INSERT INTO characters(id,account_name,name,class_type,sex,class_id,str,dex,con,wis,cha,intel,hp,mp,max_hp,max_mp)
		VALUES(101,'tax-fixture','owner',0,0,0,12,12,12,12,12,12,20,10,20,10),
		(102,'tax-fixture','buyer',0,0,0,12,12,12,12,12,12,20,10,20,10);
		INSERT INTO clans(clan_id,clan_name,leader_id,leader_name,has_house) VALUES(1,'old',101,'owner',262145),(2,'other',102,'buyer',0)`)
	reset := func() {
		exec(`DELETE FROM auction_board; DELETE FROM character_items; UPDATE clans SET has_house=CASE WHEN clan_id=1 THEN 262145 ELSE 0 END`)
		exec(`UPDATE houses SET tax_deadline=$1,is_purchase_basement=false`, now)
		exec(`INSERT INTO character_items(char_id,item_id,count,obj_id) VALUES(101,40308,9999,777)`)
	}
	house := func() HouseState {
		t.Helper()
		states, err := NewHouseRepo(db).LoadAll(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range states {
			if h.HouseID == 262145 {
				return h
			}
		}
		t.Fatal("missing house")
		return HouseState{}
	}
	gold := func() int32 {
		t.Helper()
		var n int32
		if err := pool.QueryRow(ctx, `SELECT COALESCE(SUM(count),0) FROM character_items WHERE char_id=101 AND item_id=40308`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	owners := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM clans WHERE has_house=262145`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	payment := HouseTaxPayment{HouseID: 262145, ClanID: 1, CharID: 101, PreviousDeadline: now, Deadline: time.Date(2026, 10, 25, 19, 0, 0, 0, time.UTC), Gold: AuctionGold{ObjectID: 777, Count: 1000}}
	foreclosure := HouseTaxForeclosure{HouseID: 262145, Now: now.Add(time.Second), AuctionDeadline: time.Date(2026, 10, 20, 19, 0, 0, 0, time.UTC), TaxDeadline: time.Date(2026, 10, 30, 19, 0, 0, 0, time.UTC)}
	t.Run("payment uses live balance and survives reload without duplicate charge", func(t *testing.T) {
		reset()
		if err := repo.PayTax(ctx, payment); err != nil {
			t.Fatal(err)
		}
		if gold() != 1000 || !house().TaxDeadline.Equal(payment.Deadline) {
			t.Fatal("payment not persisted")
		}
		if err := repo.PayTax(ctx, payment); err == nil {
			t.Fatal("duplicate accepted")
		}
		if gold() != 1000 {
			t.Fatal("duplicate changed gold")
		}
		result, err := repo.Foreclose(ctx, foreclosure)
		if err != nil || result.Entry != nil || owners() != 1 {
			t.Fatal("renewed house reclaimed", result, err)
		}
	})
	t.Run("payment failure rolls gold back", func(t *testing.T) {
		reset()
		exec(`ALTER TABLE houses ADD CONSTRAINT fail_tax CHECK(house_id<>262145 OR tax_deadline<'2026-10-20') NOT VALID`)
		if err := repo.PayTax(ctx, payment); err == nil {
			t.Fatal("expected failure")
		}
		if gold() != 9999 || !house().TaxDeadline.Equal(now) {
			t.Fatal("partial payment")
		}
		exec(`ALTER TABLE houses DROP CONSTRAINT fail_tax`)
		if err := repo.PayTax(ctx, payment); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("stale owner and deadline cannot pay", func(t *testing.T) {
		reset()
		exec(`UPDATE clans SET has_house=0 WHERE clan_id=1`)
		if err := repo.PayTax(ctx, payment); err == nil {
			t.Fatal("nonowner paid")
		}
		exec(`UPDATE clans SET has_house=262145 WHERE clan_id=1`)
		exec(`UPDATE houses SET tax_deadline=$1 WHERE house_id=262145`, now.Add(time.Hour))
		if err := repo.PayTax(ctx, payment); err == nil {
			t.Fatal("stale deadline paid")
		}
		if gold() != 9999 {
			t.Fatal("failed request charged")
		}
	})
	t.Run("strict boundary and existing auction protection", func(t *testing.T) {
		reset()
		boundary := foreclosure
		boundary.Now = now
		result, err := repo.Foreclose(ctx, boundary)
		if err != nil || result.Entry != nil || owners() != 1 {
			t.Fatal("exact deadline reclaimed")
		}
		entry := AuctionEntry{HouseID: 262145, Price: 250000, OldOwnerID: 101, BidderID: 102, Deadline: now.Add(time.Hour)}
		if err := NewAuctionRepo(db).InsertAuction(ctx, &entry); err != nil {
			t.Fatal(err)
		}
		result, err = repo.Foreclose(ctx, foreclosure)
		entries, loadErr := NewAuctionRepo(db).LoadAll(ctx)
		if err != nil || loadErr != nil || result.Entry != nil || owners() != 1 || len(entries) != 1 || entries[0].BidderID != 102 || entries[0].Price != 250000 {
			t.Fatal("auction overwritten")
		}
	})
	t.Run("foreclosure atomic retry restart and auction settlement", func(t *testing.T) {
		reset()
		exec(`UPDATE clans SET has_house=262145`)
		// Fail the final step, after both the listing and house update.
		exec(`ALTER TABLE clans ADD CONSTRAINT fail_foreclose CHECK(has_house<>0) NOT VALID`)
		if _, err := repo.Foreclose(ctx, foreclosure); err == nil {
			t.Fatal("expected failure")
		}
		if house().OnSale || house().IsPurchaseBasement || !house().TaxDeadline.Equal(now) || owners() != 2 {
			t.Fatal("partial foreclosure leaked")
		}
		exec(`ALTER TABLE clans DROP CONSTRAINT fail_foreclose`)
		result, err := repo.Foreclose(ctx, foreclosure)
		if err != nil {
			t.Fatal(err)
		}
		h := house()
		if result.Entry == nil || len(result.ClanIDs) != 2 || owners() != 0 || !h.OnSale || !h.IsPurchaseBasement || !h.TaxDeadline.Equal(foreclosure.TaxDeadline) {
			t.Fatal("foreclosure not persisted", result, h)
		}
		entries, err := NewAuctionRepo(db).LoadAll(ctx)
		if err != nil || len(entries) != 1 {
			t.Fatal("reload failed", err)
		}
		entry := entries[0]
		if entry.Price != 100000 || entry.OldOwnerID != 0 || entry.BidderID != 0 || entry.HouseName != h.HouseName || !entry.Deadline.Equal(foreclosure.AuctionDeadline) {
			t.Fatal("wrong public listing", entry)
		}
		result, err = repo.Foreclose(ctx, foreclosure)
		if err != nil || result.Entry != nil {
			t.Fatal("duplicate reclaimed")
		}
		if err := repo.PayTax(ctx, payment); err == nil {
			t.Fatal("old owner paid after foreclosure")
		}
		// The normal auction path can sell the reclaimed house after restart.
		exec(`UPDATE auction_board SET bidder_id=102,bidder='buyer' WHERE house_id=262145`)
		entry.BidderID = 102
		entry.Bidder = "buyer"
		_, err = NewAuctionRepo(db).Settle(ctx, AuctionSettlement{Entry: entry, Now: entry.Deadline.Add(time.Second), Deadline: foreclosure.TaxDeadline})
		if err != nil || house().OnSale || owners() != 1 {
			t.Fatal("reclaimed auction cannot settle", err)
		}
		if gold() != 9999 {
			t.Fatal("reclaimed seller received payout")
		}
	})
}
