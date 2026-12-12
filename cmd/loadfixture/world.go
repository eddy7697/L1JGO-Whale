package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/persist"
	"github.com/l1jgo/server/internal/scripting"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
	"golang.org/x/crypto/bcrypt"
	"gopkg.in/yaml.v3"
)

// The fixture has its own wire schema; testbot must validate the manifest instead
// of importing this executable or inferring a layout from the number of clients.
type fixturePoint struct {
	MapID int16 `json:"map_id"`
	X     int32 `json:"x"`
	Y     int32 `json:"y"`
}

type fixtureGear struct {
	ItemID int32           `json:"item_id"`
	Slot   world.EquipSlot `json:"equip_slot"`
}

// Ordinary unenchanted, mage-compatible equipment from the original catalog.
// It replaces filler inventory slots; all bonuses are applied by normal login.
var worldPvEGear = []fixtureGear{{131, world.SlotWeapon}, {20111, world.SlotArmor}, {20063, world.SlotCloak}, {20002, world.SlotHelm}, {20192, world.SlotBoots}}

type fixtureActor struct {
	fixturePoint
	Index        int          `json:"index"`
	Role         string       `json:"role"`
	Heading      int          `json:"heading"`
	Hotspot      bool         `json:"hotspot"`
	Observer     int          `json:"observer_index"`
	Partner      *int         `json:"partner_index"`
	Shop         int          `json:"shop_npc"`
	Sell         int          `json:"sell_npc"`
	Warehouse    int          `json:"warehouse_npc"`
	Teleport     fixturePoint `json:"teleport_to"`
	BookmarkOut  int32        `json:"bookmark_out,omitempty"`
	BookmarkHome int32        `json:"bookmark_home,omitempty"`
}
type fixtureNPC struct {
	SpawnID  int32 `json:"spawn_id,omitempty"`
	ObjectID int32 `json:"object_id,omitempty"`
	fixturePoint
	Role          string `json:"role"`
	NpcID         int32  `json:"npc_id"`
	Gfx           int32  `json:"gfx_id"`
	CastleTaxRate int32  `json:"castle_tax_rate,omitempty"`
}
type fixtureManifest struct {
	Schema      int               `json:"schema_version"`
	Prefix      string            `json:"account_prefix"`
	PasswordEnv string            `json:"password_env"`
	Think       map[string][2]int `json:"think_time_ms"`
	Items       map[string]int    `json:"items"`
	Skills      map[string]int    `json:"skills"`
	Mobs        []map[string]any  `json:"mob_templates"`
	NPCs        []fixtureNPC      `json:"npcs"`
	Actors      []fixtureActor    `json:"actors"`
}

func fixtureRole(i int) string {
	switch i % 20 {
	case 0, 1, 2, 3, 4, 5, 6, 7, 8, 9:
		return "pve"
	case 10, 11, 12, 13:
		return "move"
	case 14, 15:
		return "npc"
	case 16, 17:
		return "trade"
	case 18:
		return "warehouse"
	default:
		return "social"
	}
}

// Six real tiles per pair: two starting positions, two walking positions and
// two NPC positions. No map tiles or movement flags are rewritten for load tests.
func pairPatch(m *data.MapDataTable, p fixturePoint) bool { return movementPatch(m, p, false) }
func movementPatch(m *data.MapDataTable, p fixturePoint, allowSafety bool) bool {
	for dx := int32(0); dx < 3; dx++ {
		for dy := int32(0); dy < 2; dy++ {
			x, y := p.X+dx, p.Y+dy
			if !m.IsInMap(p.MapID, x, y) || !m.IsPassablePoint(p.MapID, x, y) || (!allowSafety && m.IsSafetyZone(p.MapID, x, y)) {
				return false
			}
			if dx < 2 && (!m.IsPassable(p.MapID, x, y, 2) || !m.IsPassable(p.MapID, x+1, y, 6)) {
				return false
			}
			if dy == 0 && (!m.IsPassable(p.MapID, x, y, 4) || !m.IsPassable(p.MapID, x, y+1, 0)) {
				return false
			}
		}
	}
	return true
}

