package system

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/l1jgo/server/internal/handler"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/persist"
	"github.com/l1jgo/server/internal/world"
)

type auctionTestStore struct {
	entries  []persist.AuctionEntry
	requests []persist.AuctionSettlement
	fail     bool
	result   persist.AuctionSettlementResult
	bids     []persist.AuctionBid
}

func (r *auctionTestStore) LoadAll(context.Context) ([]persist.AuctionEntry, error) {
	return r.entries, nil
}
func (r *auctionTestStore) Bid(_ context.Context, req persist.AuctionBid) error {
	r.bids = append(r.bids, req)
	if r.fail {
		return errors.New("injected bid transaction failure")
	}
	return nil
}
func (r *auctionTestStore) InsertAuction(context.Context, *persist.AuctionEntry) error { return nil }
func (r *auctionTestStore) Settle(_ context.Context, req persist.AuctionSettlement) (persist.AuctionSettlementResult, error) {
	r.requests = append(r.requests, req)
	if r.fail {
		return persist.AuctionSettlementResult{}, errors.New("injected transaction failure")
	}
	return r.result, nil
}

func auctionMessages(p *world.PlayerInfo) map[uint16][]string {
	out := map[uint16][]string{}
	for _, b := range drainWarPackets(p) {
		if len(b) < 4 || b[0] != packet.S_OPCODE_MESSAGE_CODE {
			continue
		}
		r := packet.NewReader(b)
		id := r.ReadH()
		count := int(r.ReadC())
		args := make([]string, 0, count)
		for i := 0; i < count; i++ {
			args = append(args, r.ReadS())
		}
		out[id] = args
	}
	return out
}

func TestAuctionJavaFourSettlementPaths(t *testing.T) {
	for _, tc := range []struct {
		name          string
		owner, bidder bool
	}{
		{"transfer", true, true}, {"new owner", false, true}, {"cancel", true, false}, {"extend", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newWarTestEnv(t)
			seller := e.addPlayer(101, "seller", 1, 30)
			buyer := e.addPlayer(102, "buyer", 2, 30)
			seller.Inv = world.NewInventory()
			oldClan := e.addClan(1, "old", seller, 0)
			newClan := e.addClan(2, "new", buyer, 0)
			oldClan.HasHouse = 262145
			entry := persist.AuctionEntry{HouseID: 262145, Price: 100001, Bidder: "buyer", Deadline: e.now.Add(-time.Second)}
			if tc.owner {
				entry.OldOwnerID = 101
			}
			if tc.bidder {
				entry.BidderID = 102
			}
			store := &auctionTestStore{entries: []persist.AuctionEntry{entry}}
			if tc.bidder {
				store.result.ClanHouses = map[int32]int32{1: 0, 2: 262145}
			}
			s := NewAuctionSystem(e.ws, e.deps, store)
			s.now = func() time.Time { return e.now }
			s.Update(time.Minute - time.Nanosecond)
			if len(store.requests) != 0 {
				t.Fatal("settled before the minute check")
			}
			s.Update(time.Nanosecond)
			if len(store.requests) != 1 {
				t.Fatalf("requests=%d", len(store.requests))
			}
			req := store.requests[0]
			days := 10
			if !tc.owner && !tc.bidder {
				days = 5
			}
			want := e.now.AddDate(0, 0, days)
			if !req.Deadline.Equal(want) {
				t.Fatalf("deadline %v != %v", req.Deadline, want)
			}
			if tc.bidder && (oldClan.HasHouse != 0 || newClan.HasHouse != 262145) {
				t.Fatal("ownership not applied")
			}
			if !tc.bidder && oldClan.HasHouse != 262145 {
				t.Fatal("cancel changed ownership")
			}
			sellerMsg, buyerMsg := auctionMessages(seller), auctionMessages(buyer)
			if tc.owner && tc.bidder {
				if seller.Inv.GetAdena() != 90000 || req.SellerGold == nil {
					t.Fatal("missing gold created for seller with empty inventory")
				}
				if got := sellerMsg[527]; len(got) != 1 || got[0] != "90000" {
					t.Fatalf("seller message %+v", sellerMsg)
				}
			} else if tc.owner {
				if _, ok := sellerMsg[528]; !ok {
					t.Fatal("missing cancellation message")
				}
			} else if len(sellerMsg) > 0 {
				t.Fatal("not a seller")
			}
			if tc.bidder {
				if got := buyerMsg[524]; len(got) != 2 || got[0] != "100001" || got[1] != "buyer" {
					t.Fatalf("winner message %+v", buyerMsg)
				}
			} else if len(buyerMsg) > 0 {
				t.Fatal("not a bidder")
			}
			s.Update(time.Minute)
			if len(store.requests) != 1 {
				t.Fatal("duplicate settlement")
			}
			if !tc.owner && !tc.bidder {
				if s.GetEntry(entry.HouseID) == nil {
					t.Fatal("unsold public house removed")
				}
			} else if s.GetEntry(entry.HouseID) != nil {
				t.Fatal("settled listing retained")
			}
		})
	}
}

