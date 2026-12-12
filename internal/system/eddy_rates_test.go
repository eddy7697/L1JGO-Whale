package system

import (
	"math"
	"testing"

	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/world"
)

func TestEddyExperienceTableAndCap(t *testing.T) {
	deps, _ := newCalcExpTest(t)
	s := deps.Scripting
	for level := 2; level <= 99; level++ {
		exp := s.ExpForLevel(level)
		if level >= 50 && exp != 55810962+(level-50)*36065092 {
			t.Fatalf("level %d exp=%d", level, exp)
		}
		if s.LevelFromExp(exp) != level || s.LevelFromExp(exp-1) != level-1 {
			t.Fatalf("level %d threshold %d", level, exp)
		}
	}
	if s.ExpForLevel(100) != 0x6ecf16da || s.LevelFromExp(0x6ecf16da) != 99 {
		t.Fatal("incorrect maximum")
	}
	p := addExpTestPlayer(t, deps, 1, 99)
	addExp(p, math.MaxInt32, deps)
	if p.Exp != 0x6ecf16da || p.Level != 99 || !p.Dirty {
		t.Fatal("player overflow or unsaved experience")
	}
	pet := &world.PetInfo{Level: 50, Exp: 55810962}
	NewPetSystem(deps).AddPetExp(pet, math.MaxInt32)
	if pet.Exp != 91876053 || pet.Level != 50 {
		t.Fatal("pet overflow")
	}
	for _, tc := range []struct{ level, pct int }{{10, 0}, {11, 10}, {44, 10}, {45, 9}, {46, 8}, {47, 7}, {48, 6}, {49, 5}, {99, 5}} {
		now := s.ExpForLevel(tc.level)
		want := (s.ExpForLevel(tc.level+1) - now) * tc.pct / 100
		if got := s.CalcDeathExpPenalty(tc.level, now); got != want {
			t.Fatalf("level %d penalty %d want %d", tc.level, got, want)
		}
	}
}

func TestEddyRatesZeroAndFractional(t *testing.T) {
	deps, pets := newCalcExpTest(t)
	p := addExpTestPlayer(t, deps, 1, 10)
	pet := &world.PetInfo{ID: 5001}
	for _, rate := range []float64{0, 0.25, 100} {
		deps.Config.Rates.ExpRate, deps.Config.Rates.LawfulRate = rate, rate
		before, lawful, prevPet := p.Exp, p.Lawful, pets.gained[pet.ID]
		awardNpcExpLikeJava(p, 11, -11, deps)
		awardPetExpLikeJava(p, pet, 11, deps)
		want := int32(11 * rate)
		if p.Exp-before != want || p.Lawful-lawful != want || pets.gained[pet.ID]-prevPet != want {
			t.Fatalf("rate %f player=%d lawful=%d pet=%d", rate, p.Exp-before, p.Lawful-lawful, pets.gained[pet.ID]-prevPet)
		}
	}
}

func TestEddyKarmaFactionAndBetrayal(t *testing.T) {
	deps, _ := newCalcExpTest(t)
	deps.Config.Rates.KarmaRate = 100
	tmpl, err := data.LoadNpcTable("../../data/yaml/npc_list.yaml")
	if err != nil {
		t.Fatal(err)
	}
	deps.Npcs = tmpl
	for _, tc := range []struct {
		npc, before, after int32
		friendly           bool
	}{
		{45226, 0, 200, false}, {45315, 9999, 9799, false}, {45315, 10000, 9000, true},
		{45226, -10000, -9000, true}, {45226, maxKarma - 1, maxKarma, false}, {45315, -maxKarma + 1, -maxKarma, false},
	} {
		p := &world.PlayerInfo{Karma: tc.before}
		npc := &world.NpcInfo{NpcID: tc.npc}
		if got := friendlyToMonster(p, npc.NpcID, monsterKarma(npc, deps)); got != tc.friendly {
			t.Fatalf("npc %d friendly=%v", tc.npc, got)
		}
		awardMonsterKarma(p, npc, deps)
		if !p.Dirty || p.Karma != tc.after {
			t.Fatalf("npc %d karma %d want %d", tc.npc, p.Karma, tc.after)
		}
	}
}

func TestEddyDropAdenaTruncatesAndCaps(t *testing.T) {
	for _, tc := range []struct {
		base         int32
		amount, gold float64
		want         int32
	}{
		{1, 0.5, 10, 0}, {1, 1, 0.5, 0}, {7, 0.5, 10, 30}, {400000000, 1, 10, 2000000000},
	} {
		drop := data.DropItem{ItemID: world.AdenaItemID, Min: int(tc.base), Max: int(tc.base)}
		if got := rollMonsterDropCount(drop, tc.amount, tc.gold); got != tc.want {
			t.Fatalf("%+v got %d", tc, got)
		}
	}
}
