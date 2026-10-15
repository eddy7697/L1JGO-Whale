package world

import (
	"github.com/l1jgo/server/internal/data"
	"testing"
)

func TestApplyRespawnEntryPreservesJavaZeroAndLegacyFixedDelay(t *testing.T) {
	for _, tc := range []struct {
		entry    data.SpawnEntry
		random   bool
		min, max int
	}{
		{data.SpawnEntry{Source: "mob"}, true, 0, 0},
		{data.SpawnEntry{Source: "npc"}, true, 0, 0},
		{data.SpawnEntry{Source: "mob", RespawnDelay: 120}, true, 120, 120},
		{data.SpawnEntry{Source: "mob", RespawnDelay: 30, MinRespawnDelay: 20, MaxRespawnDelay: 30}, true, 20, 30},
		{data.SpawnEntry{Source: "extra", RespawnDelay: 40}, false, 40, 40},
		{data.SpawnEntry{}, false, 0, 0},
	} {
		n := &NpcInfo{}
		n.ApplyRespawnEntry(tc.entry)
		if n.RespawnRandom != tc.random || n.RespawnMinDelay != tc.min || n.RespawnMaxDelay != tc.max || n.RespawnDelay != tc.entry.RespawnDelay {
			t.Fatalf("policy changed for %+v: %+v", tc.entry, n)
		}
	}
}
