package system

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/l1jgo/server/internal/handler"
	"github.com/l1jgo/server/internal/persist"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

// Exercise real system entry points against a disposable schema. Discarding
// live players at each boundary models a crash without an orderly final save.
func TestEconomyTransfersPostgresRoundTrip(t *testing.T) {
	dsn := os.Getenv("L1JGO_TEST_POINTS_DSN")
	if dsn == "" {
		t.Skip("requires disposable PostgreSQL test harness")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := fmt.Sprintf("codex_transfer_%d", time.Now().UnixNano())
	if _, err = admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	defer func() {
		c, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if _, err := admin.Exec(c, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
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
	for _, file := range []string{"001_phase1.sql", "002_items.sql", "005_warehouse.sql", "006_wal.sql", "008_item_objid.sql", "010_durability.sql", "021_attr_enchant.sql", "025_inns.sql", "028_charge_count.sql", "029_warehouse_item_state.sql", "030_item_last_used.sql", "040_accessory_enchant.sql", "041_economy_inventory_checkpoint.sql", "042_inventory_order.sql"} {
		b, err := os.ReadFile(filepath.Join("..", "persist", "migrations", file))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = pool.Exec(ctx, strings.Split(string(b), "-- +goose Down")[0]); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
	}
	if _, err = pool.Exec(ctx, `INSERT INTO accounts(name,password_hash) VALUES('economic','unused');
	INSERT INTO characters(id,account_name,name,class_type,sex,class_id,str,dex,con,wis,cha,intel,hp,mp,max_hp,max_mp)
	VALUES(100,'economic','seller',0,0,0,20,20,20,20,20,20,20,10,20,10),(200,'economic','buyer',0,0,0,20,20,20,20,20,20,20,10,20,10)`); err != nil {
		t.Fatal(err)
	}
	repo := persist.NewItemRepo(&persist.DB{Pool: pool})
	a, b := newTradeTestPlayer(t, 1, 100, "seller"), newTradeTestPlayer(t, 2, 200, "buyer")
	ws := world.NewState()
	ws.AddPlayer(a)
	ws.AddPlayer(b)
	deps := &handler.Deps{World: ws, Items: testItemTable(t), ItemRepo: repo, Log: zap.NewNop()}
	a.Inv.AddItem(world.AdenaItemID, 1000, "gold", 0, 0, true, 1)
	b.Inv.AddItem(world.AdenaItemID, 100, "gold", 0, 0, true, 1)
	for _, p := range []*world.PlayerInfo{a, b} {
		if err := repo.SavePlayerInventory(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	// An unsaved NPC purchase, followed by a player trade.
	a.Inv.FindByItemID(world.AdenaItemID).Count -= 400
	item := addTradeStateItem(a)
	trade := NewTradeSystem(deps)
	openTradeForTest(a, b)
	trade.AddItem(a.Session, a, item.ObjectID, 1)
	trade.AddItem(b.Session, b, 0, 50)
	trade.Accept(a.Session, a)
	trade.Accept(b.Session, b)
	assertSaved := func(p *world.PlayerInfo) {
		t.Helper()
		rows, err := repo.LoadByCharID(ctx, p.CharID)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != p.Inv.Size() {
			t.Fatalf("player %d: saved %d live %d", p.CharID, len(rows), p.Inv.Size())
		}
		for _, row := range rows {
			live := p.Inv.FindByItemID(row.ItemID)
			if live == nil || live.Count != row.Count || live.EnchantLvl != int8(row.EnchantLvl) || live.Accessory != row.Accessory || live.ChargeCount != row.ChargeCount {
				t.Fatalf("saved/live mismatch: %+v / %+v", row, live)
			}
		}
	}
	assertSaved(a)
	assertSaved(b)
	if a.Inv.GetAdena() != 650 || b.Inv.GetAdena() != 50 {
		t.Fatal("trade refunded purchase or created gold")
	}
	// Sell it back through the actual private-shop flow, then verify both DB
	// inventories before either autosaves or disconnects.
	b.ShopSellList = []*world.PrivateShopSell{{ItemObjectID: item.ObjectID, SellTotal: 1, SellPrice: 25}}
	a.ShopPartnerCount = 1
	NewPrivateShopSystem(deps).ExecuteBuy(a, b, []handler.ShopBuyOrder{{Order: 0, Count: 1}})
	assertSaved(a)
	assertSaved(b)
	assertTradeItemStatePreserved(t, a.Inv.FindByObjectID(item.ObjectID), item.ObjectID)
	ground := NewItemGroundSystem(deps)
	ground.DropItem(a.Session, a, item.ObjectID, 1)
	assertSaved(a) // removal is durable before pickup can happen
	drops := ws.GetNearbyGroundItems(a.X, a.Y, a.MapID)
	if len(drops) != 1 {
		t.Fatalf("expected one ground item, got %d", len(drops))
	}
	ground.PickupItem(b.Session, b, drops[0].ID)
	if err := repo.SavePlayerInventory(ctx, b); err != nil {
		t.Fatal(err)
	}
	if _, err := persist.NewWALRepo(&persist.DB{Pool: pool}).RecoverWAL(ctx); err != nil {
		t.Fatal(err)
	}
	var copies int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM character_items WHERE item_id=1003`).Scan(&copies); err != nil {
		t.Fatal(err)
	}
	if copies != 1 {
		t.Fatalf("ground transfer created %d copies", copies)
	}
	assertSaved(a)
	assertSaved(b)
	// A split stack must not persist the seller's object ID on the buyer too,
	// even if the process stops before the next inventory autosave.
	stack := a.Inv.AddItem(1001, 10, "potion", 101, 10, true, 1)
	a.ShopSellList = []*world.PrivateShopSell{{ItemObjectID: stack.ObjectID, SellTotal: 10, SellPrice: 1}}
	b.ShopPartnerCount = 1
	NewPrivateShopSystem(deps).ExecuteBuy(b, a, []handler.ShopBuyOrder{{Order: 0, Count: 4}})
	assertSaved(a)
	assertSaved(b)
	var stackCount, uniqueIDs int
	var quantity int64
	if err := pool.QueryRow(ctx, `SELECT count(*), count(DISTINCT obj_id), sum(count) FROM character_items WHERE item_id=1001`).Scan(&stackCount, &uniqueIDs, &quantity); err != nil {
		t.Fatal(err)
	}
	if stackCount != 2 || uniqueIDs != 2 || quantity != 10 {
		t.Fatalf("split stack persisted rows=%d unique IDs=%d quantity=%d", stackCount, uniqueIDs, quantity)
	}
}
