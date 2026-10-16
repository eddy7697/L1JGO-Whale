package world

import (
	"math/rand"
	"slices"
	"testing"
)

func TestNearbyDoorIndexMatchesWorld(t *testing.T) {
	s := NewState()
	rng := rand.New(rand.NewSource(1984))
	for id := int32(1); id <= 500; id++ {
		s.AddDoor(&DoorInfo{ID: id, X: int32(rng.Intn(200) - 100), Y: int32(rng.Intn(200) - 100), MapID: int16(rng.Intn(3)), Dead: id%3 == 0, OpenStatus: DoorActionOpen})
	}
	check := func(x, y int32, m int16) {
		t.Helper()
		var want, got []int32
		for id, d := range s.doors {
			if d.MapID == m && d.X >= x-20 && d.X <= x+20 && d.Y >= y-20 && d.Y <= y+20 {
				want = append(want, id)
			}
		}
		for _, d := range s.GetNearbyDoors(x, y, m) {
			got = append(got, d.ID)
		}
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("query (%d,%d)/%d got%v want%v", x, y, m, got, want)
		}
	}
	for i := 0; i < 300; i++ {
		check(int32(rng.Intn(250)-125), int32(rng.Intn(250)-125), int16(rng.Intn(4)))
	}
	// Replacement crosses a map and cell boundary, and must not duplicate the
	// door list used by other systems or leave stale nearby entries.
	s.AddDoor(&DoorInfo{ID: 1, X: -20, Y: -20, MapID: 1})
	if s.DoorCount() != 500 || len(s.doorList) != 500 {
		t.Fatal("replacement duplicated door")
	}
	check(0, 0, 1)
	check(1, 0, 1)
	check(0, 1, 1)
	check(-40, -40, 1)
	s.RemoveDoor(1)
	s.RemoveDoor(1)
	if s.DoorCount() != 499 || len(s.doorList) != 499 {
		t.Fatal("removal left door")
	}
	check(0, 0, 1)
	check(-40, -40, 1)
}

func TestNearbyCompanionQueriesFollowLifecycle(t *testing.T) {
	type query struct {
		name   string
		plain  func(int32, int32, int16) int
		shown  func(int32, int32, int16, int32) int
		add    func()
		remove func()
		dead   func()
	}
	s := NewState()
	s.AddNpc(&NpcInfo{ID: 900, X: -1, Y: -1, MapID: 4})
	sum := &SummonInfo{ID: 1, X: -1, Y: -1, MapID: 4, ShowID: 7}
	doll := &DollInfo{ID: 2, X: -1, Y: -1, MapID: 4, ShowID: 7}
	h := &HierarchInfo{ID: 3, X: -1, Y: -1, MapID: 4, ShowID: 7}
	f := &FollowerInfo{ID: 4, X: -1, Y: -1, MapID: 4, ShowID: 7}
	pet := &PetInfo{ID: 5, X: -1, Y: -1, MapID: 4, ShowID: 7}
	cases := []query{
		{"summon", func(x, y int32, m int16) int { return len(s.GetNearbySummons(x, y, m)) }, func(x, y int32, m int16, v int32) int { return len(s.GetNearbySummonsInShow(x, y, m, v)) }, func() { s.AddSummon(sum) }, func() { s.RemoveSummon(1) }, func() { sum.Dead = true }},
		{"doll", func(x, y int32, m int16) int { return len(s.GetNearbyDolls(x, y, m)) }, func(x, y int32, m int16, v int32) int { return len(s.GetNearbyDollsInShow(x, y, m, v)) }, func() { s.AddDoll(doll) }, func() { s.RemoveDoll(2) }, nil},
		{"hierarch", func(x, y int32, m int16) int { return len(s.GetNearbyHierarchs(x, y, m)) }, func(x, y int32, m int16, v int32) int { return len(s.GetNearbyHierarchsInShow(x, y, m, v)) }, func() { s.AddHierarch(h) }, func() { s.RemoveHierarch(3) }, nil},
		{"follower", func(x, y int32, m int16) int { return len(s.GetNearbyFollowers(x, y, m)) }, func(x, y int32, m int16, v int32) int { return len(s.GetNearbyFollowersInShow(x, y, m, v)) }, func() { s.AddFollower(f) }, func() { s.RemoveFollower(4) }, nil},
		{"pet", func(x, y int32, m int16) int { return len(s.GetNearbyPets(x, y, m)) }, func(x, y int32, m int16, v int32) int { return len(s.GetNearbyPetsInShow(x, y, m, v)) }, func() { s.AddPet(pet) }, func() { s.RemovePet(5) }, func() { pet.Dead = true }},
	}
	for _, q := range cases {
		t.Run(q.name, func(t *testing.T) {
			if q.plain(-1, -1, 4) != 0 || q.shown(-1, -1, 4, 7) != 0 {
				t.Fatal("NPC confused with empty companion type")
			}
			q.add()
			for _, p := range [][2]int32{{-1, -1}, {-21, -21}, {19, 19}} {
				if q.plain(p[0], p[1], 4) != 1 || q.shown(p[0], p[1], 4, 7) != 1 {
					t.Fatal("boundary companion missing")
				}
			}
			if q.shown(-1, -1, 4, 0) != 0 || q.plain(-1, -1, 3) != 0 || q.shown(-22, -1, 4, 7) != 0 {
				t.Fatal("map/show/range filtering changed")
			}
			if q.dead != nil {
				q.dead()
				if q.plain(-1, -1, 4) != 0 || q.shown(-1, -1, 4, 7) != 0 {
					t.Fatal("dead companion visible")
				}
			}
			q.remove()
			if q.plain(-1, -1, 4) != 0 || q.shown(-1, -1, 4, 7) != 0 {
				t.Fatal("removed companion visible")
			}
		})
	}
}
