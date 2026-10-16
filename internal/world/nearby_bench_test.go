package world

import (
	"fmt"
	"testing"
)

var benchmarkNearbyCount int

func BenchmarkNearbyCompanions(b *testing.B) {
	for _, count := range []int{0, 1, 10} {
		b.Run(fmt.Sprintf("companions%d", count), func(b *testing.B) {
			s := NewState()
			for i := int32(1); i <= 1000; i++ {
				s.AddNpc(&NpcInfo{ID: i, MapID: 4, X: 32000 + i%40, Y: 32000 + (i/40)%40})
			}
			for i := int32(0); i < int32(count); i++ {
				s.AddSummon(&SummonInfo{ID: 2000 + i, MapID: 4, X: 32000 + i, Y: 32000})
				s.AddDoll(&DollInfo{ID: 3000 + i, MapID: 4, X: 32000 + i, Y: 32000})
				s.AddHierarch(&HierarchInfo{ID: 4000 + i, MapID: 4, X: 32000 + i, Y: 32000})
				s.AddFollower(&FollowerInfo{ID: 5000 + i, MapID: 4, X: 32000 + i, Y: 32000})
				s.AddPet(&PetInfo{ID: 6000 + i, MapID: 4, X: 32000 + i, Y: 32000})
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				benchmarkNearbyCount = len(s.GetNearbySummonsInShow(32010, 32010, 4, 0)) + len(s.GetNearbyDollsInShow(32010, 32010, 4, 0)) + len(s.GetNearbyHierarchsInShow(32010, 32010, 4, 0)) + len(s.GetNearbyFollowersInShow(32010, 32010, 4, 0)) + len(s.GetNearbyPetsInShow(32010, 32010, 4, 0))
			}
		})
	}
}

func BenchmarkNearbyDoors(b *testing.B) {
	s := NewState()
	for i := int32(1); i <= 2000; i++ {
		s.AddDoor(&DoorInfo{ID: i, MapID: int16(i % 20), X: 32000 + (i%40)*10, Y: 32000 + (i/40)*10})
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		benchmarkNearbyCount = len(s.GetNearbyDoors(32000, 32000, 4))
	}
}
