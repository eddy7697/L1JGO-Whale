package system

import (
	"context"
	"time"

	"github.com/l1jgo/server/internal/config"
	coresys "github.com/l1jgo/server/internal/core/system"
	"github.com/l1jgo/server/internal/handler"
	"github.com/l1jgo/server/internal/persist"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

const houseTaxCheckInterval = 10 * time.Minute
const houseTaxFee = 2000

// Eddy server.properties fixes Java's calendar to Asia/Taipei. Keep it explicit
// even when the Go server runs in a UTC container without an IANA zone database.
var houseTaxLocation = time.FixedZone("Asia/Taipei", 8*60*60)

type houseTaxStore interface {
	LoadAll(context.Context) ([]persist.HouseState, error)
	PayTax(context.Context, persist.HouseTaxPayment) error
	Foreclose(context.Context, persist.HouseTaxForeclosure) (persist.HouseTaxForeclosureResult, error)
}

// HouseTaxSystem runs on the game loop alongside AuctionSystem. DB commits
// precede all inventory, clan and auction-cache changes.
type HouseTaxSystem struct {
	deps    *handler.Deps
	ws      *world.State
	repo    houseTaxStore
	auction *AuctionSystem
	now     func() time.Time
	elapsed time.Duration
}

func NewHouseTaxSystem(ws *world.State, deps *handler.Deps, repo houseTaxStore, auction *AuctionSystem) *HouseTaxSystem {
	return &HouseTaxSystem{deps: deps, ws: ws, repo: repo, auction: auction,
		now: func() time.Time { return time.Now().In(houseTaxLocation) }, elapsed: houseTaxCheckInterval}
}

func (s *HouseTaxSystem) Phase() coresys.Phase { return coresys.PhasePostUpdate }

func (s *HouseTaxSystem) Update(dt time.Duration) {
	s.elapsed += dt
	if s.elapsed < houseTaxCheckInterval {
		return
	}
	s.elapsed = 0
	s.checkDeadlines()
}

func (s *HouseTaxSystem) taxDays() int {
	if s.deps.Config != nil && s.deps.Config.Gameplay.HouseTaxIntervalDays > 0 {
		return s.deps.Config.Gameplay.HouseTaxIntervalDays
	}
	return config.DefaultHouseTaxIntervalDays
}

func (s *HouseTaxSystem) TaxDeadline(houseID int32) (time.Time, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	houses, err := s.repo.LoadAll(ctx)
	if err != nil {
		s.deps.Log.Error("讀取盟屋稅期失敗", zap.Error(err))
		return time.Time{}, false
	}
	for _, h := range houses {
		if h.HouseID == houseID {
			return h.TaxDeadline.In(s.now().Location()), true
		}
	}
	return time.Time{}, false
}

func (s *HouseTaxSystem) PayTax(player *world.PlayerInfo, houseID int32) handler.HouseTaxPayResult {
	if player == nil || player.Inv == nil || houseID == 0 {
		return handler.HouseTaxPayFailed
	}
	clan := s.ws.Clans.GetClan(player.ClanID)
	if clan == nil || clan.HasHouse != houseID {
		return handler.HouseTaxPayFailed
	}
	deadline, ok := s.TaxDeadline(houseID)
	if !ok {
		return handler.HouseTaxPayFailed
	}
	// Java truncates the duration to whole days (towards zero), then uses
	// integer division for half the configured interval. Overdue houses can
	// still renew until the ten-minute controller actually reclaims them.
	if int(deadline.Sub(s.now())/(24*time.Hour)) >= s.taxDays()/2 {
		return handler.HouseTaxPayExempt
	}
	if player.Inv.GetAdena() < houseTaxFee {
		return handler.HouseTaxPayNotEnoughAdena
	}
	gold, err := auctionGoldAfter(player, -houseTaxFee)
	if err != nil {
		return handler.HouseTaxPayFailed
	}
	req := persist.HouseTaxPayment{HouseID: houseID, ClanID: clan.ClanID, CharID: player.CharID,
		PreviousDeadline: deadline, Deadline: auctionDeadlineAfterDays(deadline, s.taxDays()), Gold: *gold}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err = s.repo.PayTax(ctx, req); err != nil {
		s.deps.Log.Error("繳納盟屋稅失敗", zap.Int32("houseID", houseID), zap.Error(err))
		return handler.HouseTaxPayFailed
	}
	s.auction.applyGold(player, *gold)
	return handler.HouseTaxPayPaid
}

func (s *HouseTaxSystem) checkDeadlines() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	houses, err := s.repo.LoadAll(ctx)
	if err != nil {
		s.deps.Log.Error("讀取欠稅盟屋失敗", zap.Error(err))
		return
	}
	now := s.now()
	for _, h := range houses {
		if h.OnSale || !h.TaxDeadline.Before(now) {
			continue
		}
		auctionDeadline := auctionDeadlineAfterDays(now, 5)
		result, err := s.repo.Foreclose(ctx, persist.HouseTaxForeclosure{HouseID: h.HouseID, Now: now,
			AuctionDeadline: auctionDeadline, TaxDeadline: auctionDeadline.AddDate(0, 0, s.taxDays())})
		if err != nil {
			s.deps.Log.Error("欠稅盟屋收回失敗，保留狀態重試", zap.Int32("houseID", h.HouseID), zap.Error(err))
			continue
		}
		if result.Entry == nil {
			continue
		}
		for _, clanID := range result.ClanIDs {
			if clan := s.ws.Clans.GetClan(clanID); clan != nil {
				clan.HasHouse = 0
			}
		}
		entry := *result.Entry
		s.auction.entries[entry.HouseID] = &entry
	}
}
