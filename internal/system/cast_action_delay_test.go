package system

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/l1jgo/server/internal/config"
	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/handler"
	"github.com/l1jgo/server/internal/world"
)

func TestCastActionScaleMatchesEddyRates(t *testing.T) {
	if castActionScale(1000, 0, 0, false) != 1000 {
		t.Fatal("plain")
	}
	if castActionScale(1000, 1, 0, false) != 750 || castActionScale(1000, 2, 0, false) != 1333 {
		t.Fatal("haste or slow")
	}
	if castActionScale(1000, 0, 1, false) != 750 || castActionScale(1000, 0, 3, false) != 875 || castActionScale(1000, 0, 5, false) != 375 {
		t.Fatal("brave, elf cookie, or super haste")
	}
	if castActionScale(1000, 0, 4, false) != 1000 || castActionScale(1000, 0, 6, false) != 1000 {
		t.Fatal("move-only and attack-only brave must not shorten a spell")
	}
	if castActionScale(1000, 1, 1, true) != 491 {
		t.Fatal("haste, brave, and third speed stack as integer steps")
	}
}

func TestCastPlayedActionRewritesShadowPolymorph(t *testing.T) {
	if castPlayedAction(5727, data.ActSkillAttack, 5) != data.ActSkillBuff {
		t.Fatal("5727")
	}
	if castPlayedAction(5730, data.ActSkillAttack, 5) != data.ActSkillBuff {
		t.Fatal("5730")
	}
	for _, gfx := range []int{5733, 5736, 4013} {
		if castPlayedAction(gfx, data.ActSkillAttack, 21) != 21 {
			t.Fatalf("gfx %d", gfx)
		}
	}
	if castPlayedAction(37, data.ActSkillAttack, 5) != data.ActSkillAttack {
		t.Fatal("normal directional cast")
	}
	if castPlayedAction(5727, data.ActSkillBuff, 5) != data.ActSkillBuff {
		t.Fatal("non-directional casts are not rewritten")
	}
}

func TestCastActionDelayUsesExactFramesAndFallsBackToClass(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "spr.yaml")
	body := []byte("spr_actions:\n" +
		"  - {spr_id: 37, act_id: 18, framecount: 24, framerate: 24}\n" +
		"  - {spr_id: 37, act_id: 21, framecount: 30, framerate: 24}\n" +
		"  - {spr_id: 138, act_id: 19, framecount: 12, framerate: 24}\n" +
		"  - {spr_id: 61, act_id: 1, framecount: 24, framerate: 24}\n")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	spr, err := data.LoadSprTable(path)
	if err != nil {
		t.Fatal(err)
	}
	if spr.GetActionMs(37, 18) != 1000 || spr.GetAttackSpeed(61, 1) != 960 {
		t.Fatalf("exact=%d attack=%d", spr.GetActionMs(37, 18), spr.GetAttackSpeed(61, 1))
	}

	prince := &world.PlayerInfo{ClassID: 37, MoveSpeed: 1, BraveSpeed: 1}
	if got := castActionMilliseconds(prince, spr, data.ActSkillAttack); got != 562 {
		t.Fatalf("hasted brave cast = %d", got)
	}
	poly := &world.PlayerInfo{ClassID: 37, TempCharGfx: 138}
	if got := castActionMilliseconds(poly, spr, data.ActSkillAttack); got != 1000 {
		t.Fatalf("poly without action 18 must use the class sprite, got %d", got)
	}
	shadow := &world.PlayerInfo{ClassID: 37, TempCharGfx: 5727}
	if got := castActionMilliseconds(shadow, spr, data.ActSkillAttack); got != castActionFallbackMs {
		t.Fatalf("shadow cast plays action 19, which neither sprite has, got %d", got)
	}
	elfCookie := &world.PlayerInfo{ClassID: 37, TempCharGfx: 138}
	if got := castActionMilliseconds(elfCookie, spr, data.ActSkillBuff); got != 500 {
		t.Fatalf("poly action 19 = %d", got)
	}
	blood := &world.PlayerInfo{ClassID: 37, BraveSpeed: 6}
	if got := castActionMilliseconds(blood, spr, data.ActBowAttack); got != 937 {
		t.Fatalf("bloodlust shortens bow attacks, got %d", got)
	}
	if got := castActionMilliseconds(blood, spr, data.ActSkillAttack); got != 1000 {
		t.Fatalf("bloodlust must not shorten spells, got %d", got)
	}
	if castActionLockMs(400, 1000) != 1000 || castActionLockMs(1500, 1000) != 1500 {
		t.Fatal("lock takes the longer of reuse and motion")
	}
	if castActionSent(&data.SkillInfo{SkillID: 13, CastGfx: 1}) != true ||
		castActionSent(&data.SkillInfo{SkillID: 132}) ||
		castActionSent(&data.SkillInfo{SkillID: 87, CastGfx: 4434}) ||
		castActionSent(&data.SkillInfo{SkillID: 5, CastGfx: 169}) {
		t.Fatal("motion gate")
	}
}

func TestStartSkillDelayReportsTheActionLock(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "spr.yaml")
	if err := os.WriteFile(path, []byte("spr_actions:\n  - {spr_id: 37, act_id: 19, framecount: 24, framerate: 24}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	spr, err := data.LoadSprTable(path)
	if err != nil {
		t.Fatal(err)
	}
	s := &SkillSystem{deps: &handler.Deps{SprTable: spr, Config: &config.Config{}}}
	s.deps.Config.Gameplay.SpellActionDelay = true
	s.deps.Config.Godot.SkillDelayPacket = true
	player := &world.PlayerInfo{ClassID: 37, Session: newSkillTestSession(t, 1)}
	now := time.Now()
	skill := &data.SkillInfo{SkillID: 13, ActionID: data.ActSkillBuff, CastGfx: 751, ReuseDelay: 200}
	s.startSkillDelay(player, skill, now)
	if !player.SkillDelayUntil.Equal(now.Add(1000 * time.Millisecond)) {
		t.Fatalf("until %s", player.SkillDelayUntil.Sub(now))
	}
	pkts := drainSkillTestPackets(player.Session)
	if len(pkts) != 1 || pkts[0][0] != 250 || pkts[0][1] != 243 {
		t.Fatalf("delay packet %x", pkts)
	}
	s.deps.Config.Gameplay.SpellActionDelay = false
	s.startSkillDelay(player, skill, now)
	if !player.SkillDelayUntil.Equal(now.Add(200 * time.Millisecond)) {
		t.Fatal("disabled switch keeps the labeled reuse delay")
	}
}

func TestTripleArrowLocksOnlyNormalAttacks(t *testing.T) {
	player := &world.PlayerInfo{ClassID: 37, BraveSpeed: 1, MoveSpeed: 1}
	now := time.Now()
	lockNormalAttackAfterTripleArrow(player, nil, now)
	interval := castActionMilliseconds(player, nil, data.ActBowAttack)
	if interval != castActionScale(castActionFallbackMs, 1, 1, false) {
		t.Fatalf("fallback interval %d", interval)
	}
	want := now.Add(time.Duration(3*interval) * time.Millisecond)
	if !player.NormalAttackUntil.Equal(want) {
		t.Fatalf("lock %s", player.NormalAttackUntil.Sub(now))
	}
	if !now.Add(time.Millisecond).Before(player.NormalAttackUntil) {
		t.Fatal("the lock must still be active immediately after the skill")
	}
}