func TestAuctionFailureLeavesMemoryAndMessagesUnchangedUntilRetry(t *testing.T) {
	e := newWarTestEnv(t)
	seller := e.addPlayer(101, "renamed seller", 1, 30)
	seller.Inv = world.NewInventory()
	seller.Inv.AddItemWithID(777, world.AdenaItemID, 30, "gold", 318, 0, true, 0)
	clan := e.addClan(1, "old", seller, 0)
	clan.HasHouse = 262145
	store := &auctionTestStore{fail: true, entries: []persist.AuctionEntry{{HouseID: 262145, OldOwnerID: 101, OldOwner: "old name", BidderID: 102, Price: 100, Deadline: e.now.Add(-time.Second)}}, result: persist.AuctionSettlementResult{ClanHouses: map[int32]int32{1: 0}}}
	s := NewAuctionSystem(e.ws, e.deps, store)
	s.now = func() time.Time { return e.now }
	s.settleExpired()
	if seller.Inv.GetAdena() != 30 || clan.HasHouse != 262145 || s.GetEntry(262145) == nil || len(auctionMessages(seller)) != 0 {
		t.Fatal("failed transaction changed live state")
	}
	store.fail = false
	s.settleExpired()
	if seller.Inv.GetAdena() != 120 || clan.HasHouse != 0 || s.GetEntry(262145) != nil {
		t.Fatal("retry not applied")
	}
	if gold := store.requests[1].SellerGold; gold == nil || gold.ObjectID != 777 || gold.Count != 120 {
		t.Fatalf("snapshot %+v", gold)
	}
	s.settleExpired()
	if seller.Inv.GetAdena() != 120 || len(store.requests) != 2 {
		t.Fatal("refund repeated")
	}
}

func TestAuctionDeadlineBoundaryOfflineOwnerAndConfiguredTax(t *testing.T) {
	e := newWarTestEnv(t)
	e.now = time.Date(2026, 10, 15, 19, 42, 59, 0, time.FixedZone("Taipei", 8*3600))
	e.deps.Config.Gameplay.HouseTaxIntervalDays = 12
	store := &auctionTestStore{entries: []persist.AuctionEntry{{HouseID: 262145, OldOwnerID: 101, BidderID: 102, Price: 100, Deadline: e.now}}}
	s := NewAuctionSystem(e.ws, e.deps, store)
	s.now = func() time.Time { return e.now }
	s.settleExpired()
	if len(store.requests) != 0 {
		t.Fatal("Java requires strictly after deadline")
	}
	e.now = e.now.Add(time.Microsecond)
	s.settleExpired()
	if len(store.requests) != 1 || store.requests[0].SellerGold != nil {
		t.Fatal("offline owner must use DB inventory")
	}
	want := time.Date(2026, 10, 27, 19, 0, 0, 0, e.now.Location())
	if !store.requests[0].Deadline.Equal(want) {
		t.Fatal(store.requests[0].Deadline)
	}
	if got := auctionDeadlineAfterDays(e.now, 5); got.Day() != 20 || got.Hour() != 19 || got.Minute() != 0 {
		t.Fatal(got)
	}
}

func TestAuctionOverflowAndExpiredBidsDoNotMutate(t *testing.T) {
	e := newWarTestEnv(t)
	seller := e.addPlayer(101, "seller", 1, 30)
	seller.Inv = world.NewInventory()
	seller.Inv.AddItem(world.AdenaItemID, math.MaxInt32, "gold", 318, 0, true, 0)
	store := &auctionTestStore{entries: []persist.AuctionEntry{{HouseID: 262145, OldOwnerID: 101, BidderID: 102, Price: 100, Deadline: e.now.Add(-time.Second)}}}
	s := NewAuctionSystem(e.ws, e.deps, store)
	s.now = func() time.Time { return e.now }
	s.settleExpired()
	if len(store.requests) != 0 || s.GetEntry(262145) == nil || seller.Inv.GetAdena() != math.MaxInt32 {
		t.Fatal("overflow lost payout")
	}
	if s.PlaceBid(seller.Session, seller, 262145, 200) {
		t.Fatal("expired bid accepted")
	}
}

