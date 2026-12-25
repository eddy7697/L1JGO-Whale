package handler

import (
	"encoding/binary"
	"testing"
	"time"

	l1net "github.com/l1jgo/server/internal/net"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/world"
)

func TestSurvivalShoutBonusMatchesEddy(t *testing.T) {
	add, gfx1, gfx2 := survivalShoutBonus(1000, 0, 11)
	if add != 0 || gfx1 != 8683 || gfx2 != 829 {
		t.Fatalf("zero minutes = %d %d %d", add, gfx1, gfx2)
	}
	add, gfx1, gfx2 = survivalShoutBonus(1000, 1, 11)
	if add != 10 || gfx1 != 8683 || gfx2 != 829 {
		t.Fatalf("1 minute = %d %d %d", add, gfx1, gfx2)
	}
	add, _, _ = survivalShoutBonus(1000, 29, 0)
	if add != 290 {
		t.Fatalf("29 minutes = %d", add)
	}
	if add, _, _ = survivalShoutBonus(50, 1, 0); add != 0 {
		t.Fatalf("truncated 1 minute heal = %d", add)
	}

	calls := pinSurvivalRolls(t, 0)
	add, gfx1, gfx2 = survivalShoutBonus(1000, 30, 6)
	if add != 20000 || gfx1 != 8684 || gfx2 != 8907 || *calls != 1 {
		t.Fatalf("enchant 6 roll 0 = %d %d %d calls %d", add, gfx1, gfx2, *calls)
	}
	calls = pinSurvivalRolls(t, 19)
	add, gfx1, gfx2 = survivalShoutBonus(100, 30, -1)
	if add != 2019 || gfx1 != 8684 || gfx2 != 8907 || *calls != 1 {
		t.Fatalf("negative enchant = %d %d %d calls %d", add, gfx1, gfx2, *calls)
	}
	calls = pinSurvivalRolls(t, 0)
	add, gfx1, gfx2 = survivalShoutBonus(1000, 30, 7)
	if add != 300 || gfx1 != 8685 || gfx2 != 8909 || *calls != 1 {
		t.Fatalf("enchant 7 roll 0 = %d %d %d", add, gfx1, gfx2)
	}
	calls = pinSurvivalRolls(t, 19)
	add, gfx1, gfx2 = survivalShoutBonus(1000, 30, 8)
	if add != 490 || gfx1 != 8685 || gfx2 != 8909 || *calls != 1 {
		t.Fatalf("enchant 8 roll 19 = %d %d %d", add, gfx1, gfx2)
	}
	calls = pinSurvivalRolls(t, 0)
	add, gfx1, gfx2 = survivalShoutBonus(1000, 30, 9)
	if add != 500 || gfx1 != 8773 || gfx2 != 8910 || *calls != 1 {
		t.Fatalf("enchant 9 roll 0 = %d %d %d", add, gfx1, gfx2)
	}
	calls = pinSurvivalRolls(t, 9)
	add, gfx1, gfx2 = survivalShoutBonus(1000, 30, 10)
	if add != 590 || gfx1 != 8773 || gfx2 != 8910 || *calls != 1 {
		t.Fatalf("enchant 10 roll 9 = %d %d %d", add, gfx1, gfx2)
	}
	calls = pinSurvivalRolls(t)
	add, gfx1, gfx2 = survivalShoutBonus(1000, 30, 11)
	if add != 700 || gfx1 != 8686 || gfx2 != 8908 || *calls != 0 {
		t.Fatalf("enchant 11 = %d %d %d calls %d", add, gfx1, gfx2, *calls)
	}
	if gfx := survivalPreviewGfx(10, 11); gfx != 8683 {
		t.Fatalf("preview under 30 minutes = %d", gfx)
	}
	if gfx := survivalPreviewGfx(30, 0); gfx != 8684 {
		t.Fatalf("preview enchant 0 = %d", gfx)
	}
	if gfx := survivalPreviewGfx(30, 11); gfx != 8686 {
		t.Fatalf("preview enchant 11 = %d", gfx)
	}
}

