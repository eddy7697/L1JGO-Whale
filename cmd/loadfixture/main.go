// loadfixture prepares and verifies disposable databases for testbot_load.ps1.
// It never reads the normal server configuration or a default PostgreSQL DSN.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/l1jgo/server/internal/config"
	"github.com/l1jgo/server/internal/persist"
	"golang.org/x/crypto/bcrypt"
)

type options struct {
	useGroundDesc               bool
	godot                       bool // selected by the isolated server TOML, never inferred from observed items
	spawnSnapshot               string
	mode, prefix, runtime       string
	worldLayout, source, report string
	clients, slots              int
	withdrawals                 int64
}

func main() {
	var o options
	flag.StringVar(&o.mode, "mode", "seed", "seed, verify, or check-config")
	flag.StringVar(&o.prefix, "account-prefix", "load", "fixture account prefix")
	flag.StringVar(&o.runtime, "runtime", "", "isolated runtime directory for seed or world verification")
	flag.IntVar(&o.clients, "clients", 12, "even number of test accounts")
	flag.IntVar(&o.slots, "slots", 32, "inventory slots including gold and potion")
	flag.Int64Var(&o.withdrawals, "withdrawals", 0, "confirmed withdrawals including warmup")
	flag.StringVar(&o.worldLayout, "world-layout", "", "spread or hotspot; retain the original maps and world")
	flag.StringVar(&o.source, "source", ".", "repository containing original world data")
	flag.StringVar(&o.report, "report", "", "world bot report for post-logout verification")
	flag.StringVar(&o.spawnSnapshot, "spawn-snapshot", "", "startup service NPC identity snapshot for bind-world-npcs")
	flag.Parse()
	if err := run(o); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func validateDSN(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		return errors.New("L1JGO_LOAD_DSN must be an explicit postgres URL")
	}
	ip := net.ParseIP(u.Hostname())
	if ip == nil || !ip.IsLoopback() || u.Port() == "" {
		return errors.New("load fixture requires a numeric loopback host and explicit port")
	}
	if !regexp.MustCompile(`^/l1jload_[a-z0-9_]+$`).MatchString(u.Path) {
		return errors.New("database name must start with l1jload_")
	}
	// pgx parameters can override the apparent host/database. Permit only SSL mode.
	for key := range u.Query() {
		if key != "sslmode" {
			return fmt.Errorf("DSN parameter %q not allowed", key)
		}
	}
	return nil
}

