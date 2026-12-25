package system

import (
	"testing"

	"github.com/l1jgo/server/internal/handler"
	"github.com/l1jgo/server/internal/world"
)

func TestHealMemberKeepsSurvivalClock(t *testing.T) {
	sess := newSkillTestSession(t, 1)
	player := &world.PlayerInfo{Session: sess, Food: 225, FoodFullTime: 12345, HP: 10, MaxHP: 100}
	NewClanSystem(&handler.Deps{}).HealMember(sess, player, 40)
	if player.Food != 0 || player.FoodFullTime != 12345 || player.HP != 50 || !player.Dirty {
		t.Fatalf("food=%d clock=%d hp=%d dirty=%v", player.Food, player.FoodFullTime, player.HP, player.Dirty)
	}

	unchanged := &world.PlayerInfo{Food: 225, FoodFullTime: 9, HP: 1, MaxHP: 10}
	NewClanSystem(&handler.Deps{}).HealMember(sess, unchanged, 0)
	if unchanged.Food != 225 || unchanged.FoodFullTime != 9 || unchanged.HP != 1 || unchanged.Dirty {
		t.Fatalf("zero heal food=%d clock=%d hp=%d dirty=%v", unchanged.Food, unchanged.FoodFullTime, unchanged.HP, unchanged.Dirty)
	}
}
