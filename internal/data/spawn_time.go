package data

import (
	"fmt"
	"os"
	"sort"
	"time"

	"gopkg.in/yaml.v3"
)

// SpawnTime is a daily game-clock window from Java spawnlist_time. Only
// spawnlist (Source=mob) uses this table; spawnlist_npc has a separate ID space.
type SpawnTime struct {
	SpawnID     int32  `yaml:"spawn_id"`
	TimeStart   string `yaml:"time_start"`
	TimeEnd     string `yaml:"time_end"`
	DeleteAtEnd bool   `yaml:"delete_at_endtime"`
	start, end  int
}

func (s *SpawnTime) Validate() error {
	if s.SpawnID <= 0 {
		return fmt.Errorf("spawn_time: invalid spawn_id %d", s.SpawnID)
	}
	parse := func(value string) (int, error) {
		t, err := time.Parse("15:04:05", value)
		if err != nil || t.Format("15:04:05") != value {
			return 0, fmt.Errorf("invalid game time %q (expected HH:MM:SS)", value)
		}
		return t.Hour()*3600 + t.Minute()*60 + t.Second(), nil
	}
	var err error
	if s.start, err = parse(s.TimeStart); err != nil {
		return err
	}
	if s.end, err = parse(s.TimeEnd); err != nil {
		return err
	}
	if s.start == s.end {
		return fmt.Errorf("spawn_time %d: start equals end", s.SpawnID)
	}
	return nil
}

// Includes follows Java TimePeriod: start inclusive, end exclusive, wrapping midnight.
func (s *SpawnTime) Includes(gameSeconds int) bool {
	if s == nil {
		return true
	}
	now := ((gameSeconds % 86400) + 86400) % 86400
	if s.start < s.end {
		return now >= s.start && now < s.end
	}
	return now >= s.start || now < s.end
}

func LoadSpawnTimes(path string) (map[int32]*SpawnTime, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read spawn_time_list: %w", err)
	}
	var f struct {
		Times []SpawnTime `yaml:"spawn_times"`
	}
	if err := yaml.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("parse spawn_time_list: %w", err)
	}
	result := make(map[int32]*SpawnTime, len(f.Times))
	for i := range f.Times {
		s := &f.Times[i]
		if err := s.Validate(); err != nil {
			return nil, err
		}
		if result[s.SpawnID] != nil {
			return nil, fmt.Errorf("duplicate spawn_time %d", s.SpawnID)
		}
		result[s.SpawnID] = s
	}
	return result, nil
}

// ApplySpawnTimes returns IDs without an enabled mob row (including Java's
// orphan 62092). Such rows are retained as source data, never made into NPCs.
func ApplySpawnTimes(spawns []SpawnEntry, times map[int32]*SpawnTime) []int32 {
	matched := make(map[int32]bool)
	for i := range spawns {
		spawns[i].Time = nil
		if spawns[i].Source == "mob" {
			spawns[i].Time = times[spawns[i].ID]
			if spawns[i].Count > 0 {
				matched[spawns[i].ID] = true
			}
		}
	}
	var unmatched []int32
	for id := range times {
		if !matched[id] {
			unmatched = append(unmatched, id)
		}
	}
	sort.Slice(unmatched, func(i, j int) bool { return unmatched[i] < unmatched[j] })
	return unmatched
}
