package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEddyOverlay(t *testing.T) {
	for _, k := range []string{"BUFF_ICON_PACKET", "SKILL_DELAY_PACKET", "SHOP_BLESS_PREFIX", "ITEM_DESC_NO_GFX_FALLBACK"} {
		t.Setenv("L1J_GODOT_"+k, "")
	}
	dir := t.TempDir()
	put := func(file, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	put("config.toml", "eddy_dir='.'\neddy_env_file='eddy.env'\n[rates]\nexp_rate=1")
	put("server.properties", "MaximumOnlineUsers = 47\nPassword=do-not-print\nGameserverPort=1234\n")
	put("rates.properties", "\ufeffRateXp=100\nRateDropItems=2.5\nRateDropAdena=10\nRateShopPurchasingPrice=1.2\nAttrEnchantChance=11\n")
	put("altsettings.properties", "WarInterval = 4d\nGodotBuffIconPacket=false\nGodotSkillDelayPacket = true\nDefaultCharacterSlot=8")
	put("charsettings.properties", "Lv99Exp = 8\nLv50Exp=5\nKnightMaxHP=9999\n")
	put("eddy.env", "L1J_DB_PASSWORD=do-not-print\nL1J_RATE_XP=32767\nL1J_GODOT_BUFF_ICON_PACKET=true\nL1J_LV50_EXP=7\nL1J_KNIGHT_MAX_HP=33333\n")
	t.Setenv("L1J_GODOT_SKILL_DELAY_PACKET", "false")
	load := func() (*Config, error) { return Load(filepath.Join(dir, "config.toml")) }
	c, err := load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Server.MaxOnlineUsers != 47 || c.Network.BindAddress != defaults().Network.BindAddress || c.Database != defaults().Database ||
		c.Rates.ExpRate != 32767 || c.Rates.DropRate != 2.5 || c.Rates.GoldRate != 10 || c.Enchant.AttrChance != .11 ||
		c.Rates.ShopPurchasingPrice != 1.2 || c.Gameplay.WarInterval != 96*time.Hour || c.Character.MaxHP[1] != 33333 ||
		c.Character.DefaultSlots != 8 || c.Rates.HighLevelExpDivisors[0] != 7 || c.Rates.HighLevelExpDivisors[49] != 8 ||
		!c.Godot.BuffIconPacket || c.Godot.SkillDelayPacket || len(c.UnmappedEddyKeys) != 2 || strings.Contains(strings.Join(c.UnmappedEddyKeys, ","), "do-not-print") {
		t.Fatal("unexpected properties, file or process overrides")
	}
	for _, bad := range []string{"RateXp=NaN", "RateDropAdena=-1", "RateShopPurchasingPrice=0", "AttrEnchantChance=101", "RateXp=do-not-print"} {
		put("rates.properties", bad)
		if _, err := load(); err == nil || strings.Contains(err.Error(), "do-not-print") {
			t.Errorf("expected sanitized failure for %q", bad)
		}
	}
}

func TestEddyLocalProfile(t *testing.T) {
	dir := os.Getenv("L1JGO_TEST_EDDY_ROOT")
	if dir == "" {
		t.Skip("set L1JGO_TEST_EDDY_ROOT to verify an Eddy checkout")
	}
	p := filepath.Join(t.TempDir(), "local.toml")
	body, err := os.ReadFile("../../config/server.godot.toml")
	if err != nil {
		t.Fatal(err)
	}
	prefix := "eddy_dir='" + filepath.ToSlash(filepath.Join(dir, "config")) + "'\neddy_env_file='" + filepath.ToSlash(filepath.Join(dir, ".env")) + "'\n"
	if err = os.WriteFile(p, append([]byte(prefix), body...), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("xp=%g gold=%g drops=%g global_chat=%d knight_max_hp=%d unmapped=%d", cfg.Rates.ExpRate, cfg.Rates.GoldRate, cfg.Rates.DropRate, cfg.Gameplay.GlobalChatLevel, cfg.Character.MaxHP[1], len(cfg.UnmappedEddyKeys))
}