func TestSurvivalShoutCastFollowsEddy(t *testing.T) {
	t.Run("no weapon", func(t *testing.T) {
		scene := newSurvivalScene(t, 225, 10, 100, 1830, 0, false)
		scene.cast(5)
		if !survivalHasMessage(drainHandlerTestPackets(scene.sess), 1973) {
			t.Fatal("missing 1973")
		}
		if len(survivalEffects(drainHandlerTestPackets(scene.same))) != 0 || scene.player.Food != 225 {
			t.Fatal("no-weapon shout changed state or broadcast")
		}
	})

	t.Run("full hp before food", func(t *testing.T) {
		scene := newSurvivalScene(t, 100, 100, 100, 1830, 0, true)
		scene.cast(5)
		packets := drainHandlerTestPackets(scene.sess)
		if !survivalHasMessage(packets, 1974) || len(survivalEffects(packets)) != 0 {
			t.Fatalf("full hp packets = %x", packets)
		}
		if scene.player.Food != 100 {
			t.Fatalf("food = %d", scene.player.Food)
		}
	})

	t.Run("food below 225 is silent", func(t *testing.T) {
		scene := newSurvivalScene(t, 224, 10, 100, 1830, 11, true)
		scene.cast(5)
		if packets := drainHandlerTestPackets(scene.sess); len(packets) != 0 {
			t.Fatalf("packets = %x", packets)
		}
		if scene.player.Food != 224 || scene.player.HP != 10 {
			t.Fatalf("state food=%d hp=%d", scene.player.Food, scene.player.HP)
		}
	})

	t.Run("under one minute", func(t *testing.T) {
		scene := newSurvivalScene(t, 225, 10, 100, 30, 0, true)
		clock := scene.player.FoodFullTime
		scene.cast(5)
		packets := drainHandlerTestPackets(scene.sess)
		if !survivalHasMessage(packets, 1974) || len(survivalEffects(packets)) != 0 {
			t.Fatalf("packets = %x", packets)
		}
		if scene.player.Food != 225 || scene.player.FoodFullTime != clock {
			t.Fatalf("food=%d clock=%d", scene.player.Food, scene.player.FoodFullTime)
		}
	})

	t.Run("one minute", func(t *testing.T) {
		calls := pinSurvivalRolls(t)
		scene := newSurvivalScene(t, 225, 100, 1000, 90, 11, true)
		clock := scene.player.FoodFullTime
		scene.cast(5)
		assertSurvivalEffects(t, drainHandlerTestPackets(scene.sess), 8683, 829)
		assertSurvivalEffects(t, drainHandlerTestPackets(scene.same), 8683, 829)
		if other := drainHandlerTestPackets(scene.other); len(other) != 0 {
			t.Fatalf("other show received %x", other)
		}
		if scene.player.HP != 110 || scene.player.Food != 0 || scene.player.FoodFullTime != clock || !scene.player.Dirty || *calls != 0 {
			t.Fatalf("hp=%d food=%d clock=%d dirty=%v calls=%d", scene.player.HP, scene.player.Food, scene.player.FoodFullTime, scene.player.Dirty, *calls)
		}
	})

	t.Run("zero heal still plays both effects", func(t *testing.T) {
		scene := newSurvivalScene(t, 225, 10, 50, 90, 0, true)
		clock := scene.player.FoodFullTime
		scene.cast(5)
		packets := drainHandlerTestPackets(scene.sess)
		assertSurvivalEffects(t, packets, 8683, 829)
		if survivalHasFood(packets, 0) || survivalHasHP(packets) {
			t.Fatal("zero heal sent food or hp")
		}
		if scene.player.Food != 225 || scene.player.HP != 10 || scene.player.FoodFullTime != clock || scene.player.Dirty {
			t.Fatalf("state food=%d hp=%d dirty=%v", scene.player.Food, scene.player.HP, scene.player.Dirty)
		}
	})

	t.Run("thirty minutes enchant 6", func(t *testing.T) {
		calls := pinSurvivalRolls(t, 0)
		scene := newSurvivalScene(t, 225, 1, 1000, 1830, 6, true)
		clock := scene.player.FoodFullTime
		scene.cast(5)
		packets := drainHandlerTestPackets(scene.sess)
		assertSurvivalEffects(t, packets, 8684, 8907)
		if !survivalHasFood(packets, 0) || !survivalHasHP(packets) {
			t.Fatal("missing food or hp update")
		}
		if scene.player.HP != 1000 || scene.player.Food != 0 || scene.player.FoodFullTime != clock || *calls != 1 {
			t.Fatalf("hp=%d food=%d calls=%d", scene.player.HP, scene.player.Food, *calls)
		}
	})

	t.Run("enchant 7", func(t *testing.T) {
		pinSurvivalRolls(t, 19)
		scene := newSurvivalScene(t, 225, 1, 1000, 1830, 7, true)
		scene.cast(5)
		assertSurvivalEffects(t, drainHandlerTestPackets(scene.sess), 8685, 8909)
		if scene.player.HP != 491 || scene.player.Food != 0 {
			t.Fatalf("hp=%d food=%d", scene.player.HP, scene.player.Food)
		}
	})

	t.Run("enchant 9", func(t *testing.T) {
		pinSurvivalRolls(t, 9)
		scene := newSurvivalScene(t, 225, 1, 1000, 1830, 9, true)
		scene.cast(5)
		assertSurvivalEffects(t, drainHandlerTestPackets(scene.sess), 8773, 8910)
		if scene.player.HP != 591 {
			t.Fatalf("hp=%d", scene.player.HP)
		}
	})

	t.Run("enchant 11 does not roll", func(t *testing.T) {
		calls := pinSurvivalRolls(t)
		scene := newSurvivalScene(t, 225, 1, 1000, 1830, 11, true)
		scene.cast(5)
		assertSurvivalEffects(t, drainHandlerTestPackets(scene.sess), 8686, 8908)
		if scene.player.HP != 701 || *calls != 0 {
			t.Fatalf("hp=%d calls=%d", scene.player.HP, *calls)
		}
	})
}

