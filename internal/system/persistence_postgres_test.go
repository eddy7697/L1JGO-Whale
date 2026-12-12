package system

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/l1jgo/server/internal/persist"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

// This test only accepts a fresh disposable loopback database; no fallback to
// server.toml or ordinary PostgreSQL environment variables is permitted.
func TestAutoSavePostgres(t *testing.T) {
	dsn := os.Getenv("L1JGO_LOAD_DSN")
	if dsn == "" {
		t.Skip("requires fresh disposable l1jload database")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" || !strings.HasPrefix(u.Path, "/l1jload_") {
		t.Fatal("requires isolated loopback database")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var tables int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_schema='public'`).Scan(&tables); err != nil || tables != 0 {
		t.Fatal("requires empty disposable database", tables, err)
	}
	if err := persist.RunMigrations(ctx, pool); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO accounts(name,password_hash) VALUES('loadsave','test-only-no-login')`)
	ws := world.NewState()
	players := make([]*world.PlayerInfo, 2)
	for i := range players {
		id := int32(10001 + i)
		name := fmt.Sprintf("save%d", i)
		exec(`INSERT INTO characters(id,account_name,name,class_type,sex,class_id,str,dex,con,wis,cha,intel,original_str,original_con,level,hp,mp,max_hp,max_mp,x,y,map_id,heading,food) VALUES($1,'loadsave',$2,3,0,734,8,7,16,18,8,18,8,16,50,500,500,500,500,32500,32500,4,4,225)`, id, name)
		exec(`INSERT INTO character_items(char_id,item_id,count,bless,obj_id) VALUES($1,40010,10,1,$2)`, id, 1000001+i)
		p := &world.PlayerInfo{SessionID: uint64(id), CharID: id, Name: name, ClassType: 3, ClassID: 734, Level: 50, HP: 300, MP: 250, MaxHP: 510, MaxMP: 500, Str: 10, OriginalStr: 8, OriginalCon: 16, Con: 16, Dex: 7, Wis: 18, Cha: 8, Intel: 18, Food: 225, X: 32501, Y: 32500, MapID: 4, Dirty: true, Inv: world.NewInventory(), KnownSpells: []int32{1, 10}, Bookmarks: []world.Bookmark{{ID: 1, Name: "home", X: 32500, Y: 32500, MapID: 4}}, MapTimeUsed: map[int]int{7: 20}, ActiveBuffs: map[int32]*world.ActiveBuff{2: {SkillID: 2, TicksLeft: 300, DeltaStr: 2, DeltaMaxHP: 10}}}
		p.Inv.AddItemWithID(int32(1000001+i), 40010, int32(9+2*i), "potion", 80, 3900, true, 1)
		players[i] = p
		ws.AddPlayer(p)
	}
	// The in-memory transfer is already applied. Saving one side must not
	// acknowledge the still-unsaved other participant of the WAL entry.
	exec(`INSERT INTO economic_wal(tx_type,from_char,to_char,item_id,count) VALUES('trade',10001,10002,40010,1)`)
	db := &persist.DB{Pool: pool}
	s := NewPersistenceSystem(ws, persist.NewCharacterRepo(db), persist.NewItemRepo(db), persist.NewBuffRepo(db), persist.NewWALRepo(db), zap.NewNop(), 4)
	tick := func(n int) {
		for i := 0; i < n; i++ {
			s.Update(200 * time.Millisecond)
		}
	}
	checkWAL := func(from, to, processed bool) {
		t.Helper()
		var f, b, p bool
		if err := pool.QueryRow(ctx, `SELECT from_saved,to_saved,processed FROM economic_wal`).Scan(&f, &b, &p); err != nil {
			t.Fatal(err)
		}
		if f != from || b != to || p != processed {
			t.Fatalf("premature/missing WAL acknowledgement: %v/%v/%v", f, b, p)
		}
	}
	tick(1)
	checkWAL(false, false, false)
	tick(1)
	checkWAL(true, false, false)
	if players[0].Dirty || !players[1].Dirty {
		t.Fatal("batch saved the wrong players")
	}
	tick(2)
	checkWAL(true, true, true)
	for _, p := range players {
		row, err := s.charRepo.LoadByName(ctx, p.Name)
		if err != nil {
			t.Fatal(err)
		}
		if row.HP != 300 || row.MP != 250 || row.Str != 8 || row.MaxHP != 500 || row.X != 32501 {
			t.Fatalf("character/buff baseline not preserved: %+v", row)
		}
		var marks, spells, maps bool
		if err := pool.QueryRow(ctx, `SELECT bookmarks->0->>'name'='home',known_spells='[1,10]'::jsonb,map_times->>'7'='20' FROM characters WHERE id=$1`, p.CharID).Scan(&marks, &spells, &maps); err != nil || !marks || !spells || !maps {
			t.Fatal("extended character state lost", marks, spells, maps, err)
		}
		buffs, err := s.buffRepo.LoadByCharID(ctx, p.CharID)
		if err != nil || len(buffs) != 1 || buffs[0].DeltaStr != 2 {
			t.Fatal("buff state lost", buffs, err)
		}
	}
	// Inject a definite inventory failure in this disposable database. Dirty
	// must survive; the replacement transaction must preserve prior inventory.
	exec(`CREATE FUNCTION fail_load_save() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.char_id=10001 THEN RAISE EXCEPTION 'injected save failure'; END IF; RETURN NEW; END $$; CREATE TRIGGER fail_load_save BEFORE INSERT ON character_items FOR EACH ROW EXECUTE FUNCTION fail_load_save()`)
	players[0].Dirty = true
	players[0].Inv.Items[0].Count = 8
	tick(4)
	if !players[0].Dirty {
		t.Fatal("failed save cleared Dirty")
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count FROM character_items WHERE char_id=10001`).Scan(&count); err != nil || count != 9 {
		t.Fatal("failed inventory replacement was not rolled back", count, err)
	}
	exec(`DROP TRIGGER fail_load_save ON character_items; DROP FUNCTION fail_load_save()`)
	tick(4)
	if players[0].Dirty {
		t.Fatal("failed player was not retried")
	}
	if err := pool.QueryRow(ctx, `SELECT count FROM character_items WHERE char_id=10001`).Scan(&count); err != nil || count != 8 {
		t.Fatal("retry did not persist inventory", count, err)
	}
	// Shutdown / explicit save must persist even clean players immediately.
	players[0].HP = 222
	if err := s.SaveAllPlayersWithError(); err != nil {
		t.Fatal(err)
	}
	var hp int
	if err := pool.QueryRow(ctx, `SELECT hp FROM characters WHERE id=10001`).Scan(&hp); err != nil || hp != 222 {
		t.Fatal("forced save skipped clean player", hp, err)
	}
	// Inject a late failure after character, inventory and WAL statements.
	// No part of the new snapshot may be visible, even on a forced save.
	p := players[0]
	exec(`UPDATE economic_wal SET from_saved=false,to_saved=false,processed=false`)
	exec(`CREATE FUNCTION fail_load_buff() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.char_id=10001 THEN RAISE EXCEPTION 'late buff failure'; END IF; RETURN NEW; END $$; CREATE TRIGGER fail_load_buff BEFORE INSERT ON character_buffs FOR EACH ROW EXECUTE FUNCTION fail_load_buff()`)
	p.HP = 217
	p.Inv.Items[0].Count = 7
	p.KnownSpells = nil
	p.MapTimeUsed = nil
	p.ActiveBuffs[2].TicksLeft = 150
	if ok, err := s.savePlayer(p, false); ok || err == nil || !p.Dirty {
		t.Fatal("late batch failure was ignored", ok, err, p.Dirty)
	}
	checkWAL(false, false, false)
	checkSnapshot := func(hp, count, remaining int, spells string) {
		t.Helper()
		var match bool
		err := pool.QueryRow(ctx, `SELECT c.hp=$1 AND i.count=$2 AND b.remaining_time=$3 AND c.known_spells=$4::jsonb AND c.map_times->>'7'='20'
            FROM characters c JOIN character_items i ON i.char_id=c.id JOIN character_buffs b ON b.char_id=c.id WHERE c.id=10001`, hp, count, remaining, spells).Scan(&match)
		if err != nil || !match {
			t.Fatal("inconsistent snapshot", err)
		}
	}
	checkSnapshot(222, 8, 60, "[1,10]")
	exec(`DROP TRIGGER fail_load_buff ON character_buffs; DROP FUNCTION fail_load_buff()`)

	// A stale name after a character switch must not write either character.
	p.Name = players[1].Name
	if ok, err := s.savePlayer(p, true); ok || err == nil || !p.Dirty {
		t.Fatal("stale character identity accepted", ok, err, p.Dirty)
	}
	p.Name = "save0"
	checkSnapshot(222, 8, 60, "[1,10]")
	checkWAL(false, false, false)
	if err := pool.QueryRow(ctx, `SELECT hp FROM characters WHERE id=10002`).Scan(&hp); err != nil || hp != 300 {
		t.Fatal("stale save updated another character", hp, err)
	}

	// A retry must use the latest world state. xmin identifies the writing
	// transaction in this fresh database, including the WAL acknowledgement.
	p.HP = 211
	if ok, err := s.savePlayer(p, true); !ok || err != nil || p.Dirty {
		t.Fatal("dirty retry failed", ok, err, p.Dirty)
	}
	checkSnapshot(211, 7, 30, "[]")
	checkWAL(true, false, false)
	var sameTx bool
	if err := pool.QueryRow(ctx, `SELECT c.xmin=i.xmin AND c.xmin=b.xmin AND c.xmin=w.xmin
        FROM characters c JOIN character_items i ON i.char_id=c.id JOIN character_buffs b ON b.char_id=c.id
        JOIN economic_wal w ON w.from_char=c.id WHERE c.id=10001`).Scan(&sameTx); err != nil || !sameTx {
		t.Fatal("snapshot split across transactions", err)
	}
	p.ActiveBuffs = nil
	if ok, err := s.savePlayer(p, false); !ok || err != nil {
		t.Fatal("empty buff save failed", err)
	}
	buffs, err := s.buffRepo.LoadByCharID(ctx, p.CharID)
	if err != nil || len(buffs) != 0 {
		t.Fatal("stale buff retained", buffs, err)
	}
}
