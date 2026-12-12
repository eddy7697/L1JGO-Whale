package main

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestWorldObjectsDistinguishUnidentifiedVariants(t *testing.T) {
	c, err := loadWorldPacketCatalog(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	info := c.items.Get(20034)
	objects := []worldObjectHolding{
		{ObjectID: 1, ItemID: 20034, Name: info.Name, Gfx: uint16(info.InvGfx), Bless: 3, Count: 1},
		{ObjectID: 2, ItemID: 20034, Name: info.Name, Gfx: uint16(info.InvGfx), Bless: 3, Count: 1},
	}
	for i := range objects {
		objects[i].Candidates = c.candidates(objects[i])
		objects[i].Ambiguous = len(objects[i].Candidates) > 1
		if !slices.Contains(objects[i].Candidates, 220034) {
			t.Fatal("cursed variant not in unidentified candidates")
		}
	}
	actual := map[int32]persistedWorldObject{1: {ItemID: 20034, Count: 1, Bless: 1}, 2: {ItemID: 220034, Count: 1, Bless: 2}}
	totals := map[int32]int64{20034: 2}
	if err = c.verifyObjects(0, objects, actual, totals); err != nil {
		t.Fatal(err)
	}
	grouped, err := c.grouped(map[int32]int64{20034: 1, 220034: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err = sameWorldCounts("variant group", grouped, totals); err != nil {
		t.Fatal(err)
	}
	for _, change := range []struct {
		name string
		edit func([]worldObjectHolding)
	}{
		{"wrong count", func(v []worldObjectHolding) { v[1].Count = 2 }},
		{"duplicate object", func(v []worldObjectHolding) { v[1].ObjectID = 1 }},
		{"invented candidate", func(v []worldObjectHolding) { v[1].Candidates = []int32{40308} }},
		{"hidden ambiguity", func(v []worldObjectHolding) { v[1].Ambiguous = false }},
		{"wrong gfx", func(v []worldObjectHolding) { v[1].Gfx++ }},
		{"wrong bless", func(v []worldObjectHolding) { v[1].Bless = 1 }},
		{"wrong equip", func(v []worldObjectHolding) { v[1].Equipped = true }},
	} {
		t.Run(change.name, func(t *testing.T) {
			copyObjects := append([]worldObjectHolding(nil), objects...)
			change.edit(copyObjects)
			if c.verifyObjects(0, copyObjects, actual, totals) == nil {
				t.Fatal("corruption accepted")
			}
		})
	}
	if c.verifyObjects(0, objects[:1], actual, totals) == nil {
		t.Fatal("missing object accepted")
	}
}

func TestWorldObjectsGodotBlessing(t *testing.T) {
	c, err := loadWorldPacketCatalog(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	const id = 20242
	info := c.items.Get(id)
	rows := map[int32]persistedWorldObject{500000766: {ItemID: id, Count: 1, Bless: 1}}
	totals := map[int32]int64{id: 1}
	for _, godot := range []bool{false, true} {
		c.godot = godot
		for _, wire := range []byte{1, 3} {
			o := worldObjectHolding{ObjectID: 500000766, ItemID: id, Name: info.Name, Gfx: uint16(info.InvGfx), Bless: wire, Count: 1}
			o.Candidates = c.candidates(o)
			o.Ambiguous = len(o.Candidates) > 1
			err := c.verifyObjects(1, []worldObjectHolding{o}, rows, totals)
			want := byte(3)
			if godot {
				want = 1
			}
			if (err == nil) != (wire == want) {
				t.Fatalf("godot=%t raw=%d: %v", godot, wire, err)
			}
		}
	}

	c.godot = true
	if info.GrdGfx == 0 {
		t.Fatal("missing fixture graphic")
	}
	o := worldObjectHolding{ObjectID: 500000766, ItemID: id, Name: info.Name, Gfx: uint16(info.InvGfx), Bless: 1, Count: 1, Desc: uint16(info.GrdGfx)}
	for _, use := range []bool{false, true} {
		c.useGroundDesc = use
		if slices.Contains(c.candidates(o), id) != use {
			t.Fatalf("unexpected graphic fallback=%t", use)
		}
	}
}
