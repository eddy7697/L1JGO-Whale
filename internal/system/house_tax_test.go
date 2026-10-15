package system

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/l1jgo/server/internal/handler"
	"github.com/l1jgo/server/internal/persist"
	"github.com/l1jgo/server/internal/world"
)

type houseTaxTestStore struct {
	houses         []persist.HouseState
	payments       []persist.HouseTaxPayment
	foreclosures   []persist.HouseTaxForeclosure
	fail, failLoad bool
}

func (r *houseTaxTestStore) LoadAll(context.Context) ([]persist.HouseState, error) {
	if r.failLoad {
		return nil, errors.New("load failed")
	}
	return r.houses, nil
}
func (r *houseTaxTestStore) PayTax(_ context.Context, req persist.HouseTaxPayment) error {
	r.payments = append(r.payments, req)
	if r.fail {
		return errors.New("payment failed")
	}
	for i := range r.houses {
		if r.houses[i].HouseID == req.HouseID {
			r.houses[i].TaxDeadline = req.Deadline
		}
	}
	return nil
}
func (r *houseTaxTestStore) Foreclose(_ context.Context, req persist.HouseTaxForeclosure) (persist.HouseTaxForeclosureResult, error) {
	r.foreclosures = append(r.foreclosures, req)
	if r.fail {
		return persist.HouseTaxForeclosureResult{}, errors.New("foreclosure failed")
	}
	for i := range r.houses {
		if r.houses[i].HouseID == req.HouseID {
			r.houses[i].OnSale = true
		}
	}
	return persist.HouseTaxForeclosureResult{Entry: &persist.AuctionEntry{HouseID: req.HouseID, Price: 100000, Deadline: req.AuctionDeadline}, ClanIDs: []int32{1, 2}}, nil
}

func TestHouseTaxJavaPaymentBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name      string
		days      int
		remaining time.Duration
		gold      int32
		want      handler.HouseTaxPayResult
	}{
		{"half interval free even without gold", 10, 5 * 24 * time.Hour, 0, handler.HouseTaxPayExempt},
		{"one second below half pays", 10, 5*24*time.Hour - time.Second, 3000, handler.HouseTaxPayPaid},
		{"not enough", 10, time.Hour, 1999, handler.HouseTaxPayNotEnoughAdena},
		{"exact fee", 10, time.Hour, 2000, handler.HouseTaxPayPaid},
		{"overdue before controller may renew", 10, -time.Hour, 3000, handler.HouseTaxPayPaid},
		{"odd interval integer half", 7, 3 * 24 * time.Hour, 0, handler.HouseTaxPayExempt},
		{"configured interval", 12, 5 * 24 * time.Hour, 3000, handler.HouseTaxPayPaid},
		{"default interval", 0, 4 * 24 * time.Hour, 3000, handler.HouseTaxPayPaid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newWarTestEnv(t)
			e.now = time.Date(2026, 10, 15, 19, 42, 59, 0, time.FixedZone("Taipei", 8*3600))
			e.deps.Config.Gameplay.HouseTaxIntervalDays = tc.days
			p := e.addPlayer(101, "member", 1, 30)
			p.Inv = world.NewInventory()
			p.Inv.AddItemWithID(777, world.AdenaItemID, tc.gold, "gold", 318, 0, true, 0)
			clan := e.addClan(1, "owner", p, 0)
			clan.HasHouse = 262145
			deadline := e.now.Add(tc.remaining)
			store := &houseTaxTestStore{houses: []persist.HouseState{{HouseID: 262145, TaxDeadline: deadline, OnSale: true}}}
			auction := NewAuctionSystem(e.ws, e.deps, &auctionTestStore{})
			s := NewHouseTaxSystem(e.ws, e.deps, store, auction)
			s.now = func() time.Time { return e.now }
			if got := s.PayTax(p, 262145); got != tc.want {
				t.Fatalf("result %v want %v", got, tc.want)
			}
			if tc.want == handler.HouseTaxPayPaid {
				days := tc.days
				if days <= 0 {
					days = 10
				}
				want := auctionDeadlineAfterDays(deadline, days)
				if p.Inv.GetAdena() != tc.gold-2000 || len(store.payments) != 1 || !store.houses[0].TaxDeadline.Equal(want) {
					t.Fatal("incorrect payment", store.payments)
				}
				if !store.payments[0].PreviousDeadline.Equal(deadline) || store.payments[0].Gold.ObjectID != 777 {
					t.Fatal("lost live snapshot")
				}
				if got := s.PayTax(p, 262145); got != handler.HouseTaxPayExempt || len(store.payments) != 1 {
					t.Fatal("repeat payment was charged")
				}
			} else if p.Inv.GetAdena() != tc.gold || len(store.payments) != 0 || !store.houses[0].TaxDeadline.Equal(deadline) {
				t.Fatal("nonpayment changed state")
			}
		})
	}
}

