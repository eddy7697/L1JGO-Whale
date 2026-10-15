package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// convertJavaSpawn imports the authoritative tables, without carrying stale
// rows forward from the output file. The legacy spawn command remains available
// for Yiwei imports that intentionally preserve the Go NPC placements.
func convertJavaSpawn(sqlDir, outDir string) error {
	if sqlFormat != "" && sqlFormat != "taiwan" {
		return fmt.Errorf("spawnjava requires -format taiwan")
	}
	paths, err := javaSpawnSources(sqlDir)
	if err != nil {
		return err
	}
	impls, err := loadNpcImplsFromYAML(filepath.Join(outDir, "npc_list.yaml"))
	if err != nil {
		return fmt.Errorf("load npc templates: %w", err)
	}
	var spawns []spawnEntryYAML
	for i, table := range []string{"spawnlist", "spawnlist_npc"} {
		rows, err := readJavaSpawnRows(paths[i], table)
		if err != nil {
			return err
		}
		seen := make(map[int32]bool)
		active, amount := 0, 0
		for rowNum, row := range rows {
			entry, err := javaSpawnEntry(table, row)
			if err != nil {
				return fmt.Errorf("%s row %d: %w", table, rowNum+1, err)
			}
			if seen[entry.ID] {
				return fmt.Errorf("%s: duplicate id %d", table, entry.ID)
			}
			seen[entry.ID] = true
			if entry.Count == 0 {
				continue // Java skips disabled rows, even if their template is absent.
			}
			impl, ok := impls[entry.NpcID]
			if !ok {
				return fmt.Errorf("%s id %d: missing NPC template %d (output unchanged)", table, entry.ID, entry.NpcID)
			}
			// near_spawn means respawn near a PC, not avoid a PC. L1Spawn
			// instead uses the NPC class and respawn_screen for visibility.
			entry.AvoidPC = impl == "L1Monster" && !entry.RespawnScreen
			spawns = append(spawns, entry)
			active++
			amount += entry.Count
		}
		fmt.Printf("  %s: %d rows, %d enabled, %d disabled, amount %d\n", table, len(rows), active, len(rows)-active, amount)
	}
	sort.Slice(spawns, func(i, j int) bool {
		a, b := spawns[i], spawns[j]
		if a.MapID != b.MapID {
			return a.MapID < b.MapID
		}
		if a.NpcID != b.NpcID {
			return a.NpcID < b.NpcID
		}
		if a.Source != b.Source {
			return a.Source < b.Source
		}
		return a.ID < b.ID
	})
	return writeJavaSpawnYAML(outDir, spawns)
}

// Replace only after validation, encoding and writing have all succeeded.
func writeJavaSpawnYAML(outDir string, spawns []spawnEntryYAML) error {
	raw, err := yaml.Marshal(spawnListYAML{Spawns: spawns})
	if err != nil {
		return err
	}
	header := "# L1JTW spawnlist + spawnlist_npc; regenerate with sqlconv spawnjava.\n# count=0 excluded; min/max control randomized respawn; near_spawn applies to delayed spawns.\n\n"
	f, err := os.CreateTemp(outDir, ".spawn-list-*.yaml")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(append([]byte(header), raw...))
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), filepath.Join(outDir, "spawn_list.yaml"))
}

func javaSpawnSources(dir string) ([2]string, error) {
	paths := [2]string{filepath.Join(dir, "spawnlist.sql"), filepath.Join(dir, "spawnlist_npc.sql")}
	present := 0
	for _, path := range paths {
		_, err := os.Stat(path)
		if err == nil {
			present++
		} else if !os.IsNotExist(err) {
			return paths, err
		}
	}
	if present == 2 {
		return paths, nil
	}
	if present != 0 {
		return paths, fmt.Errorf("spawnjava needs both split SQL tables; refusing to mix snapshots")
	}
	path := filepath.Join(dir, "l1jtw_InnoDB.sql")
	return [2]string{path, path}, nil
}

// Accept only the single-row, positional INSERT format used by the L1JTW
// snapshot (mysqldump --skip-extended-insert --complete-insert=FALSE also works).
// Unsupported or malformed matching INSERTs must fail, never silently vanish.
func readJavaSpawnRows(path, table string) ([][]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var rows [][]string
	for lineNum, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		fields := strings.Fields(line)
		if len(fields) < 3 || !strings.EqualFold(fields[0], "INSERT") || !strings.EqualFold(fields[1], "INTO") {
			continue
		}
		if strings.Trim(strings.SplitN(fields[2], "(", 2)[0], "`") != table {
			continue
		}
		if strings.Contains(fields[2], "(") || len(fields) < 4 || !strings.EqualFold(fields[3], "VALUES") {
			return nil, fmt.Errorf("%s:%d: expected positional INSERT INTO %s VALUES", path, lineNum+1, table)
		}
		row := parseValues(line)
		if row == nil {
			return nil, fmt.Errorf("%s:%d: malformed %s INSERT", path, lineNum+1, table)
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("%s: no INSERT rows for %s", path, table)
	}
	return rows, nil
}

func javaSpawnEntry(table string, row []string) (spawnEntryYAML, error) {
	var e spawnEntryYAML
	columns := 21
	if table == "spawnlist_npc" {
		columns = 12
	}
	if len(row) != columns {
		return e, fmt.Errorf("expected %d columns, got %d", columns, len(row))
	}
	v := make([]int, columns)
	for i, value := range row {
		if i == 1 { // location is descriptive text, not a number.
			continue
		}
		n, err := strconv.ParseInt(value, 10, 32)
		if err != nil || n < 0 {
			return e, fmt.Errorf("invalid nonnegative integer in column %d: %q", i, value)
		}
		v[i] = int(n)
	}
	if v[0] == 0 || v[3] == 0 {
		return e, fmt.Errorf("id and npc_templateid must be positive")
	}
	e.ID, e.NpcID, e.Count = int32(v[0]), int32(v[3]), v[2]
	mapColumn, headingColumn := 16, 13
	if table == "spawnlist_npc" {
		mapColumn, headingColumn = 10, 8
	}
	if v[mapColumn] > 32767 || v[headingColumn] > 7 {
		return e, fmt.Errorf("map_id or heading out of range")
	}
	e.MapID, e.Heading = int16(v[mapColumn]), int16(v[headingColumn])
	if table == "spawnlist_npc" {
		e.Source = "npc"
		e.X, e.Y, e.RandomX, e.RandomY = int32(v[4]), int32(v[5]), int32(v[6]), int32(v[7])
		e.RespawnDelay, e.MinRespawnDelay, e.MovementDist = v[9], v[9], v[11]
		return e, nil
	}
	if v[17] > 1 || v[19] > 1 || v[20] > 1 {
		return e, fmt.Errorf("invalid respawn_screen, rest or near_spawn flag")
	}
	e.Source = "mob"
	e.MobGroupID = int32(v[4])
	e.X, e.Y, e.RandomX, e.RandomY = int32(v[5]), int32(v[6]), int32(v[7]), int32(v[8])
	e.LocX1, e.LocY1, e.LocX2, e.LocY2 = int32(v[9]), int32(v[10]), int32(v[11]), int32(v[12])
	e.MinRespawnDelay, e.MaxRespawnDelay = v[14], v[15]
	// Keep the existing Go fixed-delay behavior until the scheduler in 2-5
	// is implemented; retain both source values so the conversion is lossless.
	e.RespawnDelay = max(v[14], v[15])
	e.RespawnScreen, e.MovementDist, e.Rest, e.NearSpawn = v[17] != 0, v[18], v[19] != 0, v[20]
	return e, nil
}