func TestAuctionBidFailureRetryAndJavaRefundMessage(t *testing.T) {
	e := newWarTestEnv(t)
	previous := e.addPlayer(101, "renamed previous", 1, 30)
	previous.Inv = world.NewInventory()
	buyer := e.addPlayer(102, "buyer", 2, 30)
	buyer.Inv = world.NewInventory()
	buyer.Inv.AddItemWithID(888, world.AdenaItemID, 300, "gold", 318, 0, true, 0)
	e.addClan(1, "old", previous, 0)
	e.addClan(2, "new", buyer, 0)
	store := &auctionTestStore{fail: true, entries: []persist.AuctionEntry{{HouseID: 262145, BidderID: 101, Bidder: "old name", Price: 100, Deadline: e.now.Add(time.Hour)}}}
	s := NewAuctionSystem(e.ws, e.deps, store)
	s.now = func() time.Time { return e.now }
	if s.PlaceBid(buyer.Session, buyer, 262145, 200) {
		t.Fatal("failed bid accepted")
	}
	if buyer.Inv.GetAdena() != 300 || previous.Inv.GetAdena() != 0 || s.GetEntry(262145).Price != 100 || len(auctionMessages(previous)) != 0 {
		t.Fatal("failed bid had side effects")
	}
	store.fail = false
	e.deps.Auction = s
	buyer.PendingAuctionHouseID = 262145
	w := packet.NewWriterWithOpcode(packet.C_OPCODE_HYPERTEXT_INPUT_RESULT)
	w.WriteD(70000)
	w.WriteD(200)
	w.WriteC(0)
	w.WriteS("agapply 262145")
	handler.HandleHypertextInputResult(buyer.Session, packet.NewReader(w.Bytes()), e.deps)
	if buyer.PendingAuctionHouseID != 0 {
		t.Fatal("amount request not consumed")
	}
	if buyer.Inv.GetAdena() != 100 || previous.Inv.GetAdena() != 100 || s.GetEntry(262145).BidderID != 102 {
		t.Fatal("bid/refund not applied")
	}
	if got := auctionMessages(previous)[525]; len(got) != 1 || got[0] != "100" {
		t.Fatalf("Java 525 needs refund amount, got %+v", got)
	}
	if s.PlaceBid(buyer.Session, buyer, 262145, 250) || len(store.bids) != 2 {
		t.Fatal("same bidder charged twice")
	}
	if !containsU16(serverMessageIDs(drainWarPackets(buyer)), 523) {
		t.Fatal("missing already-bidding response")
	}
}

func TestAuctionBidRevalidatesEligibility(t *testing.T) {
	for _, reason := range []string{"class", "leader", "level", "house", "other bid", "amount", "funds"} {
		t.Run(reason, func(t *testing.T) {
			e := newWarTestEnv(t)
			p := e.addPlayer(102, "buyer", 2, 30)
			p.Inv = world.NewInventory()
			p.Inv.AddItem(world.AdenaItemID, 300, "gold", 318, 0, true, 0)
			clan := e.addClan(2, "new", p, 0)
			store := &auctionTestStore{entries: []persist.AuctionEntry{{HouseID: 262145, Price: 100, Deadline: e.now.Add(time.Hour)}}}
			s := NewAuctionSystem(e.ws, e.deps, store)
			s.now = func() time.Time { return e.now }
			amount := int64(200)
			switch reason {
			case "class":
				p.ClassType = 1
			case "leader":
				clan.LeaderID = 999
			case "level":
				p.Level = 14
			case "house":
				clan.HasHouse = 262146
			case "other bid":
				s.entries[262146] = &persist.AuctionEntry{HouseID: 262146, BidderID: p.CharID}
			case "amount":
				amount = 99
			case "funds":
				amount = 301
			}
			if s.PlaceBid(p.Session, p, 262145, amount) || len(store.bids) > 0 || p.Inv.GetAdena() != 300 {
				t.Fatal("invalid bid changed state")
			}
		})
	}
}
