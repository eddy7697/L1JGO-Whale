package handler

import (
	"bytes"
	"testing"

	"github.com/l1jgo/server/internal/net"
	"github.com/l1jgo/server/internal/world"
)

func TestPetMenuFoodLabelFollowsEddyBands(t *testing.T) {
	cases := []struct {
		food int
		want string
	}{
		{100, "$612"},
		{81, "$612"},
		{80, "$611"},
		{61, "$611"},
		{60, "$610"},
		{31, "$610"},
		{30, "$609"},
		{11, "$609"},
		{10, "$608"},
		{0, "$608"},
	}
	for _, tc := range cases {
		sess := newRecallSession(t, 1)
		sendPetMenu(sess, &world.PetInfo{ID: 9, Name: "a", Food: tc.food}, 0)
		pkts := drainHandlerTestPackets(sess)
		if len(pkts) != 1 || !bytes.Contains(pkts[0], []byte(tc.want)) {
			t.Fatalf("food %d: menu missing %s, packets=%x", tc.food, tc.want, pkts)
		}
	}
}

type capturePetGive struct {
	PetLifecycleManager
	count int32
}

func (c *capturePetGive) GiveToPet(_ *net.Session, _ *world.PlayerInfo, _ *world.PetInfo, _ *world.InvItem, count int32) {
	c.count = count
}

func TestGiveItemPassesFoodCountToPet(t *testing.T) {
	ws, giver, _ := newGivePair(t)
	pet := &world.PetInfo{ID: 200000201, OwnerCharID: giver.CharID, X: giver.X, Y: giver.Y, MapID: giver.MapID}
	ws.AddPet(pet)
	item := giver.Inv.AddItem(90001, 6, "meat", 0, 0, true, 1)
	capture := &capturePetGive{}
	HandleGiveItem(giver.Session, giveItemPacket(pet.ID, item.ObjectID, 4), &Deps{World: ws, PetLife: capture})
	if capture.count != 4 || item.Count != 6 {
		t.Fatalf("應把封包數量 4 交給寵物且先不消耗，count=%d left=%d", capture.count, item.Count)
	}
}