func TestSurvivalShoutPreviewFollowsEddy(t *testing.T) {
	t.Run("under 30 minutes ignores enchant", func(t *testing.T) {
		calls := pinSurvivalRolls(t)
		scene := newSurvivalScene(t, 225, 10, 100, 630, 11, true)
		scene.cast(6)
		assertSurvivalEffects(t, drainHandlerTestPackets(scene.sess), 8683)
		assertSurvivalEffects(t, drainHandlerTestPackets(scene.same), 8683)
		if other := drainHandlerTestPackets(scene.other); len(other) != 0 {
			t.Fatalf("other show received %x", other)
		}
		if scene.player.Food != 225 || scene.player.HP != 10 || scene.player.Dirty || *calls != 0 {
			t.Fatalf("preview changed state food=%d hp=%d dirty=%v", scene.player.Food, scene.player.HP, scene.player.Dirty)
		}
	})

	t.Run("thirty minutes enchant 11", func(t *testing.T) {
		calls := pinSurvivalRolls(t)
		scene := newSurvivalScene(t, 0, 100, 100, 1830, 11, true)
		scene.cast(6)
		assertSurvivalEffects(t, drainHandlerTestPackets(scene.sess), 8686)
		if scene.player.Food != 0 || scene.player.HP != 100 || *calls != 0 {
			t.Fatal("preview changed state")
		}
	})

	t.Run("unset clock uses enchant graphic", func(t *testing.T) {
		scene := newSurvivalScene(t, 0, 10, 100, -1, 0, true)
		scene.cast(6)
		assertSurvivalEffects(t, drainHandlerTestPackets(scene.sess), 8684)
	})

	t.Run("no weapon", func(t *testing.T) {
		scene := newSurvivalScene(t, 225, 10, 100, 1830, 0, false)
		scene.cast(6)
		packets := drainHandlerTestPackets(scene.sess)
		if !survivalHasMessage(packets, 1973) || len(survivalEffects(packets)) != 0 {
			t.Fatalf("packets = %x", packets)
		}
	})
}