func worldPositions(m *data.MapDataTable, pairs int, layout string, regions []worldHostileRegion) ([]fixturePoint, map[int]bool, error) {
	points := make([]fixturePoint, pairs)
	hot := map[int]bool{}
	var hotspot []fixturePoint
	if layout == "hotspot" {
		needed := pairs * 3 / 10
		// A 40x40 region fits entirely in a central observer's 20-tile range.
		// Search real outdoor terrain deterministically and retain the best patch.
		for _, id := range []int16{0, 4} {
			info := m.GetInfo(id)
			if info == nil {
				continue
			}
			for y := info.StartY + 2; y+40 <= info.EndY; y += 20 {
				for x := info.StartX + 2; x+40 <= info.EndX; x += 20 {
					var candidates []fixturePoint
					for dy := int32(0); dy < 38; dy += 2 {
						for dx := int32(0); dx < 38; dx += 3 {
							p := fixturePoint{id, x + dx, y + dy}
							if outsideHostileRegions(p, regions) && pairPatch(m, p) {
								candidates = append(candidates, p)
							}
						}
					}
					if len(candidates) > len(hotspot) {
						hotspot = candidates
					}
					if len(hotspot) >= needed {
						break
					}
				}
				if len(hotspot) >= needed {
					break
				}
			}
			if len(hotspot) >= needed {
				break
			}
		}
		if len(hotspot) < needed {
			return nil, nil, fmt.Errorf("real hotspot has %d pairs, need %d", len(hotspot), needed)
		}
		hotspot = hotspot[:needed]
		j := 0
		for i := 0; i < pairs; i++ {
			if (i*7)%pairs < needed {
				points[i] = hotspot[j]
				hot[i] = true
				j++
			}
		}
		if j != needed {
			return nil, nil, fmt.Errorf("hotspot permutation not coprime")
		}
	}
	var spread []fixturePoint
	for _, id := range []int16{0, 4} {
		info := m.GetInfo(id)
		if info == nil {
			continue
		}
		for y := info.StartY + 4; y+4 < info.EndY; y += 8 {
			for x := info.StartX + 4; x+4 < info.EndX; x += 8 {
				p := fixturePoint{id, x, y}
				blocked := false
				for _, h := range hotspot {
					if h.MapID == id && absCoord(x-h.X) < 45 && absCoord(y-h.Y) < 45 {
						blocked = true
						break
					}
				}
				for _, prior := range spread {
					if prior.MapID == id && absCoord(x-prior.X) < 24 && absCoord(y-prior.Y) < 24 {
						blocked = true
						break
					}
				}
				if !blocked && outsideHostileRegions(p, regions) && pairPatch(m, p) {
					spread = append(spread, p)
				}
			}
		}
	}
	if len(spread) < pairs-len(hot) {
		return nil, nil, fmt.Errorf("only %d passable spread pairs", len(spread))
	}
	// Interleave maps rather than placing all low-count runs on the first map.
	sort.SliceStable(spread, func(i, j int) bool {
		a, b := spread[i], spread[j]
		ka := int64(a.X)*31 + int64(a.Y)*131 + int64(a.MapID)*997
		kb := int64(b.X)*31 + int64(b.Y)*131 + int64(b.MapID)*997
		return ka%104729 < kb%104729
	})
	// Guarantee both real maps participate when each has suitable terrain.
	byMap := map[int16][]fixturePoint{}
	for _, p := range spread {
		byMap[p.MapID] = append(byMap[p.MapID], p)
	}
	spread = nil
	for index := 0; index < len(byMap[0]) || index < len(byMap[4]); index++ {
		for _, id := range []int16{0, 4} {
			if index < len(byMap[id]) {
				spread = append(spread, byMap[id][index])
			}
		}
	}
	j := 0
	for i := range points {
		if !hot[i] {
			points[i] = spread[j]
			j++
		}
	}
	return points, hot, nil
}
func absCoord(x int32) int32 {
	if x < 0 {
		return -x
	}
	return x
}

