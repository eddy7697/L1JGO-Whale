package system

import (
	"context"
	"errors"
	"fmt"
	stdnet "net"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/l1jgo/server/internal/config"
	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/handler"
	l1net "github.com/l1jgo/server/internal/net"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/persist"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

func TestLoginPostgresAssets(t *testing.T) {
	db := loginPostgresDB(t)
	ctx := context.Background()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	items, err := data.LoadItemTable("../../data/yaml/weapon_list.yaml", "../../data/yaml/armor_list.yaml", "../../data/yaml/etcitem_list.yaml")
	if err != nil {
		t.Fatal(err)
	}
	ws := world.NewState()
	log := zap.NewNop()
	accounts, chars := persist.NewAccountRepo(db), persist.NewCharacterRepo(db)
	inv, buffs := persist.NewItemRepo(db), persist.NewBuffRepo(db)
	login := NewLoginSystem(accounts, 10, log)
	deps := &handler.Deps{World: ws, Log: log, Config: &config.Config{}, AccountRepo: accounts, CharRepo: chars, ItemRepo: inv, BuffRepo: buffs, Items: items, Login: login}
	deps.ItemCreate = NewItemCreateSystem(deps)
	reg := packet.NewRegistry(log)
	handler.RegisterAll(reg, deps)
	store := l1net.NewSessionStore()
	input := NewInputSystem(&l1net.Server{}, reg, store, 32, accounts, chars, inv, buffs, ws, nil, nil, log)
	input.SetLoginSystem(login)
	exec("INSERT INTO accounts(name,password_hash,warehouse_password) VALUES('assets','synthetic',123456)")
	create := func(name string, class int16) *persist.CharacterRow {
		t.Helper()
		c := &persist.CharacterRow{AccountName: "assets", Name: name, ClassType: class, Level: 1, HP: 30, MaxHP: 30, MP: 10, MaxMP: 10, AC: 10, MapID: 4, X: 32500, Y: 32500}
		if err := chars.Create(ctx, c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	var id uint64
	enter := func(c *persist.CharacterRow) *l1net.Session {
		t.Helper()
		id++
		client, server := stdnet.Pipe()
		t.Cleanup(func() { _ = client.Close() })
		s := l1net.NewSession(server, id, 8, 128, 0, log)
		t.Cleanup(s.Close)
		store.Add(s)
		s.SetState(packet.StateVersionOK)
		if err := login.Login(ctx, s, &persist.AccountRow{Name: c.AccountName}); err != nil {
			t.Fatal(err)
		}
		s.SetState(packet.StateAuthenticated)
		w := packet.NewWriterWithOpcode(packet.C_OPCODE_ENTER_WORLD)
		w.WriteS(c.Name)
		if err := reg.Dispatch(s, s.State(), w.Bytes()); err != nil {
			t.Fatal(err)
		}
		return s
	}
	leave := func(s *l1net.Session) {
		t.Helper()
		s.Close()
		input.Update(0)
		if login.owners["assets"] != nil || ws.PlayerCount() != 0 {
			t.Fatal("disconnect leaked player or account")
		}
	}
	admitted := func(c *persist.CharacterRow) *world.PlayerInfo {
		t.Helper()
		s := enter(c)
		p := ws.GetBySession(s.ID)
		if s.IsClosed() || s.State() != packet.StateInWorld || p == nil || p.CharID != c.ID || p.WarehousePassword != 123456 {
			t.Fatalf("failed to admit %s with its account and character", c.Name)
		}
		return p
	}

	// A genuine empty result still takes the existing starting-gold path.
	empty := create("empty", 0)
	exec("UPDATE characters SET bookmarks=NULL, known_spells=NULL, map_times=NULL WHERE id=$1", empty.ID)
	p := admitted(empty)
	if p.Inv.Size() != 1 || p.Inv.GetAdena() != 20000 {
		t.Fatal("empty inventory lost its starter grant")
	}
	leave(p.Session)

	// All seven starter sets include duplicate candles and zero legacy object IDs.
	beginner := persist.NewBeginnerRepo(db)
	for class := int16(0); class <= 6; class++ {
		c := create(fmt.Sprintf("starter%d", class), class)
		n, errs := beginner.GiveItems(ctx, c.ID, class)
		if n == 0 || len(errs) > 0 {
			t.Fatalf("class %d beginner rows: %v", class, errs)
		}
		p := admitted(c)
		if p.Inv.Size() != n || p.Inv.GetAdena() != 0 {
			t.Fatalf("incorrect starter inventory for class %d", class)
		}
		seen := make(map[int32]bool)
		for _, item := range p.Inv.Items {
			if item.ObjectID == 0 || seen[item.ObjectID] {
				t.Fatalf("class %d: lost starter object identity", class)
			}
			seen[item.ObjectID] = true
		}
		leave(p.Session)
	}

	c := create("existing", 1)
	exec(`INSERT INTO character_items(char_id,item_id,count,bless,obj_id,sort_order,equipped,equip_slot,enchant_lvl)
       VALUES($1,35,1,1,750001,2,true,11,7),($1,40308,321,1,750002,1,false,0,0)`, c.ID)
	exec(`UPDATE characters SET bookmarks='[{"id":5,"name":"home","x":2,"y":3,"map_id":4}]',known_spells='[1,10]',map_times='{"7":20}' WHERE id=$1`, c.ID)
	if err := buffs.SaveBuffs(ctx, c.ID, []persist.BuffRow{{SkillID: 2, RemainingTime: 60}}); err != nil {
		t.Fatal(err)
	}
	if _, err := chars.LoadLoginProgress(ctx, c.ID, c.Name, "different"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("wrong owner: %v", err)
	}
	if _, err := chars.LoadLoginProgress(ctx, c.ID+1, c.Name, c.AccountName); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("missing character: %v", err)
	}

	// Restore the broken query before disconnect. Otherwise an equally broken
	// save could make an erroneously admitted player appear safe.
	for _, failure := range []struct{ name, inject, repair string }{
		{"inventory", "ALTER TABLE character_items RENAME sort_order TO hidden_order", "ALTER TABLE character_items RENAME hidden_order TO sort_order"},
		{"template", "UPDATE character_items SET item_id=99999999 WHERE obj_id=750001", "UPDATE character_items SET item_id=35 WHERE obj_id=750001"},
		{"bookmarks", `UPDATE characters SET bookmarks='{}' WHERE name='existing'`, `UPDATE characters SET bookmarks='[{"id":5,"name":"home","x":2,"y":3,"map_id":4}]' WHERE name='existing'`},
		{"spells", `UPDATE characters SET known_spells='["bad"]' WHERE name='existing'`, `UPDATE characters SET known_spells='[1,10]' WHERE name='existing'`},
		{"map times", `UPDATE characters SET map_times='{"7":"bad"}' WHERE name='existing'`, `UPDATE characters SET map_times='{"7":20}' WHERE name='existing'`},
		{"buffs", "ALTER TABLE character_buffs RENAME remaining_time TO hidden_time", "ALTER TABLE character_buffs RENAME hidden_time TO remaining_time"},
	} {
		exec(failure.inject)
		s := enter(c)
		exec(failure.repair)
		if !s.IsClosed() || s.CharName != "" || ws.GetBySession(s.ID) != nil || ws.GetByCharID(c.ID) != nil {
			t.Fatalf("%s failure published a partial player", failure.name)
		}
		leave(s)
		rows, err := inv.LoadByCharID(ctx, c.ID)
		if err != nil || len(rows) != 2 || rows[0].Count != 321 || rows[1].ObjID != 750001 || !rows[1].Equipped {
			t.Fatalf("%s failure altered saved inventory: %v %v", failure.name, rows, err)
		}
		active, err := buffs.LoadByCharID(ctx, c.ID)
		if err != nil || len(active) != 1 || active[0].RemainingTime != 60 {
			t.Fatalf("%s failure consumed buffs: %v %v", failure.name, active, err)
		}
	}

	// A retry and another full reconnect must restore order, object identity,
	// counts, equipped references and all fields included in the snapshot.
	for i := 0; i < 2; i++ {
		p := admitted(c)
		if p.Inv.Size() != 2 || p.Inv.GetAdena() != 321 || p.Inv.Items[0].ObjectID != 750002 ||
			p.Inv.Items[1].ObjectID != 750001 || p.Inv.Items[1].EnchantLvl != 7 || p.Equip.Weapon() != p.Inv.Items[1] {
			t.Fatalf("reconnect %d lost inventory", i)
		}
		if !slices.Equal(p.KnownSpells, []int32{1, 10}) || len(p.Bookmarks) != 1 || p.Bookmarks[0].Name != "home" ||
			p.MapTimeUsed[7] != 20 || p.ActiveBuffs[2] == nil || p.ActiveBuffs[2].TicksLeft != 300 {
			t.Fatalf("reconnect %d lost character progress or buffs", i)
		}
		if err := NewPersistenceSystem(ws, chars, inv, buffs, nil, log, 1).SaveAllPlayersWithError(); err != nil {
			t.Fatal(err)
		}
		leave(p.Session)
	}
}
