package system

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/l1jgo/server/internal/config"
	coresys "github.com/l1jgo/server/internal/core/system"
	"github.com/l1jgo/server/internal/handler"
	"github.com/l1jgo/server/internal/net"
	"github.com/l1jgo/server/internal/persist"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

// Java AuctionTimeController 每分鐘檢查一次。
const auctionSettleInterval = time.Minute

type auctionStore interface {
	LoadAll(context.Context) ([]persist.AuctionEntry, error)
	Bid(context.Context, persist.AuctionBid) error
	InsertAuction(context.Context, *persist.AuctionEntry) error
	Settle(context.Context, persist.AuctionSettlement) (persist.AuctionSettlementResult, error)
}

// AuctionSystem 血盟小屋拍賣系統。
// Phase 3 System：記憶體快取 + 出價 + 定時結算。
type AuctionSystem struct {
	deps    *handler.Deps
	ws      *world.State
	repo    auctionStore
	log     *zap.Logger
	elapsed time.Duration
	now     func() time.Time

	// 記憶體快取：houseID → entry
	entries map[int32]*persist.AuctionEntry
}

// NewAuctionSystem 建構拍賣系統（啟動時從 DB 載入所有拍賣記錄）。
func NewAuctionSystem(ws *world.State, deps *handler.Deps, repo auctionStore) *AuctionSystem {
	s := &AuctionSystem{
		deps:    deps,
		ws:      ws,
		repo:    repo,
		now:     time.Now,
		log:     deps.Log,
		entries: make(map[int32]*persist.AuctionEntry),
	}

	// 載入所有拍賣記錄到記憶體
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	list, err := repo.LoadAll(ctx)
	if err != nil {
		deps.Log.Error("載入拍賣資料失敗", zap.Error(err))
		return s
	}
	for i := range list {
		e := list[i]
		s.entries[e.HouseID] = &e
	}
	deps.Log.Info("拍賣資料載入完成", zap.Int("筆數", len(s.entries)))
	return s
}

func (s *AuctionSystem) Phase() coresys.Phase { return coresys.PhasePostUpdate }

func (s *AuctionSystem) Update(dt time.Duration) {
	s.elapsed += dt
	if s.elapsed < auctionSettleInterval {
		return
	}
	s.elapsed = 0
	s.settleExpired()
}

// --- AuctionManager 介面實作 ---

// GetEntriesForTown 取得指定城鎮的拍賣列表（依 NPC 座標過濾）。
func (s *AuctionSystem) GetEntriesForTown(npcX, npcY int32) []*persist.AuctionEntry {
	min, max := handler.TownHouseRange(npcX, npcY)
	if min == 0 && max == 0 {
		return nil
	}
	var result []*persist.AuctionEntry
	for _, e := range s.entries {
		if e.HouseID >= min && e.HouseID <= max {
			result = append(result, e)
		}
	}
	return result
}

// GetEntry 取得指定小屋的拍賣記錄。
func (s *AuctionSystem) GetEntry(houseID int32) *persist.AuctionEntry {
	return s.entries[houseID]
}