type survivalScene struct {
	sess, same, other *l1net.Session
	player            *world.PlayerInfo
	deps              *Deps
}

func newSurvivalScene(t *testing.T, food int16, hp, maxHP int32, ageSec int64, enchant int8, armed bool) *survivalScene {
	t.Helper()
	sess := newHandlerTestSession(t, 11)
	same := newHandlerTestSession(t, 12)
	other := newHandlerTestSession(t, 13)
	clock := time.Now().Unix() - ageSec
	if ageSec < 0 {
		clock = ageSec
	}
	player := &world.PlayerInfo{
		SessionID:    sess.ID,
		Session:      sess,
		CharID:       1001,
		Name:         "shout",
		X:            100,
		Y:            100,
		MapID:        4,
		ShowID:       7,
		Food:         food,
		FoodFullTime: clock,
		HP:           hp,
		MaxHP:        maxHP,
	}
	if armed {
		player.Equip.Set(world.SlotWeapon, &world.InvItem{EnchantLvl: enchant})
	}
	ws := world.NewState()
	ws.AddPlayer(player)
	ws.AddPlayer(&world.PlayerInfo{SessionID: same.ID, Session: same, CharID: 1002, Name: "near", X: 100, Y: 100, MapID: 4, ShowID: 7})
	ws.AddPlayer(&world.PlayerInfo{SessionID: other.ID, Session: other, CharID: 1003, Name: "other", X: 100, Y: 100, MapID: 4, ShowID: 8})
	return &survivalScene{sess: sess, same: same, other: other, player: player, deps: &Deps{World: ws}}
}

func (s *survivalScene) cast(data byte) {
	w := packet.NewWriterWithOpcode(packet.C_OPCODE_RANK_CONTROL)
	w.WriteC(data)
	w.WriteC(1)
	w.WriteS("unused")
	HandleRankControl(s.sess, packet.NewReader(w.Bytes()), s.deps)
}

func pinSurvivalRolls(t *testing.T, rolls ...int) *int {
	t.Helper()
	prev := survivalShoutIntn
	calls := 0
	survivalShoutIntn = func(bound int) int {
		calls++
		if calls > len(rolls) {
			t.Fatalf("unexpected Intn(%d)", bound)
		}
		roll := rolls[calls-1]
		if roll < 0 || roll >= bound {
			t.Fatalf("roll %d outside Intn(%d)", roll, bound)
		}
		return roll
	}
	t.Cleanup(func() { survivalShoutIntn = prev })
	return &calls
}

func survivalEffects(packets [][]byte) []uint16 {
	var gfx []uint16
	for _, b := range packets {
		if len(b) < 7 || b[0] != packet.S_OPCODE_EFFECT {
			continue
		}
		if binary.LittleEndian.Uint32(b[1:5]) != 1001 {
			continue
		}
		gfx = append(gfx, binary.LittleEndian.Uint16(b[5:7]))
	}
	return gfx
}

func assertSurvivalEffects(t *testing.T, packets [][]byte, want ...uint16) {
	t.Helper()
	got := survivalEffects(packets)
	if len(got) != len(want) {
		t.Fatalf("effects %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("effects %v, want %v", got, want)
		}
	}
}

func survivalHasMessage(packets [][]byte, id uint16) bool {
	for _, b := range packets {
		if len(b) >= 3 && b[0] == packet.S_OPCODE_MESSAGE_CODE && binary.LittleEndian.Uint16(b[1:3]) == id {
			return true
		}
	}
	return false
}

func survivalHasFood(packets [][]byte, food byte) bool {
	for _, b := range packets {
		if len(b) >= 3 && b[0] == packet.S_OPCODE_EVENT && b[1] == 11 && b[2] == food {
			return true
		}
	}
	return false
}

func survivalHasHP(packets [][]byte) bool {
	for _, b := range packets {
		if len(b) > 0 && b[0] == packet.S_OPCODE_HIT_POINT {
			return true
		}
	}
	return false
}
