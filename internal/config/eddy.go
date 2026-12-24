package config

import (
	"bufio"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Enabled selects Godot's status packet layout. Eddy's four independent
// extensions keep their own switches and L1J_GODOT_* overrides.
type GodotConfig struct {
	Enabled               bool `toml:"enabled"`
	BuffIconPacket        bool `toml:"buff_icon_packet"`
	ItemDescNoGfxFallback bool `toml:"item_desc_no_gfx_fallback"`
	SkillDelayPacket      bool `toml:"skill_delay_packet"`
	ShopBlessPrefix       bool `toml:"shop_bless_prefix"`
}

type setting func(string) error

func flag(dst *bool) setting {
	return func(s string) error {
		switch strings.ToLower(s) {
		case "true":
			*dst = true
		case "false":
			*dst = false
		default:
			return errors.New("expected true or false")
		}
		return nil
	}
}
func number[T ~int | ~int32](dst *T, low, high int) setting {
	return func(s string) error {
		n, err := strconv.Atoi(s)
		if err != nil || n < low || n > high {
			return fmt.Errorf("expected integer in [%d,%d]", low, high)
		}
		*dst = T(n)
		return nil
	}
}
func rate(dst *float64, scale float64) setting {
	return func(s string) error {
		n, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 || (scale == 100 && n > 100) {
			return errors.New("invalid rate")
		}
		*dst = n / scale
		return nil
	}
}
func duration(dst *time.Duration) setting {
	return func(s string) error {
		s = strings.ToLower(s)
		if days, ok := strings.CutSuffix(s, "d"); ok {
			n, err := strconv.ParseUint(days, 10, 16)
			if err != nil {
				return errors.New("invalid number of days")
			}
			s = strconv.FormatUint(n*24, 10) + "h"
		}
		d, err := time.ParseDuration(s)
		if err != nil || d <= 0 {
			return errors.New("invalid duration")
		}
		*dst = d
		return nil
	}
}

func (c *Config) applyEddySettings(path string) error {
	g := &c.Godot
	if c.EddyDir != "" || c.EddyEnvFile != "" {
		dir := c.EddyDir
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(filepath.Dir(path), dir)
		}
		r, a, ch := &c.Rates, &c.Gameplay, &c.Character
		chars := map[string]setting{}
		for i, name := range []string{"Prince", "Knight", "Elf", "Wizard", "Darkelf", "DragonKnight", "Illusionist"} {
			chars[name+"MaxHP"] = number(&ch.MaxHP[i], 1, math.MaxInt32)
			chars[name+"MaxMP"] = number(&ch.MaxMP[i], 1, math.MaxInt32)
		}
		for i := range 50 {
			chars[fmt.Sprintf("Lv%dExp", 50+i)] = func(value string) error {
				if n := len(r.HighLevelExpDivisors); n <= i {
					r.HighLevelExpDivisors = append(r.HighLevelExpDivisors, make([]int, i+1-n)...)
				}
				return number(&r.HighLevelExpDivisors[i], 1, math.MaxInt32)(value)
			}
		}
		// Never import Java's network binds, JDBC settings or credentials.
		files := []struct {
			name string
			keys map[string]setting
		}{
			{"server", map[string]setting{
				"MaximumOnlineUsers":     number(&c.Server.MaxOnlineUsers, 0, math.MaxInt32),
				"AutoCreateAccounts":     flag(&ch.AutoCreateAccounts),
				"AnnouncementsCycleTime": number(&a.AnnouncementsCycleMinutes, 0, math.MaxInt32),
				"AnnounceTimeDisplay":    flag(&a.AnnounceTimeDisplay),
			}},
			{"rates", map[string]setting{
				"RateXp": rate(&r.ExpRate, 1), "RateDropItems": rate(&r.DropRate, 1),
				"RateDropAdena": rate(&r.GoldRate, 1), "RateLawful": rate(&r.LawfulRate, 1),
				"RateKarma": rate(&r.KarmaRate, 1), "RateWeightLimit": rate(&a.RateWeightLimit, 1),
				"RateShopSellingPrice": rate(&r.ShopSellingPrice, 1), "RateShopPurchasingPrice": rate(&r.ShopPurchasingPrice, 1),
				"EnchantChanceWeapon": rate(&c.Enchant.WeaponChance, 100), "EnchantChanceArmor": rate(&c.Enchant.ArmorChance, 100),
				"AttrEnchantChance": rate(&c.Enchant.AttrChance, 100),
			}},
			{"charsettings", chars},
			{"altsettings", map[string]setting{
				"DefaultCharacterSlot":      number(&ch.DefaultSlots, 1, 255),
				"DeleteCharacterAfter7Days": flag(&ch.Delete7Days),
				"ChangeTitleByOneself":      flag(&ch.ChangeTitleByOneself),
				"GlobalChatLevel":           number(&a.GlobalChatLevel, 0, 255),
				"WhisperChatLevel":          number(&a.WhisperChatLevel, 0, 255),
				"WarTime":                   duration(&a.WarTime), "WarInterval": duration(&a.WarInterval),
				"HouseTaxInterval":           number(&a.HouseTaxIntervalDays, 1, 36500),
				"GodotBuffIconPacket":        flag(&g.BuffIconPacket),
				"GodotItemDescNoGfxFallback": flag(&g.ItemDescNoGfxFallback),
				"GodotSkillDelayPacket":      flag(&g.SkillDelayPacket),
				"GodotShopBlessPrefix":       flag(&g.ShopBlessPrefix),
				"SpellActionDelay":           flag(&a.SpellActionDelay),
			}},
			{"fights", nil}, {"record", nil},
		}
		found := false
		for _, file := range files {
			if c.EddyDir == "" {
				break
			}
			name := file.name + ".properties"
			f, err := os.Open(filepath.Join(dir, name))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			found = true
			err = c.readProperties(f, name, file.keys)
			f.Close()
			if err != nil {
				return err
			}
		}
		if c.EddyDir != "" && !found {
			return fmt.Errorf("no Eddy properties files in %s", dir)
		}
		// Only the same scalar gameplay keys as Config.java. No dotenv
		// expansion, shell evaluation, database URLs or credential imports.
		if c.EddyEnvFile != "" {
			vars := map[string]string{
				"AutoCreateAccounts": "AUTO_CREATE_ACCOUNTS",
				"RateXp":             "RATE_XP", "RateLawful": "RATE_LAWFUL", "RateKarma": "RATE_KARMA",
				"RateDropItems": "RATE_DROP_ITEMS", "RateDropAdena": "RATE_DROP_ADENA",
				"RateWeightLimit": "RATE_WEIGHT_LIMIT", "RateShopSellingPrice": "RATE_SHOP_SELLING_PRICE",
				"RateShopPurchasingPrice": "RATE_SHOP_PURCHASING_PRICE",
				"EnchantChanceWeapon":     "ENCHANT_CHANCE_WEAPON", "EnchantChanceArmor": "ENCHANT_CHANCE_ARMOR",
				"AttrEnchantChance": "ATTR_ENCHANT_CHANCE", "GlobalChatLevel": "GLOBAL_CHAT_LEVEL",
				"WhisperChatLevel": "WHISPER_CHAT_LEVEL", "WarTime": "WAR_TIME", "WarInterval": "WAR_INTERVAL",
				"ChangeTitleByOneself": "CHANGE_TITLE_BY_ONESELF", "HouseTaxInterval": "HOUSE_TAX_INTERVAL",
				"DeleteCharacterAfter7Days": "DELETE_CHARACTER_AFTER_7DAYS", "DefaultCharacterSlot": "DEFAULT_CHARACTER_SLOT",
				"GodotBuffIconPacket": "GODOT_BUFF_ICON_PACKET", "GodotItemDescNoGfxFallback": "GODOT_ITEM_DESC_NO_GFX_FALLBACK",
				"GodotSkillDelayPacket": "GODOT_SKILL_DELAY_PACKET", "GodotShopBlessPrefix": "GODOT_SHOP_BLESS_PREFIX",
				"SpellActionDelay":       "SPELL_ACTION_DELAY",
				"AnnouncementsCycleTime": "ANNOUNCEMENTS_CYCLE_TIME",
				"AnnounceTimeDisplay":    "ANNOUNCE_TIME_DISPLAY",
			}
			for k := range chars {
				env := strings.ToUpper(k)
				env = strings.Replace(env, "MAX", "_MAX_", 1)
				vars[k] = strings.Replace(env, "EXP", "_EXP", 1)
			}
			overrides := map[string]setting{}
			for _, f := range files {
				for key, fn := range f.keys {
					if env, ok := vars[key]; ok {
						overrides["L1J_"+env] = fn
					}
				}
			}
			name := c.EddyEnvFile
			if !filepath.IsAbs(name) {
				name = filepath.Join(filepath.Dir(path), name)
			}
			f, err := os.Open(name)
			if err != nil {
				return err
			}
			defer f.Close()
			sc := bufio.NewScanner(f)
			for sc.Scan() {
				k, v, ok := strings.Cut(strings.TrimSpace(sc.Text()), "=")
				k = strings.TrimSpace(k)
				fn := overrides[k]
				if !ok || fn == nil {
					continue
				}
				v, _, _ = strings.Cut(v, "#")
				v = strings.Trim(strings.TrimSpace(v), "'\"")
				if v == "" {
					continue
				}
				if err := fn(v); err != nil {
					return fmt.Errorf("Eddy %s: %w", k, err)
				}
			}
			if err := sc.Err(); err != nil {
				return err
			}
		}
	}
	for _, v := range []struct {
		name string
		dst  *bool
	}{
		{"L1J_GODOT_BUFF_ICON_PACKET", &g.BuffIconPacket},
		{"L1J_GODOT_ITEM_DESC_NO_GFX_FALLBACK", &g.ItemDescNoGfxFallback},
		{"L1J_GODOT_SKILL_DELAY_PACKET", &g.SkillDelayPacket},
		{"L1J_GODOT_SHOP_BLESS_PREFIX", &g.ShopBlessPrefix},
		{"L1J_SPELL_ACTION_DELAY", &c.Gameplay.SpellActionDelay},
		{"L1J_ANNOUNCE_TIME_DISPLAY", &c.Gameplay.AnnounceTimeDisplay},
	} {
		if s := strings.TrimSpace(os.Getenv(v.name)); s != "" {
			if err := flag(v.dst)(s); err != nil {
				return fmt.Errorf("%s: %w", v.name, err)
			}
		}
	}
	if s := strings.TrimSpace(os.Getenv("L1J_ANNOUNCEMENTS_CYCLE_TIME")); s != "" {
		if err := number(&c.Gameplay.AnnouncementsCycleMinutes, 0, math.MaxInt32)(s); err != nil {
			return fmt.Errorf("L1J_ANNOUNCEMENTS_CYCLE_TIME: %w", err)
		}
	}
	for _, n := range []float64{c.Rates.ShopSellingPrice, c.Rates.ShopPurchasingPrice} {
		if math.IsInf(n, 0) || math.IsNaN(n) || n <= 0 {
			return errors.New("shop rates must be positive and finite")
		}
	}
	return nil
}

// Only scalar settings are supported. Keep diagnostics free of values, even
// when an operator points the adapter at a real server.properties file.
func (c *Config) readProperties(f *os.File, name string, keys map[string]setting) error {
	sc := bufio.NewScanner(f)
	for line := 1; sc.Scan(); line++ {
		s := strings.TrimSpace(strings.TrimPrefix(sc.Text(), "\uFEFF"))
		if s == "" || strings.HasPrefix(s, "#") || strings.HasPrefix(s, "!") {
			continue
		}
		end := strings.IndexAny(s, "=:\t ")
		if end < 1 {
			return fmt.Errorf("%s:%d: expected property assignment", name, line)
		}
		k := s[:end]
		if apply := keys[k]; apply != nil {
			v := strings.TrimSpace(s[end:])
			if len(v) > 0 && (v[0] == '=' || v[0] == ':') {
				v = strings.TrimSpace(v[1:])
			}
			if err := apply(v); err != nil {
				return fmt.Errorf("%s:%d %s: %w", name, line, k, err)
			}
		} else {
			c.UnmappedEddyKeys = append(c.UnmappedEddyKeys, name+"."+k)
		}
	}
	return sc.Err()
}
