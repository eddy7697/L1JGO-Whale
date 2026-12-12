package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"
)

type worldHolding struct {
	Objects   []worldObjectHolding `json:"objects"`
	Actor     int                  `json:"actor"`
	Account   string               `json:"account"`
	CharName  string               `json:"char_name"`
	CharID    int                  `json:"char_id"`
	Role      string               `json:"role"`
	Inventory map[int32]int64      `json:"inventory"`
	Warehouse map[int32]int64      `json:"warehouse"`
	StartInv  map[int32]int64      `json:"start_inventory"`
	StartWh   map[int32]int64      `json:"start_warehouse"`
	NetEvents map[int32]int64      `json:"net_events"`
}

func sameWorldCounts(label string, got, want map[int32]int64) error {
	for id, n := range got {
		if id <= 0 || n < 0 || n != want[id] {
			return fmt.Errorf("%s item%d got%d want%d", label, id, n, want[id])
		}
	}
	for id, n := range want {
		if id <= 0 || n < 0 || n != got[id] {
			return fmt.Errorf("%s item%d got%d want%d", label, id, got[id], n)
		}
	}
	return nil
}

func verifyWorldFixture(ctx context.Context, pool *pgxpool.Pool, o options) error {
	raw, err := os.ReadFile(o.report)
	if err != nil {
		return fmt.Errorf("world report required: %w", err)
	}
	var report struct {
		Scenario    string         `json:"scenario"`
		Clients     int            `json:"clients"`
		Holdings    []worldHolding `json:"holdings"`
		AssetChecks []struct {
			Name string `json:"name"`
			OK   bool   `json:"ok"`
		} `json:"asset_checks"`
	}
	if err = json.Unmarshal(raw, &report); err != nil {
		return err
	}
	if report.Scenario != "world" || report.Clients != o.clients || len(report.Holdings) != o.clients {
		return fmt.Errorf("incomplete world holdings: clients=%d rows=%d", report.Clients, len(report.Holdings))
	}
	var manifestRaw []byte
	var slots int
	if err = pool.QueryRow(ctx, `SELECT manifest,slots FROM world_fixture_marker`).Scan(&manifestRaw, &slots); err != nil {
		return fmt.Errorf("world marker missing: %w", err)
	}
	var manifest fixtureManifest
	if err = json.Unmarshal(manifestRaw, &manifest); err != nil {
		return err
	}
	if slots != o.slots || manifest.Prefix != o.prefix || len(manifest.Actors) != o.clients {
		return fmt.Errorf("world fixture parameters mismatch")
	}
	hot := 0
	for _, a := range manifest.Actors {
		if a.Hotspot {
			hot++
		}
	}
	if o.worldLayout == "hotspot" && hot != o.clients*3/10 || o.worldLayout == "spread" && hot != 0 {
		return fmt.Errorf("world layout mismatch")
	}
	var online, pending, invalid, duplicates, foreign, countAccounts, countChars int
	if err = pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM accounts WHERE online)+(SELECT count(*) FROM characters WHERE online_status),(SELECT count(*) FROM economic_wal WHERE NOT processed),(SELECT count(*) FROM accounts),(SELECT count(*) FROM characters)`).Scan(&online, &pending, &countAccounts, &countChars); err != nil {
		return err
	}
	if online != 0 {
		return fmt.Errorf("%d accounts/characters still online; wait for persistence", online)
	}
	if pending != 0 || countAccounts != o.clients || countChars != o.clients {
		return fmt.Errorf("world ownership/WAL mismatch accounts%d chars%d pending%d", countAccounts, countChars, pending)
	}
	const assets = `SELECT item_id,count::bigint,obj_id FROM character_items UNION ALL SELECT item_id,count::bigint,item_obj_id FROM warehouse_items`
	if err = pool.QueryRow(ctx, `SELECT count(*) FROM (`+assets+`)a WHERE count<=0 OR obj_id<=0`).Scan(&invalid); err != nil {
		return err
	}
	if err = pool.QueryRow(ctx, `SELECT count(*) FROM (SELECT obj_id FROM (`+assets+`)a GROUP BY obj_id HAVING count(*)>1)d`).Scan(&duplicates); err != nil {
		return err
	}
	if err = pool.QueryRow(ctx, `SELECT count(*) FROM warehouse_items w LEFT JOIN characters c ON c.account_name=w.account_name AND c.name=w.char_name WHERE c.id IS NULL OR w.wh_type<>3`).Scan(&foreign); err != nil {
		return err
	}
	if invalid != 0 || duplicates != 0 || foreign != 0 {
		return fmt.Errorf("invalid rows%d duplicate IDs%d invalid warehouse owners%d", invalid, duplicates, foreign)
	}
	initial, inventory, warehouse := map[int]map[int32]int64{}, map[int]map[int32]int64{}, map[int]map[int32]int64{}
	queries := []struct {
		sql  string
		dest map[int]map[int32]int64
	}{
		{`SELECT actor,item_id,sum(count) FROM world_fixture_initial GROUP BY actor,item_id`, initial},
		{`SELECT char_id-10000,item_id,sum(count) FROM character_items GROUP BY char_id,item_id`, inventory},
		{`SELECT c.id-10000,w.item_id,sum(w.count) FROM warehouse_items w JOIN characters c ON c.account_name=w.account_name AND c.name=w.char_name GROUP BY c.id,w.item_id`, warehouse},
	}
	for _, q := range queries {
		rows, e := pool.Query(ctx, q.sql)
		if e != nil {
			return e
		}
		for rows.Next() {
			var actor int
			var item int32
			var n int64
			if e = rows.Scan(&actor, &item, &n); e != nil {
				rows.Close()
				return e
			}
			if actor < 0 || actor >= o.clients {
				rows.Close()
				return fmt.Errorf("foreign actor%d", actor)
			}
			if q.dest[actor] == nil {
				q.dest[actor] = map[int32]int64{}
			}
			q.dest[actor][item] = n
		}
		rows.Close()
		if e = rows.Err(); e != nil {
			return e
		}
	}
	catalog, err := loadWorldPacketCatalog(o.source)
	if err != nil {
		return err
	}
	catalog.godot = o.godot
	catalog.useGroundDesc = o.useGroundDesc
	objects := map[int]map[int32]persistedWorldObject{}
	rows, err := pool.Query(ctx, `SELECT char_id-10000,obj_id,item_id,count,bless,identified,equipped FROM character_items`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var actor int
		var id int32
		var obj persistedWorldObject
		if err = rows.Scan(&actor, &id, &obj.ItemID, &obj.Count, &obj.Bless, &obj.Identified, &obj.Equipped); err != nil {
			rows.Close()
			return err
		}
		if objects[actor] == nil {
			objects[actor] = map[int32]persistedWorldObject{}
		}
		objects[actor][id] = obj
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	seen := map[int]bool{}
	for _, h := range report.Holdings {
		i := h.Actor
		if i < 0 || i >= o.clients || seen[i] || h.CharID != 10000+i || h.Account != fmt.Sprintf("%s%03d", o.prefix, i) || h.CharName != fmt.Sprintf("load%03d", i) || h.Role != manifest.Actors[i].Role {
			return fmt.Errorf("holdings identity mismatch for actor%d", i)
		}
		seen[i] = true
		if err = catalog.verifyObjects(i, h.Objects, objects[i], h.Inventory); err != nil {
			return err
		}
		initialGroup, e := catalog.grouped(initial[i])
		if e != nil {
			return e
		}
		inventoryGroup, e := catalog.grouped(inventory[i])
		if e != nil {
			return e
		}
		warehouseGroup, e := catalog.grouped(warehouse[i])
		if e != nil {
			return e
		}
		for _, check := range []struct {
			label     string
			got, want map[int32]int64
		}{{"initial", h.StartInv, initialGroup}, {"inventory", inventoryGroup, h.Inventory}, {"warehouse", warehouseGroup, h.Warehouse}, {"initial warehouse", h.StartWh, nil}} {
			if err = sameWorldCounts(fmt.Sprintf("actor%d %s", i, check.label), check.got, check.want); err != nil {
				return err
			}
		}
		expected := map[int32]int64{}
		for item, n := range h.StartInv {
			expected[item] = n
		}
		for item, n := range h.NetEvents {
			expected[item] += n
		}
		if err = sameWorldCounts(fmt.Sprintf("actor%d event ledger", i), h.Inventory, expected); err != nil {
			return err
		}
	}
	if len(report.AssetChecks) == 0 {
		return fmt.Errorf("missing operation conservation checks")
	}
	for _, c := range report.AssetChecks {
		if !c.OK {
			return fmt.Errorf("operation conservation failed: %s", c.Name)
		}
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{"passed": true, "clients": o.clients, "checked_holdings": len(seen), "pending_wal": pending, "duplicate_object_ids": duplicates, "invalid_rows": invalid, "invalid_warehouse_owners": foreign, "asset_checks": len(report.AssetChecks)})
}
