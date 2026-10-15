package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"

	"github.com/l1jgo/server/internal/data"
	"gopkg.in/yaml.v3"
)

func convertSpawnTimes(sqlDir, outDir string) error {
	path := filepath.Join(sqlDir, "spawnlist_time.sql")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		path = filepath.Join(sqlDir, "l1jtw_InnoDB.sql")
	}
	rows, err := readJavaSpawnRows(path, "spawnlist_time")
	if err != nil {
		return err
	}
	var times []data.SpawnTime
	seen := make(map[int32]bool)
	for i, row := range rows {
		if len(row) != 4 {
			return fmt.Errorf("spawnlist_time row %d: expected 4 columns", i+1)
		}
		id, err := strconv.ParseInt(row[0], 10, 32)
		if err != nil {
			return fmt.Errorf("spawnlist_time row %d: invalid ID", i+1)
		}
		if row[3] != "0" && row[3] != "1" {
			return fmt.Errorf("spawnlist_time %d: invalid delete_at_endtime", id)
		}
		s := data.SpawnTime{SpawnID: int32(id), TimeStart: row[1], TimeEnd: row[2], DeleteAtEnd: row[3] == "1"}
		if err := s.Validate(); err != nil {
			return err
		}
		if seen[s.SpawnID] {
			return fmt.Errorf("duplicate spawnlist_time %d", s.SpawnID)
		}
		seen[s.SpawnID] = true
		times = append(times, s)
	}
	sort.Slice(times, func(i, j int) bool { return times[i].SpawnID < times[j].SpawnID })
	raw, err := yaml.Marshal(struct {
		Times []data.SpawnTime `yaml:"spawn_times"`
	}{times})
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(outDir, ".spawn-times-*.yaml")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(append([]byte("# Java spawnlist_time; regenerate with sqlconv spawntime. Times use the 6x game clock.\n"), raw...))
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), filepath.Join(outDir, "spawn_time_list.yaml"))
}