func run(o options) error {
	if o.clients < 2 || o.clients > 1000 || o.clients%2 != 0 || o.slots < 2 || o.slots > 100 || o.withdrawals < 0 || !regexp.MustCompile(`^[a-z][a-z0-9_]{0,19}$`).MatchString(o.prefix) {
		return errors.New("invalid clients (2..1000 even), slots (2..100), prefix or withdrawals")
	}
	if o.mode == "bind-world-npcs" {
		return bindWorldNPCs(o)
	}
	if o.mode == "check-config" {
		return checkConfig(filepath.Join(o.runtime, "server.toml"), o.clients)
	}
	if o.mode == "plan" && (o.worldLayout == "spread" || o.worldLayout == "hotspot") {
		f, _, err := makeWorldManifest(o)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(f)
	}
	if o.mode != "seed" && o.mode != "verify" {
		return errors.New("mode must be seed or verify")
	}
	dsn := os.Getenv("L1JGO_LOAD_DSN")
	if err := validateDSN(dsn); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return errors.New("invalid load database configuration")
	}
	defer pool.Close()
	if o.worldLayout != "" {
		if o.mode == "verify" && o.runtime != "" {
			cfg, err := config.Load(filepath.Join(o.runtime, "server.toml"))
			if err != nil || cfg.Database.DSN != dsn {
				return errors.New("world verification requires the matching isolated server configuration")
			}
			o.godot = cfg.Godot.Enabled
			o.useGroundDesc = o.godot && !cfg.Godot.ItemDescNoGfxFallback
		}
		return runWorldFixture(ctx, pool, o)
	}
	if o.mode == "verify" {
		return verify(ctx, pool, o)
	}
	password := os.Getenv("TESTBOT_PASSWORD")
	if len(password) < 8 {
		return errors.New("TESTBOT_PASSWORD must contain at least 8 characters")
	}
	var tables int
	if err = pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_schema='public'`).Scan(&tables); err != nil {
		return err
	}
	if tables != 0 {
		return errors.New("refusing to seed a nonempty database")
	}
	if o.runtime == "" {
		return errors.New("seed requires a new runtime directory")
	}
	if err = os.Mkdir(o.runtime, 0755); err != nil {
		return fmt.Errorf("create new runtime: %w", err)
	}
	if err = persist.RunMigrations(ctx, pool); err != nil {
		return err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `CREATE TABLE load_fixture_marker (clients int NOT NULL, slots int NOT NULL, prefix text NOT NULL)`); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO load_fixture_marker VALUES ($1,$2,$3)`, o.clients, o.slots, o.prefix); err != nil {
		return err
	}
	for i := 0; i < o.clients; i++ {
		account, name := fmt.Sprintf("%s%03d", o.prefix, i), fmt.Sprintf("load%03d", i)
		x, y, h := position(i)
		if _, err = tx.Exec(ctx, `INSERT INTO accounts(name,password_hash) VALUES ($1,$2)`, account, string(hash)); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO characters(id,account_name,name,class_type,sex,class_id,str,dex,con,wis,cha,intel,original_str,original_con,level,hp,mp,max_hp,max_mp,x,y,map_id,heading,food) VALUES ($1,$2,$3,1,0,61,18,12,18,10,10,10,18,18,50,1000,100,1000,100,$4,$5,4,$6,225)`, 10000+i, account, name, x, y, h); err != nil {
			return err
		}
		for slot := 0; slot < o.slots; slot++ {
			item, count := 1, 1
			if slot == 0 {
				item, count = 40308, 1000000
			}
			if slot == 1 {
				item, count = 40010, 100
			}
			if _, err = tx.Exec(ctx, `INSERT INTO character_items(char_id,item_id,count,bless,obj_id) VALUES ($1,$2,$3,1,$4)`, 10000+i, item, count, 1000000+i*100+slot); err != nil {
				return err
			}
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	return writeWorld(o)
}

// Parse with the server's own loader, rather than trusting text substitutions.
func checkConfig(path string, clients int) error {
	cfg, err := config.Load(path)
	if err != nil {
		return errors.New("invalid isolated server configuration")
	}
	if err = validateDSN(cfg.Database.DSN); err != nil {
		return err
	}
	if cfg.Database.DSN != os.Getenv("L1JGO_LOAD_DSN") {
		return errors.New("server DSN does not match this disposable database")
	}
	host, port, err := net.SplitHostPort(cfg.Network.BindAddress)
	ip := net.ParseIP(host)
	if err != nil || ip == nil || !ip.IsLoopback() || port == "" || port == "0" {
		return errors.New("server must bind an explicit numeric loopback address and port")
	}
	if cfg.Server.MaxOnlineUsers < clients || cfg.Character.AutoCreateAccounts {
		return errors.New("invalid isolated account settings")
	}
	return nil
}

func position(i int) (x, y, h int) {
	p := i / 2
	x, y, h = 32020+(p%16)*12, 32020+(p/16)*12, 2
	if i%2 == 1 {
		x++
		h = 6
	}
	return
}

func writeWorld(o options) error {
	for _, dir := range []string{"data/yaml", "map"} {
		if err := os.MkdirAll(filepath.Join(o.runtime, dir), 0755); err != nil {
			return err
		}
	}
	var spawns strings.Builder
	spawns.WriteString("spawns:\n")
	for i := 0; i < o.clients; i += 2 {
		x, y, _ := position(i)
		fmt.Fprintf(&spawns, "  - {id: %d, source: npc, npc_id: 60001, map_id: 4, x: %d, y: %d, count: 1, heading: 4}\n", i+1, x, y+2)
	}
	files := map[string]string{
		"data/yaml/spawn_time_list.yaml": "spawn_times: []\n",
		"data/yaml/spawn_list.yaml":      spawns.String(), "data/yaml/spawn_extra_list.yaml": "spawns: []\n",
		"data/yaml/light_spawn_list.yaml": "[]\n", "data/yaml/door_spawn.yaml": "doors: []\n", "data/yaml/spawnlist_trap.yaml": "[]\n",
		"data/yaml/map_list.yaml": "maps:\n  - {map_id: 4, name: Isolated load fixture, start_x: 32000, end_x: 32511, start_y: 32000, end_y: 32511, usable_item: true, usable_skill: true, teleportable: true, escapable: true}\n",
		"map/4.txt":               strings.Repeat(strings.Repeat("31,", 511)+"31\n", 512),
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(o.runtime, name), []byte(content), 0600); err != nil {
			return err
		}
	}
	return nil
}

func verify(ctx context.Context, pool *pgxpool.Pool, o options) error {
	var clients, slots int
	var prefix string
	if err := pool.QueryRow(ctx, `SELECT clients,slots,prefix FROM load_fixture_marker`).Scan(&clients, &slots, &prefix); err != nil {
		return errors.New("missing fixture marker")
	}
	if clients != o.clients || slots != o.slots || prefix != o.prefix {
		return errors.New("fixture parameters do not match")
	}
	var online int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM accounts WHERE online) + (SELECT count(*) FROM characters WHERE online_status)`).Scan(&online); err != nil {
		return err
	}
	if online != 0 {
		return fmt.Errorf("%d characters still online; wait for logout persistence", online)
	}
	var pending, foreignOwners int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM economic_wal WHERE NOT processed`).Scan(&pending); err != nil {
		return err
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM warehouse_items w LEFT JOIN accounts a ON a.name=w.account_name LEFT JOIN characters c ON c.account_name=a.name AND c.name=w.char_name WHERE c.id IS NULL OR w.wh_type<>3`).Scan(&foreignOwners); err != nil {
		return err
	}
	if pending != 0 || foreignOwners != 0 {
		return fmt.Errorf("unprocessed WAL=%d invalid warehouse owners=%d", pending, foreignOwners)
	}
	const assets = `SELECT item_id,count::bigint,obj_id FROM character_items UNION ALL SELECT item_id,count::bigint,item_obj_id FROM warehouse_items`
	rows, err := pool.Query(ctx, `SELECT item_id,sum(count) FROM (`+assets+`) a GROUP BY item_id`)
	if err != nil {
		return err
	}
	totals := map[int]int64{}
	for rows.Next() {
		var id int
		var count int64
		if err = rows.Scan(&id, &count); err != nil {
			rows.Close()
			return err
		}
		totals[id] = count
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	expected := map[int]int64{40308: int64(clients)*1000000 - o.withdrawals*30, 40010: int64(clients) * 100}
	if slots > 2 {
		expected[1] = int64(clients * (slots - 2))
	}
	for id, count := range expected {
		if totals[id] != count {
			return fmt.Errorf("asset %d: got %d expected %d", id, totals[id], count)
		}
	}
	for id := range totals {
		if _, ok := expected[id]; !ok {
			return fmt.Errorf("unexpected asset %d", id)
		}
	}
	var invalid, duplicates int
	if err = pool.QueryRow(ctx, `SELECT count(*) FROM (`+assets+`) a WHERE count<=0 OR obj_id<=0`).Scan(&invalid); err != nil {
		return err
	}
	if err = pool.QueryRow(ctx, `SELECT count(*) FROM (SELECT obj_id FROM (`+assets+`) a GROUP BY obj_id HAVING count(*)>1) d`).Scan(&duplicates); err != nil {
		return err
	}
	if invalid != 0 || duplicates != 0 {
		return fmt.Errorf("invalid asset rows=%d duplicate object IDs=%d", invalid, duplicates)
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{"passed": true, "clients": clients, "inventory_slots": slots, "totals": totals, "withdrawals_including_warmup": o.withdrawals, "warehouse_fees": o.withdrawals * 30, "duplicate_object_ids": duplicates, "invalid_rows": invalid, "pending_wal": pending, "invalid_warehouse_owners": foreignOwners})
}
