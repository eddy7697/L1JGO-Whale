package data

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSpawnTimeWindowBoundaries(t *testing.T) {
	for _, tc := range []struct {
		start, end      string
		inside, outside []int
	}{
		{"18:00:00", "04:00:00", []int{64800, 86399, 0, 14399, 86400 + 64800}, []int{14400, 64799}},
		{"01:02:03", "04:05:06", []int{3723, 14705}, []int{3722, 14706, 0}},
	} {
		s := &SpawnTime{SpawnID: 1, TimeStart: tc.start, TimeEnd: tc.end}
		if err := s.Validate(); err != nil {
			t.Fatal(err)
		}
		for _, sec := range tc.inside {
			if !s.Includes(sec) {
				t.Errorf("%s-%s excludes %d", tc.start, tc.end, sec)
			}
		}
		for _, sec := range tc.outside {
			if s.Includes(sec) {
				t.Errorf("%s-%s includes %d", tc.start, tc.end, sec)
			}
		}
	}
}

func TestLoadSpawnTimesRejectsInvalidData(t *testing.T) {
	for _, body := range []string{
		"spawn_times: [{spawn_id: 0, time_start: '18:00:00', time_end: '04:00:00'}]",
		"spawn_times: [{spawn_id: 1, time_start: '24:00:00', time_end: '04:00:00'}]",
		"spawn_times: [{spawn_id: 1, time_start: '4:00:00', time_end: '04:00:00'}]",
		"spawn_times: [{spawn_id: 1, time_start: '04:00:00', time_end: '04:00:00'}]",
		"spawn_times: [{spawn_id: 1, time_start: '18:00:00', time_end: '04:00:00'}, {spawn_id: 1, time_start: '18:00:00', time_end: '04:00:00'}]",
	} {
		p := filepath.Join(t.TempDir(), "times.yaml")
		if err := os.WriteFile(p, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadSpawnTimes(p); err == nil {
			t.Fatalf("accepted %s", body)
		}
	}
}

func TestSpawnTimesSnapshotAndSourceJoin(t *testing.T) {
	times, err := LoadSpawnTimes("../../data/yaml/spawn_time_list.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if len(times) != 5 {
		t.Fatalf("time rows=%d", len(times))
	}
	for _, id := range []int32{62086, 62087, 62088, 62089, 62092} {
		s := times[id]
		if s == nil || s.TimeStart != "18:00:00" || s.TimeEnd != "04:00:00" || !s.DeleteAtEnd {
			t.Fatalf("wrong rule %d: %+v", id, s)
		}
	}
	spawns, err := LoadSpawnList("../../data/yaml/spawn_list.yaml")
	if err != nil {
		t.Fatal(err)
	}
	spawns = append(spawns, SpawnEntry{Source: "npc", ID: 62086}, SpawnEntry{Source: "extra", ID: 62086})
	ApplySpawnTimes(spawns, times)
	joined := 0
	for _, e := range spawns {
		if e.Time != nil {
			joined++
			if e.Source != "mob" {
				t.Fatal("joined another ID namespace")
			}
		}
	}
	if joined != 4 {
		t.Fatalf("joined %d rows (62092 is an orphan in Java)", joined)
	}
}
