package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAnnounceCycleSettingsFromDefaultsEnvAndEddy(t *testing.T) {
	t.Setenv("L1J_ANNOUNCEMENTS_CYCLE_TIME", "")
	t.Setenv("L1J_ANNOUNCE_TIME_DISPLAY", "")
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte("eddy_dir=''\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Gameplay.AnnouncementsCycleMinutes != 10 || !cfg.Gameplay.AnnounceTimeDisplay {
		t.Fatalf("defaults: minutes=%d show=%v", cfg.Gameplay.AnnouncementsCycleMinutes, cfg.Gameplay.AnnounceTimeDisplay)
	}

	t.Setenv("L1J_ANNOUNCEMENTS_CYCLE_TIME", "4")
	t.Setenv("L1J_ANNOUNCE_TIME_DISPLAY", "false")
	cfg, err = Load(path)
	if err != nil || cfg.Gameplay.AnnouncementsCycleMinutes != 4 || cfg.Gameplay.AnnounceTimeDisplay {
		t.Fatalf("process env: cfg=%v err=%v", cfg, err)
	}
	t.Setenv("L1J_ANNOUNCEMENTS_CYCLE_TIME", "nope")
	if _, err = Load(path); err == nil || !strings.Contains(err.Error(), "L1J_ANNOUNCEMENTS_CYCLE_TIME") {
		t.Fatalf("invalid cycle time should fail, err=%v", err)
	}

	t.Setenv("L1J_ANNOUNCEMENTS_CYCLE_TIME", "")
	t.Setenv("L1J_ANNOUNCE_TIME_DISPLAY", "")
	if err = os.WriteFile(path, []byte("eddy_dir='.'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "server.properties"), []byte("AnnouncementsCycleTime=6\nAnnounceTimeDisplay=false\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Gameplay.AnnouncementsCycleMinutes != 6 || cfg.Gameplay.AnnounceTimeDisplay {
		t.Fatalf("server.properties: minutes=%d show=%v", cfg.Gameplay.AnnouncementsCycleMinutes, cfg.Gameplay.AnnounceTimeDisplay)
	}
}
