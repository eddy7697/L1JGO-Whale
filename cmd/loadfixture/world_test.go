package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/system"
	"github.com/l1jgo/server/internal/world"
)

func TestWorldManifestRealMaps(t *testing.T) {
	root := filepath.Join("..", "..")
	m, err := data.LoadMapData(filepath.Join(root, "data/yaml/map_list.yaml"), filepath.Join(root, "map"))
	if err != nil {
		t.Fatal(err)
	}
	npcs, err := data.LoadNpcTable(filepath.Join(root, "data/yaml/npc_list.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	regions, err := originalHostileRegions(root, npcs)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{100, 300, 500, 1000} {
		for _, layout := range []string{"spread", "hotspot"} {
			t.Run(layout+"-"+strconv.Itoa(n), func(t *testing.T) {
				f, spawns, err := makeWorldManifest(options{clients: n, prefix: "load", worldLayout: layout, source: root})
				if err != nil {
					t.Fatal(err)
				}
				roles := map[string]int{}
				seen := map[fixturePoint]bool{}
				hot := 0
				maps := map[int16]bool{}
				for _, a := range f.Actors {
					patch := a.fixturePoint
					patch.X -= int32(a.Index % 2)
					if !outsideHostileRegions(patch, regions) {
						t.Fatalf("actor %d overlaps original hostile spawn territory", a.Index)
					}
					outPatch := a.Teleport
					outPatch.X -= int32(a.Index % 2)
					if a.Role == "move" && !outsideHostileRegions(outPatch, regions) && !entirePatchSafety(m, outPatch) {
						t.Fatalf("actor %d unsafe teleport destination", a.Index)
					}
					if seen[a.fixturePoint] {
						t.Fatalf("duplicate position %v", a.fixturePoint)
					}
					seen[a.fixturePoint] = true
					if !m.IsPassablePoint(a.MapID, a.X, a.Y) {
						t.Fatalf("blocked actor%v", a)
					}
					if a.Observer < 0 || a.Observer >= n || f.Actors[a.Observer].MapID != a.MapID {
						t.Fatal("invalid observer")
					}
					if a.BookmarkHome != 2 || a.BookmarkOut != 1 {
						t.Fatalf("actor%d missing recovery bookmarks", a.Index)
					}
					if a.Role == "trade" && a.Heading != 2+4*(a.Index%2) {
						t.Fatalf("trade actor%d is not facing partner", a.Index)
					}
					roles[a.Role]++
					maps[a.MapID] = true
					if a.Hotspot {
						hot++
					}
				}
				if len(maps) < 2 {
					t.Errorf("expected real map distribution, got%v", maps)
				}
				for role, want := range map[string]int{"pve": n / 2, "move": n / 5, "npc": n / 10, "trade": n / 10, "warehouse": n / 20, "social": n / 20} {
					if roles[role] != want {
						t.Errorf("role%s got%d want%d", role, roles[role], want)
					}
				}
				if layout == "hotspot" && hot != n*3/10 {
					t.Errorf("hotspot%d", hot)
				}
				// Exercise the same point-spawn collision search used at startup.
				// Service NPCs must retain their planned positions even after every
				// member of each three-monster row has occupied its actual tile.
				ws := world.NewState()
				seenMob := false
				spawnIDs := map[int32]bool{}
				for _, s := range spawns {
					if spawnIDs[s.ID] {
						t.Fatalf("duplicate spawn ID %d", s.ID)
					}
					spawnIDs[s.ID] = true
					if s.Source == "mob" {
						seenMob = true
					}
					if s.Source == "npc" && seenMob {
						t.Fatal("service NPC follows added monsters")
					}
					rule := system.NpcSpawnRule{MapID: s.MapID, X: s.X, Y: s.Y, Count: s.Count}
					if s.Spread == "point" {
						rule.Count = 1
					}
					for member := 0; member < s.Count; member++ {
						x, y, ok := system.FindNpcSpawnPoint(rule, ws, m, 0, nil)
						if !ok {
							t.Fatalf("fixture spawn %d cannot be placed", s.ID)
						}
						if s.Source == "npc" && (x != s.X || y != s.Y) {
							t.Fatalf("service NPC %d relocated from (%d,%d) to (%d,%d)", s.ID, s.X, s.Y, x, y)
						}
						ws.AddNpc(&world.NpcInfo{ID: world.NextNpcID(), MapID: s.MapID, X: x, Y: y})
					}
					if !m.IsPassablePoint(s.MapID, s.X, s.Y) {
						t.Fatalf("blocked spawn%v", s)
					}
				}
				t.Logf("actors=%d maps=%v hotspot=%d spawns=%d first=%+v", n, maps, hot, len(spawns), f.Actors[0])
			})
		}
	}
}

func TestWorldShopPricesMatchOriginalData(t *testing.T) {
	catalog, err := data.LoadShopTable(filepath.Join("..", "..", "data/yaml/shop_list.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	shop := catalog.Get(70008)
	if shop == nil {
		t.Fatal("fixture merchant removed")
	}
	buy, sell := int32(-1), int32(-1)
	for _, it := range shop.SellingItems {
		if it.ItemID == 40010 {
			buy = it.SellingPrice
		}
	}
	for _, it := range shop.PurchasingItems {
		if it.ItemID == 40010 {
			sell = it.PurchasingPrice
		}
	}
	if buy != 37 || sell != 18 {
		t.Fatalf("fixture prices stale: buy%d sell%d", buy, sell)
	}
}

func TestWorldFixturePostgres(t *testing.T) {
	if os.Getenv("L1JGO_LOAD_DSN") == "" {
		t.Skip("requires fresh disposable l1jload database")
	}
	t.Setenv("TESTBOT_PASSWORD", "world-fixture-test-password")
	o := options{mode: "seed", prefix: "load", clients: 100, slots: 32, runtime: filepath.Join(t.TempDir(), "runtime"), worldLayout: "hotspot", source: filepath.Join("..", "..")}
	if err := run(o); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(context.Background(), os.Getenv("L1JGO_LOAD_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var accounts, characters, items int
	if err = pool.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM accounts),(SELECT count(*) FROM characters),(SELECT count(*) FROM character_items)`).Scan(&accounts, &characters, &items); err != nil {
		t.Fatal(err)
	}
	if accounts != 100 || characters != 100 || items != 3200 {
		t.Fatalf("seed mismatch %d/%d/%d", accounts, characters, items)
	}
	var equipped int
	if err = pool.QueryRow(context.Background(), `SELECT count(*) FROM character_items WHERE equipped AND enchant_lvl=0 AND equip_slot IN (1,2,4,6,11)`).Scan(&equipped); err != nil || equipped != 250 {
		t.Fatal("normal PvE equipment missing", equipped, err)
	}
	base, err := data.LoadSpawnList(filepath.Join(o.source, "data/yaml/spawn_list.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	augmented, err := data.LoadSpawnList(filepath.Join(o.runtime, "data/yaml/spawn_list.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(augmented) != len(base)+95 {
		t.Fatalf("original world replaced: %d -> %d", len(base), len(augmented))
	}
	for i := range base {
		if base[i] != augmented[i] {
			t.Fatalf("changed base spawn%d", i)
		}
	}
	if err = run(o); err == nil {
		t.Fatal("reseed nonempty DB accepted")
	}
	// Simulate a complete protocol ledger, then independently corrupt persistence.
	holdings := make([]worldHolding, 100)
	for i := range holdings {
		holdings[i] = worldHolding{Actor: i, Account: fmt.Sprintf("load%03d", i), CharName: fmt.Sprintf("load%03d", i), CharID: 10000 + i, Role: fixtureRole(i), Inventory: map[int32]int64{}, StartInv: map[int32]int64{}}
	}
	rows, err := pool.Query(context.Background(), `SELECT actor,item_id,sum(count) FROM world_fixture_initial GROUP BY actor,item_id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var actor int
		var item int32
		var n int64
		if err = rows.Scan(&actor, &item, &n); err != nil {
			t.Fatal(err)
		}
		holdings[actor].Inventory[item] = n
		holdings[actor].StartInv[item] = n
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	catalog, err := loadWorldPacketCatalog(o.source)
	if err != nil {
		t.Fatal(err)
	}
	objectRows, err := pool.Query(context.Background(), `SELECT char_id-10000,obj_id,item_id,count,equipped FROM character_items`)
	if err != nil {
		t.Fatal(err)
	}
	weights := make([]int32, 100)
	for objectRows.Next() {
		var actor int
		var obj worldObjectHolding
		if err = objectRows.Scan(&actor, &obj.ObjectID, &obj.ItemID, &obj.Count, &obj.Equipped); err != nil {
			t.Fatal(err)
		}
		info := catalog.items.Get(obj.ItemID)
		if obj.Equipped && (!info.UseMage || info.MinLevel > 50 || (info.MaxLevel != 0 && info.MaxLevel < 50)) {
			t.Fatalf("illegal fixture equipment %d", obj.ItemID)
		}
		weights[actor] += world.StackWeight(info.Weight, int32(obj.Count))
		obj.Name, obj.Gfx, obj.Desc, obj.Bless = info.Name, uint16(info.InvGfx), uint16(info.ItemDescID), 1
		obj.Candidates = catalog.candidates(obj)
		obj.Ambiguous = len(obj.Candidates) > 1
		holdings[actor].Objects = append(holdings[actor].Objects, obj)
	}
	objectRows.Close()
	if err = objectRows.Err(); err != nil {
		t.Fatal(err)
	}
	for actor, weight := range weights {
		// Verify the actual seeded catalog weights, not a separately invented inventory.
		if weight*100 >= world.MaxWeight(8, 16)*45 {
			t.Fatalf("actor %d starts above cleanup threshold: weight %d", actor, weight)
		}
	}
	t.Logf("initial inventory display weight=%d, base capacity=%d", weights[0], world.MaxWeight(8, 16))
	report, err := json.Marshal(map[string]any{"scenario": "world", "clients": 100, "holdings": holdings, "asset_checks": []map[string]any{{"name": "fixture-baseline", "ok": true}}})
	if err != nil {
		t.Fatal(err)
	}
	o.mode = "verify"
	o.report = filepath.Join(t.TempDir(), "bot.json")
	if err = os.WriteFile(o.report, report, 0600); err != nil {
		t.Fatal(err)
	}
	if err = run(o); err != nil {
		t.Fatal(err)
	}
	for _, mutation := range []struct{ breakSQL, repairSQL string }{
		{`UPDATE character_items SET count=count+1 WHERE char_id=10000 AND item_id=40308`, `UPDATE character_items SET count=count-1 WHERE char_id=10000 AND item_id=40308`},
		{`UPDATE character_items SET obj_id=1000000 WHERE char_id=10001 AND item_id=40308`, `UPDATE character_items SET obj_id=1000100 WHERE char_id=10001 AND item_id=40308`},
		{`UPDATE accounts SET online=true WHERE name='load000'`, `UPDATE accounts SET online=false WHERE name='load000'`},
		{`INSERT INTO economic_wal(tx_type,from_char,to_char,item_id,count) VALUES('trade',10000,10001,40010,1)`, `UPDATE economic_wal SET processed=true`},
	} {
		if _, err = pool.Exec(context.Background(), mutation.breakSQL); err != nil {
			t.Fatal(err)
		}
		if err = run(o); err == nil {
			t.Fatal("corruption went undetected", mutation.breakSQL)
		}
		if _, err = pool.Exec(context.Background(), mutation.repairSQL); err != nil {
			t.Fatal(err)
		}
	}
	if err = run(o); err != nil {
		t.Fatal(err)
	}
}
