package system

import (
	"fmt"
	"testing"

	"github.com/l1jgo/server/internal/world"
)

func TestAutoSaveSpreadsPlayersWithinConfiguredInterval(t *testing.T) {
	for _, n := range []int{1, 100, 300, 500, 1000, 1501, 3099} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			const interval = 1500
			s := &PersistenceSystem{world: world.NewState(), interval: interval}
			last := map[int32]int{}
			counts := map[int32]int{}
			for i := 0; i < n; i++ {
				// All IDs collide modulo the interval: scheduling by ID buckets
				// would still make one large blocking batch in this population.
				id := int32(10000 + i*interval)
				s.world.AddPlayer(&world.PlayerInfo{SessionID: uint64(i + 1), CharID: id, Name: fmt.Sprint(id), Dirty: true})
				last[id] = 0
			}
			for tick := 1; tick <= 2*interval; tick++ {
				batch := s.nextAutoSaveBatch()
				if len(batch) > (n+interval-1)/interval {
					t.Fatalf("blocking batch: %d", len(batch))
				}
				seen := map[int32]bool{}
				for _, p := range batch {
					if seen[p.CharID] {
						t.Fatal("duplicate player in batch")
					}
					seen[p.CharID] = true
					if tick-last[p.CharID] > interval {
						t.Fatalf("player %d exceeded save interval", p.CharID)
					}
					last[p.CharID] = tick
					counts[p.CharID]++
					if !p.Dirty {
						t.Fatal("selection cleared Dirty before persistence")
					}
				}
			}
			for id, tick := range last {
				if counts[id] != 2 {
					t.Fatalf("player %d saved %d times in two intervals; writes were amplified", id, counts[id])
				}
				if 2*interval-tick >= interval {
					t.Fatalf("player %d starved", id)
				}
			}
		})
	}
}

func TestAutoSaveTracksJoinsAndDisconnects(t *testing.T) {
	s := &PersistenceSystem{world: world.NewState(), interval: 20}
	last := map[int32]int{}
	add := func(id int32, tick int) {
		s.world.AddPlayer(&world.PlayerInfo{SessionID: uint64(id), CharID: id, Name: fmt.Sprint(id)})
		last[id] = tick
	}
	for id := int32(1); id <= 10; id++ {
		add(id, 0)
	}
	for tick := 1; tick <= 80; tick++ {
		if tick == 5 {
			for id := int32(1); id <= 3; id++ {
				s.world.RemovePlayer(uint64(id))
				delete(last, id)
			}
			for id := int32(101); id <= 103; id++ {
				add(id, tick)
			}
		}
		for _, p := range s.nextAutoSaveBatch() {
			if s.world.GetBySession(p.SessionID) != p {
				t.Fatal("selected disconnected session")
			}
			last[p.CharID] = tick
		}
		for id, at := range last {
			if tick-at > s.interval {
				t.Fatalf("player %d starved after population changed", id)
			}
		}
	}
	for id := range last {
		s.world.RemovePlayer(uint64(id))
	}
	if batch := s.nextAutoSaveBatch(); len(batch) != 0 {
		t.Fatal("disconnected players retained")
	}
}

func TestAutoSaveSkipsCleanPlayerWithoutWriting(t *testing.T) {
	s := &PersistenceSystem{}
	p := &world.PlayerInfo{Dirty: false}
	if saved, err := s.savePlayer(p, true); saved || err != nil || p.Dirty {
		t.Fatal("clean player persisted or mutated", saved, err)
	}
}

func TestAutoSaveKeepsDeadlinesWhenPopulationDrops(t *testing.T) {
	for _, survivor := range []int32{1, 100} {
		s := &PersistenceSystem{world: world.NewState(), interval: 100}
		for id := int32(1); id <= 100; id++ {
			s.world.AddPlayer(&world.PlayerInfo{SessionID: uint64(id), CharID: id, Name: fmt.Sprint(id)})
		}
		last := 0
		for tick := 1; tick <= 220; tick++ {
			if tick == 91 {
				for id := int32(1); id <= 100; id++ {
					if id != survivor {
						s.world.RemovePlayer(uint64(id))
					}
				}
			}
			for _, p := range s.nextAutoSaveBatch() {
				if p.CharID == survivor {
					last = tick
				}
			}
			if tick-last > 100 {
				t.Fatalf("survivor %d last visit %d missed its deadline at %d after population drop", survivor, last, tick)
			}
		}
	}
}