func TestHouseTaxFailedPaymentAndOwnership(t *testing.T) {
	e := newWarTestEnv(t)
	p := e.addPlayer(101, "member", 1, 30)
	p.Inv = world.NewInventory()
	p.Inv.AddItemWithID(777, world.AdenaItemID, 3000, "gold", 318, 0, true, 0)
	clan := e.addClan(1, "owner", p, 0)
	clan.HasHouse = 262145
	store := &houseTaxTestStore{fail: true, houses: []persist.HouseState{{HouseID: 262145, TaxDeadline: e.now}}}
	auction := NewAuctionSystem(e.ws, e.deps, &auctionTestStore{})
	s := NewHouseTaxSystem(e.ws, e.deps, store, auction)
	s.now = func() time.Time { return e.now }
	if s.PayTax(p, 262145) != handler.HouseTaxPayFailed || p.Inv.GetAdena() != 3000 || !store.houses[0].TaxDeadline.Equal(e.now) {
		t.Fatal("failed charge changed state")
	}
	store.fail = false
	store.failLoad = true
	if s.PayTax(p, 262145) != handler.HouseTaxPayFailed || len(store.payments) != 1 {
		t.Fatal("paid despite load failure")
	}
	store.failLoad = false
	clan.HasHouse = 0
	if s.PayTax(p, 262145) != handler.HouseTaxPayFailed || len(store.payments) != 1 {
		t.Fatal("nonowner paid")
	}
	clan.HasHouse = 262145
	if s.PayTax(p, 262145) != handler.HouseTaxPayPaid || p.Inv.GetAdena() != 1000 {
		t.Fatal("retry failed")
	}
}

func TestHouseTaxDeadlineUsesJavaTimezoneAfterReload(t *testing.T) {
	e := newWarTestEnv(t)
	store := &houseTaxTestStore{houses: []persist.HouseState{{HouseID: 262145,
		TaxDeadline: time.Date(2026, 10, 31, 20, 0, 0, 0, time.UTC)}}}
	s := NewHouseTaxSystem(e.ws, e.deps, store, NewAuctionSystem(e.ws, e.deps, &auctionTestStore{}))
	deadline, ok := s.TaxDeadline(262145)
	if !ok || deadline.Month() != time.November || deadline.Day() != 1 || deadline.Hour() != 4 {
		t.Fatal("UTC database timestamp not converted to Java calendar", deadline)
	}
	if _, ok := s.TaxDeadline(0); ok {
		t.Fatal("unknown house found")
	}
}

func TestHouseTaxStartupCadenceAndForeclosureRetry(t *testing.T) {
	e := newWarTestEnv(t)
	e.now = time.Date(2026, 10, 15, 19, 42, 59, 0, time.FixedZone("Taipei", 8*3600))
	e.deps.Config.Gameplay.HouseTaxIntervalDays = 12
	p := e.addPlayer(101, "owner", 1, 30)
	clan := e.addClan(1, "owner", p, 0)
	clan.HasHouse = 262145
	p2 := e.addPlayer(102, "owner2", 2, 30)
	clan2 := e.addClan(2, "owner2", p2, 0)
	clan2.HasHouse = 262145
	store := &houseTaxTestStore{fail: true, houses: []persist.HouseState{
		{HouseID: 262145, TaxDeadline: e.now.Add(-time.Second)},
		{HouseID: 262146, TaxDeadline: e.now},
		{HouseID: 262147, TaxDeadline: e.now.Add(-24 * time.Hour), OnSale: true},
	}}
	auction := NewAuctionSystem(e.ws, e.deps, &auctionTestStore{})
	s := NewHouseTaxSystem(e.ws, e.deps, store, auction)
	s.now = func() time.Time { return e.now }
	s.Update(0)
	if len(store.foreclosures) != 1 || clan.HasHouse != 262145 || auction.GetEntry(262145) != nil {
		t.Fatal("startup scan/failure isolation")
	}
	s.Update(10*time.Minute - time.Nanosecond)
	if len(store.foreclosures) != 1 {
		t.Fatal("checked too early")
	}
	store.fail = false
	s.Update(time.Nanosecond)
	if len(store.foreclosures) != 2 || clan.HasHouse != 0 || clan2.HasHouse != 0 || auction.GetEntry(262145) == nil {
		t.Fatal("retry did not apply committed state")
	}
	req := store.foreclosures[1]
	want := time.Date(2026, 10, 20, 19, 0, 0, 0, e.now.Location())
	if !req.AuctionDeadline.Equal(want) || !req.TaxDeadline.Equal(want.AddDate(0, 0, 12)) {
		t.Fatal("incorrect foreclosure deadlines", req)
	}
	s.Update(10 * time.Minute)
	if len(store.foreclosures) != 2 {
		t.Fatal("reclaimed twice")
	}
}