func makeWorldManifest(o options) (fixtureManifest, []data.SpawnEntry, error) {
	m, err := data.LoadMapData(filepath.Join(o.source, "data/yaml/map_list.yaml"), filepath.Join(o.source, "map"))
	if err != nil {
		return fixtureManifest{}, nil, err
	}
	npcs, err := data.LoadNpcTable(filepath.Join(o.source, "data/yaml/npc_list.yaml"))
	if err != nil {
		return fixtureManifest{}, nil, err
	}
	regions, err := originalHostileRegions(o.source, npcs)
	if err != nil {
		return fixtureManifest{}, nil, err
	}
	points, hot, err := worldPositions(m, o.clients/2, o.worldLayout, regions)
	if err != nil {
		return fixtureManifest{}, nil, err
	}
	castles, err := data.LoadCastleTable(filepath.Join(o.source, "data/yaml/castles.yaml"))
	if err != nil {
		return fixtureManifest{}, nil, err
	}
	f := fixtureManifest{Schema: 1, Prefix: o.prefix, PasswordEnv: "L1JGO_BOT_PASSWORD", Think: map[string][2]int{"pve": {1200, 2500}, "move": {200, 400}, "npc": {3000, 8000}, "trade": {5000, 15000}, "warehouse": {8000, 20000}, "social": {4000, 12000}}, Items: map[string]int{"gold": 40308, "heal_potion": 40010, "shop_buy": 40010, "shop_sell": 0, "trade_item": 40010, "wh_item": 40010, "wh_fee": 30, "swap_weapon_a": 1, "swap_weapon_b": 2}, Skills: map[string]int{"heal": 1, "attack": 10}}
	f.Items["shop_buy_price"], f.Items["shop_sell"], f.Items["shop_sell_price"] = 37, 40010, 18
	// One buy supplies one potion to drink and one to sell, keeping the NPC
	// cohort active through a two-hour run without changing server item rules.
	f.Items["shop_buy_qty"] = 2
	f.Items["teleport_scroll"], f.Items["teleport_every"] = 40100, 400
	mob := npcs.Get(45156)
	if mob == nil {
		return f, nil, fmt.Errorf("missing mob45156")
	}
	f.Mobs = []map[string]any{{"npc_id": mob.NpcID, "gfx_id": mob.GfxID, "name_id": mob.NameID, "respawn_s": 5}}
	var spawns []data.SpawnEntry
	for pair, p := range points {
		shop, wh := -1, -1
		for n, id := range []int32{70008, 60001} {
			t := npcs.Get(id)
			if t == nil {
				return f, nil, fmt.Errorf("missing npc%d", id)
			}
			np := fixturePoint{p.MapID, p.X + 2, p.Y + int32(n)}
			role := "merchant"
			if n == 1 {
				role = "warehouse"
			}
			if n == 0 {
				shop = len(f.NPCs)
			} else {
				wh = len(f.NPCs)
			}
			tax := int32(0)
			// Eddy 70008 不屬於任一城鎮，即使生成在城內也不課城堡稅。
			if id != 70008 && castles.GetCastleIDByArea(np.X, np.Y, np.MapID) > 0 {
				tax = 10
			}
			f.NPCs = append(f.NPCs, fixtureNPC{fixturePoint: np, Role: role, NpcID: id, Gfx: t.GfxID, CastleTaxRate: tax})
			// Commerce uses both services; PvE can replenish ordinary potions
			// from the original merchant through the normal purchase protocol.
			if fixtureRole(pair*2) == "npc" || fixtureRole(pair*2) == "warehouse" || (fixtureRole(pair*2) == "pve" && n == 0) {
				f.NPCs[len(f.NPCs)-1].SpawnID = 1000000 + int32(len(spawns))
				spawns = append(spawns, data.SpawnEntry{ID: 1000000 + int32(len(spawns)), Source: "npc", NpcID: id, MapID: np.MapID, X: np.X, Y: np.Y, Count: 1, Heading: 6})
			}
		}
		for k := 0; k < 2; k++ {
			i := pair*2 + k
			pos := fixturePoint{p.MapID, p.X + int32(k), p.Y}
			partner := i ^ 1
			a := fixtureActor{fixturePoint: pos, Index: i, Role: fixtureRole(i), Heading: 4, Hotspot: hot[pair], Observer: partner, Shop: shop, Sell: -1, Warehouse: wh, Teleport: pos, BookmarkOut: 1, BookmarkHome: 2}
			if a.Role == "npc" {
				a.Sell = shop
			}
			if a.Role == "trade" {
				a.Heading = 2 + 4*k // Trade finds the adjacent character in the facing direction.
			}
			if a.Role == "trade" || a.Role == "social" {
				a.Partner = &partner
			}
			f.Actors = append(f.Actors, a)
			if a.Role == "pve" {
				spawns = append(spawns, data.SpawnEntry{ID: 1000000 + int32(len(spawns)), Source: "mob", NpcID: mob.NpcID, MapID: p.MapID, X: p.X + int32(k), Y: p.Y + 1, Count: 3, Heading: 0, RespawnDelay: 5, MinRespawnDelay: 5, MaxRespawnDelay: 5, RespawnScreen: true, MovementDist: 3, Spread: "point"})
			}
		}
	}
	// Each moving actor gets a distinct passable destination on the other map.
	// Keep it away from all cohort starting/walking/NPC cells.
	used := map[fixturePoint]bool{}
	for _, p := range points {
		for dx := int32(-2); dx <= 4; dx++ {
			for dy := int32(-2); dy <= 4; dy++ {
				used[fixturePoint{p.MapID, p.X + dx, p.Y + dy}] = true
			}
		}
	}
	for i := 0; i < len(f.Actors); i += 2 {
		a := &f.Actors[i]
		if a.Role != "move" {
			continue
		}
		id := int16(0)
		if a.MapID == 0 {
			id = 4
		}
		info := m.GetInfo(id)
		found := false
		for y := info.StartY + 4; y < info.EndY-4 && !found; y += 3 {
			for x := info.StartX + 4; x < info.EndX-4; x += 3 {
				p := fixturePoint{id, x, y}
				if used[p] || !movementPatch(m, p, true) || (!outsideHostileRegions(p, regions) && !entirePatchSafety(m, p)) {
					continue
				}
				// Paired observers travel together and stay adjacent after transfer.
				for k := 0; k < 2; k++ {
					actor := &f.Actors[i+k]
					actor.Teleport = fixturePoint{id, x + int32(k), y}
					actor.BookmarkOut = 1
					actor.BookmarkHome = 2
				}
				for dx := int32(-2); dx <= 4; dx++ {
					for dy := int32(-2); dy <= 4; dy++ {
						used[fixturePoint{id, x + dx, y + dy}] = true
					}
				}
				found = true
				break
			}
		}
		if !found {
			return f, nil, fmt.Errorf("no real teleport destination for actor%d", i)
		}
	}
	// Reserve service NPC tiles before placing any added monsters. A point mob
	// row with Count > 1 still needs collision relocation for its extra members;
	// interleaving pairs lets those members claim a later pair's merchant tile.
	// This changes only the order of appended fixture rows, never the original
	// world rows, NPC templates, counts, AI, respawns, or collision rules.
	sort.SliceStable(spawns, func(i, j int) bool {
		return spawns[i].Source == "npc" && spawns[j].Source != "npc"
	})
	return f, spawns, nil
}

func copyWorldTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, e os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if e.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlink in fixture source: %s", path)
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if e.IsDir() {
			return os.MkdirAll(target, 0755)
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, in)
		closeErr := out.Close()
		if err != nil {
			return err
		}
		return closeErr
	})
}

func runWorldFixture(ctx context.Context, pool *pgxpool.Pool, o options) error {
	if (o.worldLayout != "spread" && o.worldLayout != "hotspot") || o.clients%20 != 0 || o.slots < 13 {
		return fmt.Errorf("world fixture needs spread/hotspot, clients divisible by20, slots>=13 for normal equipment")
	}
	if o.mode == "verify" {
		return verifyWorldFixture(ctx, pool, o)
	}
	if len(os.Getenv("TESTBOT_PASSWORD")) < 8 {
		return fmt.Errorf("TESTBOT_PASSWORD too short")
	}
	var tables int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_schema='public'`).Scan(&tables); err != nil {
		return err
	}
	if tables != 0 {
		return fmt.Errorf("refusing nonempty world database")
	}
	f, spawns, err := makeWorldManifest(o)
	if err != nil {
		return err
	}
	if o.runtime == "" {
		return fmt.Errorf("runtime required")
	}
	if err = os.Mkdir(o.runtime, 0755); err != nil {
		return err
	}
	for _, dir := range []string{"data/yaml", "data/xml", "data/dialogs", "map", "scripts"} {
		if err = copyWorldTree(filepath.Join(o.source, dir), filepath.Join(o.runtime, dir)); err != nil {
			return err
		}
	}
	spawnPath := filepath.Join(o.runtime, "data/yaml/spawn_list.yaml")
	file, err := os.OpenFile(spawnPath, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	// Append rows under the existing spawns root without changing any original row.
	for _, s := range spawns {
		raw, e := yaml.Marshal([]data.SpawnEntry{s})
		if e != nil {
			file.Close()
			return e
		}
		indented := "\n    " + strings.ReplaceAll(strings.TrimSuffix(string(raw), "\n"), "\n", "\n    ") + "\n"
		if _, e = file.WriteString(indented); e != nil {
			file.Close()
			return e
		}
	}
	if err = file.Close(); err != nil {
		return err
	}
	if _, err = data.LoadSpawnList(spawnPath); err != nil {
		return fmt.Errorf("validate augmented world: %w", err)
	}
	raw, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(o.runtime, "world-manifest.json"), raw, 0600); err != nil {
		return err
	}
	if err = writeWorldTopology(o, f, spawns); err != nil {
		return err
	}
	if err = persist.RunMigrations(ctx, pool); err != nil {
		return err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(os.Getenv("TESTBOT_PASSWORD")), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `CREATE TABLE world_fixture_marker (manifest jsonb NOT NULL, slots int NOT NULL); CREATE TABLE world_fixture_initial (actor int,item_id int,count bigint)`); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO world_fixture_marker VALUES($1,$2)`, string(raw), o.slots); err != nil {
		return err
	}
	engine, err := scripting.NewEngine(filepath.Join(o.source, "scripts"), zap.NewNop())
	if err != nil {
		return err
	}
	fixtureExp := engine.ExpForLevel(50)
	engine.Close()
	if fixtureExp <= 0 {
		return fmt.Errorf("invalid level50 experience from original scripts")
	}
	for _, a := range f.Actors {
		batch := &pgx.Batch{}
		account, name := fmt.Sprintf("%s%03d", o.prefix, a.Index), fmt.Sprintf("load%03d", a.Index)
		batch.Queue(`INSERT INTO accounts(name,password_hash) VALUES($1,$2)`, account, string(hash))
		// Ordinary level50 wizard: normal regeneration/cooldowns, no GM access.
		batch.Queue(`INSERT INTO characters(id,account_name,name,class_type,sex,class_id,str,dex,con,wis,cha,intel,original_str,original_con,level,exp,hp,mp,max_hp,max_mp,x,y,map_id,heading,food,known_spells) VALUES($1,$2,$3,3,0,734,8,7,16,18,8,18,8,16,50,$8,500,500,500,500,$4,$5,$6,$7,225,'[1,10]')`, 10000+a.Index, account, name, a.X, a.Y, a.MapID, a.Heading, fixtureExp)
		if a.BookmarkHome != 0 {
			marks, e := json.Marshal([]persist.BookmarkRow{{ID: a.BookmarkOut, Name: "load-out", X: a.Teleport.X, Y: a.Teleport.Y, MapID: a.Teleport.MapID}, {ID: a.BookmarkHome, Name: "load-home", X: a.X, Y: a.Y, MapID: a.MapID}})
			if e != nil {
				return e
			}
			batch.Queue(`UPDATE characters SET bookmarks=$1 WHERE id=$2`, string(marks), 10000+a.Index)
		}
		for slot := 0; slot < o.slots; slot++ {
			item, count := 1, 1
			switch slot {
			case 0:
				item, count = 40308, 1000000
			case 1:
				item, count = 40010, 60
			case 2:
				item = 1
			case 3:
				item = 2
			case 4:
				item, count = 40056, 5
			case 5:
				item, count = 40100, 200
			case 6:
				item, count = 40015, 5
			case 7:
				item, count = 40013, 5
			}
			equipSlot := world.SlotNone
			if a.Role == "pve" && slot >= 8 && slot-8 < len(worldPvEGear) {
				gear := worldPvEGear[slot-8]
				item, equipSlot = int(gear.ItemID), gear.Slot
			}
			batch.Queue(`INSERT INTO character_items(char_id,item_id,count,bless,obj_id,equipped,equip_slot) VALUES($1,$2,$3,1,$4,$5,$6)`, 10000+a.Index, item, count, 1000000+a.Index*100+slot, equipSlot != world.SlotNone, int16(equipSlot))
			batch.Queue(`INSERT INTO world_fixture_initial VALUES($1,$2,$3)`, a.Index, item, count)
		}
		if err = tx.SendBatch(ctx, batch).Close(); err != nil {
			return err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{"actors": len(f.Actors), "layout": o.worldLayout, "added_spawns": len(spawns), "manifest": filepath.Join(o.runtime, "world-manifest.json")})
}

