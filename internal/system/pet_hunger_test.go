package system

import (
	"bytes"
	"testing"
	"time"

	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/handler"
	"github.com/l1jgo/server/internal/world"
)

func TestPetHungerFollowsEddyTimer(t *testing.T) {
	ws := world.NewState()
	master := addSkillTestPlayer(ws, &world.PlayerInfo{
		SessionID: 1, Session: newSkillTestSession(t, 1), CharID: 11, Name: "Aria",
		X: 100, Y: 100, MapID: 4,
	})
	pet := &world.PetInfo{
		ID: 2001, OwnerCharID: master.CharID, NpcID: 45034, Name: "wolf",
		Food: 4, Status: world.PetStatusAggressive,
		X: 100, Y: 100, MapID: 4, HP: 10, MaxHP: 10,
	}
	ws.AddPet(pet)
	ai := NewCompanionAISystem(ws, &handler.Deps{
		World: ws,
		PetTypes: data.NewPetTypeTable(&data.PetTypeInfo{
			BaseNpcID: 45034,
			DefyMsgID: 1074,
		}),
	})

	ai.tickPets(800 * time.Millisecond)
	if pet.Food != 4 || pet.Status != world.PetStatusAggressive {
		t.Fatalf("1 秒前不應扣飽食，food=%d status=%d", pet.Food, pet.Status)
	}

	ai.tickPets(200 * time.Millisecond)
	if pet.Food != 2 || pet.Status != world.PetStatusAggressive {
		t.Fatalf("第一次應扣到 2 且維持攻擊，food=%d status=%d", pet.Food, pet.Status)
	}
	if hungerShout(drainSkillTestPackets(master.Session), "wolf: $1074") {
		t.Fatal("尚未餓完不應廣播")
	}

	ai.tickPets(200 * time.Second)
	if pet.Food != 0 || pet.Status != world.PetStatusRest {
		t.Fatalf("第二次應餓到 0 並休息，food=%d status=%d", pet.Food, pet.Status)
	}
	if !hungerShout(drainSkillTestPackets(master.Session), "wolf: $1074") {
		t.Fatal("餓到 0 應廣播不服從訊息")
	}

	ai.tickPets(200 * time.Second)
	if pet.Food != 0 || pet.Status != world.PetStatusRest || !hungerShout(drainSkillTestPackets(master.Session), "wolf: $1074") {
		t.Fatal("持續飢餓應再廣播並留在休息")
	}
}

func TestHungryPetIgnoresSelectedTarget(t *testing.T) {
	f := newPetTargetFixture(t)
	f.pet.Food = 0
	f.selectTarget(f.victim.CharID)
	f.ai.tickPets(200 * time.Millisecond)
	if f.victim.HP != 1000 || f.pet.AggroPlayerID != 0 {
		t.Fatalf("飽食 0 不應接受指定目標，hp=%d aggro=%d", f.victim.HP, f.pet.AggroPlayerID)
	}
}

func hungerShout(packets [][]byte, text string) bool {
	want := []byte(text)
	for _, pkt := range packets {
		if len(pkt) > 0 && pkt[0] == 161 && bytes.Contains(pkt, want) {
			return true
		}
	}
	return false
}
