package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/l1jgo/server/internal/data"
)

func TestConvertSpawnTimes(t *testing.T) {
	for _, name := range []string{"spawnlist_time.sql", "l1jtw_InnoDB.sql"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			sql := "INSERT INTO `unrelated` VALUES ('wrong');\nINSERT INTO `spawnlist_time` VALUES ('62086', '18:00:00', '04:00:00', '1');\n"
			if err := os.WriteFile(filepath.Join(dir, name), []byte(sql), 0600); err != nil {
				t.Fatal(err)
			}
			if err := convertSpawnTimes(dir, dir); err != nil {
				t.Fatal(err)
			}
			rows, err := data.LoadSpawnTimes(filepath.Join(dir, "spawn_time_list.yaml"))
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 1 || !rows[62086].Includes(0) || !rows[62086].DeleteAtEnd {
				t.Fatalf("wrong output: %+v", rows)
			}
		})
	}
}

func TestConvertSpawnTimesKeepsOutputOnInvalidSQL(t *testing.T) {
	for _, sql := range []string{
		"INSERT INTO `spawnlist_time` VALUES (1, NULL, '04:00:00', 1);",
		"INSERT INTO `spawnlist_time` VALUES (1, '18:00:00', '04:00:00', 2);",
		"INSERT INTO `spawnlist_time` VALUES (1, '04:00:00', '04:00:00', 0);",
		"INSERT INTO `spawnlist_time` VALUES (1, '18:00:00', '04:00:00');",
		"INSERT INTO `spawnlist_time` VALUES (1, '18:00:00', '04:00:00', 1);\nINSERT INTO `spawnlist_time` VALUES (1, '19:00:00', '04:00:00', 1);",
	} {
		dir := t.TempDir()
		path := filepath.Join(dir, "spawn_time_list.yaml")
		if err := os.WriteFile(path, []byte("preserve"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "spawnlist_time.sql"), []byte(sql), 0600); err != nil {
			t.Fatal(err)
		}
		if err := convertSpawnTimes(dir, dir); err == nil {
			t.Fatalf("accepted %s", sql)
		}
		raw, err := os.ReadFile(path)
		if err != nil || string(raw) != "preserve" {
			t.Fatalf("output changed: %s %v", raw, err)
		}
	}
}