// PlaceBid 驗證到期與資格，再以同一交易完成扣款、退款及更新出價。
func (s *AuctionSystem) PlaceBid(sess *net.Session, player *world.PlayerInfo, houseID int32, amount int64) bool {
	entry := s.entries[houseID]
	now := s.clock()
	if entry == nil || now.After(entry.Deadline) || amount <= 0 || amount > 2_000_000_000 {
		return false
	}
	clan := s.ws.Clans.GetClan(player.ClanID)
	if player.ClassType != 0 || clan == nil || clan.LeaderID != player.CharID {
		handler.SendServerMessage(sess, 518)
		return false
	}
	if player.Level < 15 {
		handler.SendServerMessage(sess, 519)
		return false
	}
	if clan.HasHouse != 0 {
		handler.SendServerMessage(sess, 521)
		return false
	}
	for _, other := range s.entries {
		if other.BidderID == player.CharID {
			handler.SendServerMessage(sess, 523)
			return false
		}
	}
	if amount < entry.Price || (entry.BidderID != 0 && amount == entry.Price) {
		return false
	}
	payer, err := auctionGoldAfter(player, -amount)
	if err != nil {
		handler.SendServerMessage(sess, 189)
		return false
	}
	req := persist.AuctionBid{Entry: *entry, Now: now, Amount: amount, BidderID: player.CharID, BidderName: player.Name, BidderGold: *payer}
	previous := s.ws.GetByCharID(entry.BidderID)
	if previous != nil {
		req.PreviousGold, err = auctionGoldAfter(previous, entry.Price)
		if err != nil {
			s.log.Error("拍賣退款超過金幣上限", zap.Error(err))
			return false
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err = s.repo.Bid(ctx, req); err != nil {
		s.log.Error("拍賣出價交易失敗", zap.Error(err))
		return false
	}
	s.applyGold(player, req.BidderGold)
	if previous != nil {
		s.applyGold(previous, *req.PreviousGold)
		handler.SendServerMessageArgs(previous.Session, 525, strconv.FormatInt(entry.Price, 10))
	}
	entry.Price, entry.Bidder, entry.BidderID = amount, player.Name, player.CharID
	return true
}

// IsAlreadyBidding 檢查玩家是否已在其他拍賣中出價。
func (s *AuctionSystem) IsAlreadyBidding(charName string) bool {
	for _, e := range s.entries {
		if e.Bidder == charName {
			return true
		}
	}
	return false
}

// CreateSale 將小屋上架至拍賣（Java agsell：5 天截止、賣家 = pc）。
// 同一 houseID 已有 entry 時回傳 false。
// WAL 保護：先寫 DB 再加入記憶體快取。
func (s *AuctionSystem) CreateSale(entry *persist.AuctionEntry) bool {
	if entry == nil || entry.HouseID == 0 {
		return false
	}
	if _, exists := s.entries[entry.HouseID]; exists {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.repo.InsertAuction(ctx, entry); err != nil {
		s.log.Error("新增拍賣失敗",
			zap.Int32("houseID", entry.HouseID),
			zap.String("oldOwner", entry.OldOwner),
			zap.Error(err))
		return false
	}
	cached := *entry
	s.entries[entry.HouseID] = &cached
	s.log.Info("上架拍賣",
		zap.Int32("houseID", entry.HouseID),
		zap.String("oldOwner", entry.OldOwner),
		zap.Int64("price", entry.Price),
		zap.Time("deadline", entry.Deadline))
	return true
}

// --- 結算邏輯 ---

func (s *AuctionSystem) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// Java Calendar.add(DATE,n)，保留小時、清除分鐘與秒。
func auctionDeadlineAfterDays(now time.Time, days int) time.Time {
	t := now.AddDate(0, 0, days)
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), 0, 0, 0, t.Location())
}

func (s *AuctionSystem) taxDays() int {
	if s.deps != nil && s.deps.Config != nil && s.deps.Config.Gameplay.HouseTaxIntervalDays > 0 {
		return s.deps.Config.Gameplay.HouseTaxIntervalDays
	}
	return config.DefaultHouseTaxIntervalDays
}

// settleExpired 依 Java 四個分支結算；持久化成功後才改記憶體／發通知。
func (s *AuctionSystem) settleExpired() {
	now := s.clock()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, entry := range s.entries {
		if !now.After(entry.Deadline) {
			continue
		}
		if err := s.settleEntry(ctx, entry, now); err != nil {
			s.log.Error("拍賣結算失敗，保留公告重試", zap.Int32("houseID", entry.HouseID), zap.Error(err))
		}
	}
}

func (s *AuctionSystem) settleEntry(ctx context.Context, entry *persist.AuctionEntry, now time.Time) error {
	extend := entry.OldOwnerID == 0 && entry.BidderID == 0
	deadline := auctionDeadlineAfterDays(now, s.taxDays())
	if extend {
		deadline = auctionDeadlineAfterDays(now, 5)
	}
	req := persist.AuctionSettlement{Entry: *entry, Now: now, Deadline: deadline}
	seller := s.ws.GetByCharID(entry.OldOwnerID)
	payout := entry.Price * 9 / 10
	if seller != nil && entry.BidderID != 0 {
		var err error
		req.SellerGold, err = auctionGoldAfter(seller, payout)
		if err != nil {
			return err
		}
	}
	result, err := s.repo.Settle(ctx, req)
	if err != nil {
		return err
	}
	if extend {
		entry.Deadline = deadline
		return nil
	}
	for clanID, houseID := range result.ClanHouses {
		if clan := s.ws.Clans.GetClan(clanID); clan != nil {
			clan.HasHouse = houseID
		}
	}
	delete(s.entries, entry.HouseID)
	if seller != nil {
		if entry.BidderID == 0 {
			handler.SendServerMessage(seller.Session, 528)
		} else {
			s.applyGold(seller, *req.SellerGold)
			handler.SendServerMessageArgs(seller.Session, 527, strconv.FormatInt(payout, 10))
		}
	}
	if bidder := s.ws.GetByCharID(entry.BidderID); bidder != nil {
		handler.SendServerMessageArgs(bidder.Session, 524, strconv.FormatInt(entry.Price, 10), entry.Bidder)
	}
	return nil
}

// auctionGoldAfter 不修改背包；DB 成功後才套用。
func auctionGoldAfter(player *world.PlayerInfo, delta int64) (*persist.AuctionGold, error) {
	inv, err := player.InventoryForSave()
	if err != nil {
		return nil, err
	}
	count := int64(player.Inv.GetAdena()) + delta
	if count < 0 || count+int64(player.TradeGold) > math.MaxInt32 {
		return nil, fmt.Errorf("auction gold outside supported range")
	}
	objID := int32(0)
	if gold := player.Inv.FindByItemID(world.AdenaItemID); gold != nil {
		objID = gold.ObjectID
	}
	if objID == 0 {
		objID = world.NextItemObjID()
	}
	return &persist.AuctionGold{ObjectID: objID, Count: int32(count), Inventory: inv, Equipment: &player.Equip, ReservedGold: player.TradeGold}, nil
}

func (s *AuctionSystem) applyGold(player *world.PlayerInfo, snapshot persist.AuctionGold) {
	gold := player.Inv.FindByItemID(world.AdenaItemID)
	if gold == nil {
		name, gfx, weight := "金幣", int32(318), int32(0)
		if s.deps.Items != nil {
			if tmpl := s.deps.Items.Get(world.AdenaItemID); tmpl != nil {
				name, gfx, weight = tmpl.Name, tmpl.InvGfx, tmpl.Weight
			}
		}
		gold = player.Inv.AddItemWithID(snapshot.ObjectID, world.AdenaItemID, snapshot.Count, name, gfx, weight, true, 0)
		gold.Identified = true
		handler.SendAddItem(player.Session, gold)
	} else {
		gold.Count = snapshot.Count
		handler.SendAdenaUpdate(player.Session, player)
	}
	player.Dirty = true
}
