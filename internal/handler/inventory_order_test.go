package handler

import (
	"bytes"
	"slices"
	"testing"
	"time"

	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

func TestGodotInventoryOrder(t *testing.T) {
	deps := &Deps{World: world.NewState(), Log: zap.NewNop()}
	p := &world.PlayerInfo{SessionID: 1, Session: newHandlerTestSession(t, 1), CharID: 17, Inv: world.NewInventory()}
	p.Session.Godot = true
	a := p.Inv.AddItemWithID(81, 1, 1, "a", 1, 10, false, 0)
	b := p.Inv.AddItemWithID(82, 2, 1, "b", 1, 20, false, 0)
	c := p.Inv.AddItemWithID(83, 2, 1, "c", 1, 30, false, 0)
	d := p.Inv.AddItemWithID(84, 4, 37, "d", 1, 40, true, 0)
	c.Equipped = true
	p.Equip.Set(world.SlotRing1, c)
	deps.World.AddPlayer(p)
	reg := packet.NewRegistry(deps.Log)
	RegisterAll(reg, deps)
	send := func(n int, ids ...int32) {
		t.Helper()
		w := packet.NewWriterWithOpcode(240)
		w.WriteH(uint16(n))
		for _, id := range ids {
			w.WriteD(id)
		}
		if err := reg.Dispatch(p.Session, packet.StateInWorld, w.RawBytes()); err != nil {
			t.Fatal(err)
		}
	}
	send(0)
	send(2, 83)
	send(256, make([]int32, 256)...)
	if !p.LastInventoryOrder.IsZero() || p.Dirty {
		t.Fatal("invalid order consumed the cooldown")
	}
	send(4, 83, 999, 83, 81)
	if !p.Dirty || !slices.Equal(p.Inv.Items, []*world.InvItem{c, a, b, d}) || d.Count != 37 || p.Equip.Get(world.SlotRing1) != c {
		t.Fatalf("bad order or lost state: %+v", p.Inv.Items)
	}
	p.Dirty = false
	send(1, 84)
	if p.Inv.Items[0] != c || p.Dirty {
		t.Fatal("repeat packet ignored the one-second throttle")
	}
	p.LastInventoryOrder = p.LastInventoryOrder.Add(-time.Second)
	send(1, 84)
	if !p.Dirty || !slices.Equal(p.Inv.Items, []*world.InvItem{d, c, a, b}) {
		t.Fatal("partial reorder lost relative order")
	}
	if got := drainHandlerTestPackets(p.Session); len(got) > 0 {
		t.Fatalf("drag reorder must not resend inventory: %x", got)
	}
}

func TestGodotInventoryEntriesMatchEddy(t *testing.T) {
	dir := t.TempDir()
	items, err := data.LoadItemTable(
		writeHandlerTestYAML(t, dir, "weapons.yaml", "weapons: []"),
		writeHandlerTestYAML(t, dir, "armor.yaml", "armors: []"),
		writeHandlerTestYAML(t, dir, "etc.yaml", "items:\n  - {item_id: 1, name: a, item_type: potion, tradeable: true}\n  - {item_id: 2, name: b, item_type: spellbook, tradeable: false}\n"))
	if err != nil {
		t.Fatal(err)
	}
	sess := newHandlerTestSession(t, 1)
	sess.Godot = true
	inv := world.NewInventory()
	a := inv.AddItemWithID(101, 1, 3, "a", 12, 4, true, 1)
	b := inv.AddItemWithID(102, 2, 1, "b", 14, 0, false, 1)
	c := inv.AddItemWithID(103, 1, 1, "c", 15, 4, false, 129)
	a.EnchantLvl, b.EnchantLvl, c.EnchantLvl = 5, 7, 9
	b.Identified = false
	sendInvList(sess, inv, items)
	for _, item := range inv.Items {
		SendAddItem(sess, item, items.Get(item.ItemID))
	}
	pkts := drainHandlerTestPackets(sess)
	if len(pkts) != 4 || pkts[0][0] != 5 || pkts[0][1] != 3 {
		t.Fatalf("inventory packets: %x", pkts)
	}
	// Every S_AddItem body must also appear byte-for-byte in the initial list.
	list := pkts[0][2:]
	for i, item := range inv.Items {
		add := pkts[i+1]
		if add[0] != 15 || !bytes.HasPrefix(list, add[1:]) {
			t.Fatalf("item %d: mismatched list entry", i)
		}
		list = list[len(add)-1:]
		r := packet.NewReader(add)
		if r.ReadD() != item.ObjectID {
			t.Fatalf("item %d: wrong object", i)
		}
		r.ReadBytes(6)
		if r.ReadC() != item.Bless || r.ReadD() != item.Count {
			t.Fatalf("item %d: bless/count shifted", i)
		}
		r.ReadC()
		r.ReadS()
		r.ReadBytes(int(r.ReadC()))
		wantEnchant := []byte{5, 0, 9}
		wantFlags := []int32{7, 2, 3}
		if r.Remaining() != 24 || !bytes.Equal(r.ReadBytes(6), []byte{23, 0, 0, 0, 0, 0}) ||
			r.ReadC() != wantEnchant[i] || r.ReadD() != item.ObjectID || r.ReadD() != 0 || r.ReadD() != 0 ||
			r.ReadD() != wantFlags[i] || r.ReadC() != 0 || r.Remaining() != 0 {
			t.Fatalf("item %d: invalid 0x17 suffix: %x", i, add)
		}
	}
	if len(list) != 0 {
		t.Fatalf("extra inventory bytes %x", list)
	}
}

func TestInventoryDescriptionByProfile(t *testing.T) {
	sess := newHandlerTestSession(t, 1)
	for _, tc := range []struct {
		godot, noFallback bool
		id                int32
		desc              int
		expected          uint16
	}{
		{false, false, 1, 0, 0}, {false, false, 40318, 12, 12},
		{true, false, 1, 0, 321}, {true, true, 1, 0, 0},
		{true, true, 40318, 12, 166}, {true, false, 1, 12, 12},
	} {
		sess.Godot, sess.ItemDescNoGfxFallback = tc.godot, tc.noFallback
		info := &data.ItemInfo{ItemDescID: tc.desc, GrdGfx: 321}
		SendAddItem(sess, &world.InvItem{ItemID: tc.id, ObjectID: 1, Name: "test", Count: 1}, info)
		r := packet.NewReader(drainHandlerTestPackets(sess)[0])
		r.ReadD()
		if got := r.ReadH(); got != tc.expected {
			t.Fatalf("%+v got %d", tc, got)
		}
	}
}