func writeWorldTopology(o options, f fixtureManifest, spawns []data.SpawnEntry) error {
	counts := map[string][]int{"all": {}, "spread": {}, "hotspot": {}}
	for _, a := range f.Actors {
		n := 0
		for _, b := range f.Actors {
			if b.Index != a.Index && a.MapID == b.MapID && absCoord(a.X-b.X) <= 20 && absCoord(a.Y-b.Y) <= 20 {
				n++
			}
		}
		counts["all"] = append(counts["all"], n)
		group := "spread"
		if a.Hotspot {
			group = "hotspot"
		}
		counts[group] = append(counts[group], n)
	}
	summary := map[string]any{}
	for group, v := range counts {
		sort.Ints(v)
		if len(v) == 0 {
			continue
		}
		summary[group] = map[string]int{"actors": len(v), "min": v[0], "p50": v[(len(v)-1)/2], "p95": v[(len(v)-1)*95/100], "max": v[len(v)-1]}
	}
	added := 0
	for _, s := range spawns {
		added += s.Count
	}
	raw, err := json.MarshalIndent(map[string]any{"layout": o.worldLayout, "clients": o.clients, "inventory_slots": o.slots, "added_npc_instances": added, "original_world_preserved": true, "placement_excludes_original_hostile_spawn_envelopes": true, "nearby_players_chebyshev_20": summary, "character": map[string]any{"class": "wizard", "level": 50, "str": 8, "dex": 7, "con": 16, "wis": 18, "cha": 8, "int": 18, "hp": 500, "mp": 500, "gm": false, "pve_equipment": worldPvEGear, "pve_equipment_enchant": 0}, "limitations": []string{"PvE uses original level15 lizardman45156 (HP160), three per actor; this does not represent every boss or large spell interaction.", "Hotspot covers a 40x40 area; edge actors see fewer neighbors than central actors.", "One machine hosts server, PostgreSQL container and bots; network delay is excluded."}}, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(o.runtime, "world-topology.json"), raw, 0600)
}
