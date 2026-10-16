package system

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	coresys "github.com/l1jgo/server/internal/core/system"
	"github.com/l1jgo/server/internal/handler"
	"github.com/l1jgo/server/internal/persist"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

// PersistenceSystem periodically auto-saves all online players' character data,
// inventory, bookmarks, known spells, and active buffs. Phase 5 (Persist).
type PersistenceSystem struct {
	world      *world.State
	charRepo   *persist.CharacterRepo
	itemRepo   *persist.ItemRepo
	buffRepo   *persist.BuffRepo
	walRepo    *persist.WALRepo
	log        *zap.Logger
	tickCount  int
	interval   int                 // each continuously online player is visited within N ticks
	players    []*world.PlayerInfo // scratch, owned by the game-loop goroutine
	autoBatch  []*world.PlayerInfo
	autoCredit int
	autoTick   int
	autoDue    map[int32]int
	autoSaved  int
	autoFailed bool
}

func NewPersistenceSystem(ws *world.State, charRepo *persist.CharacterRepo, itemRepo *persist.ItemRepo, buffRepo *persist.BuffRepo, walRepo *persist.WALRepo, log *zap.Logger, intervalTicks int) *PersistenceSystem {
	return &PersistenceSystem{
		world:    ws,
		charRepo: charRepo,
		itemRepo: itemRepo,
		buffRepo: buffRepo,
		walRepo:  walRepo,
		log:      log,
		interval: intervalTicks,
	}
}

func (s *PersistenceSystem) Phase() coresys.Phase { return coresys.PhasePersist }

func (s *PersistenceSystem) Update(_ time.Duration) {
	// Spread the same synchronous, authoritative save path across world ticks.
	// At 1000 players / 1500 ticks this saves at most one player per tick,
	// instead of blocking all input while saving the entire world at once.
	for _, p := range s.nextAutoSaveBatch() {
		saved, err := s.savePlayer(p, true)
		if err != nil {
			s.autoFailed = true
		}
		if saved {
			s.autoSaved++
		}
	}
	s.tickCount++
	if s.tickCount < max(1, s.interval) {
		return
	}
	s.tickCount = 0
	if s.autoSaved > 0 {
		s.log.Info("自動存檔完成", zap.Int("玩家存檔次數", s.autoSaved))
	}
	if !s.autoFailed {
		s.cleanupWAL()
	}
	s.autoSaved, s.autoFailed = 0, false
}

// nextAutoSaveBatch visits the earliest deadlines first. Rebuilding from live
// players avoids retaining logged-out sessions or starving newly joined ones.
// Fractional credit keeps N visits per interval, without increasing database
// writes with a stable population. Due players are still saved if population
// drops suddenly; lowering the new average rate must not delay an old deadline.
func (s *PersistenceSystem) nextAutoSaveBatch() []*world.PlayerInfo {
	s.autoTick++
	if s.autoDue == nil {
		s.autoDue = make(map[int32]int)
	}
	clear(s.players)
	s.players = s.players[:0]
	clear(s.autoBatch)
	s.autoBatch = s.autoBatch[:0]
	n := s.world.PlayerCount()
	if n == 0 {
		s.autoCredit = 0
		clear(s.autoDue)
		return nil
	}
	interval := max(1, s.interval)
	s.autoCredit += n
	quota := min(n, max(0, s.autoCredit/interval))
	overdue := false
	s.world.AllPlayers(func(p *world.PlayerInfo) {
		if _, ok := s.autoDue[p.CharID]; !ok {
			s.autoDue[p.CharID] = s.autoTick + interval - 1
		}
		if s.autoDue[p.CharID] <= s.autoTick {
			overdue = true
		}
		s.players = append(s.players, p)
	})
	for id := range s.autoDue {
		if s.world.GetByCharID(id) == nil {
			delete(s.autoDue, id)
		}
	}
	if quota == 0 && !overdue {
		return nil
	}
	sort.Slice(s.players, func(i, j int) bool {
		a, b := s.players[i].CharID, s.players[j].CharID
		if s.autoDue[a] != s.autoDue[b] {
			return s.autoDue[a] < s.autoDue[b]
		}
		return a < b
	})
	for i, p := range s.players {
		if i >= quota && s.autoDue[p.CharID] > s.autoTick {
			break
		}
		s.autoBatch = append(s.autoBatch, p)
		s.autoDue[p.CharID] = s.autoTick + interval
	}
	// Deadline-forced work borrows future credit, avoiding unnecessary extra
	// writes after a population change while keeping the save deadline intact.
	s.autoCredit -= len(s.autoBatch) * interval
	return s.autoBatch
}

// SaveAllPlayers persists all online players immediately, ignoring dirty flags.
// Called for graceful shutdown to ensure no data is lost.
func (s *PersistenceSystem) SaveAllPlayers() {
	s.savePlayers(false) // dirtyOnly=false → save all for shutdown safety
}

// SaveAllPlayersWithError 供 GM 存檔和關機使用，任一步失敗都回傳錯誤，避免顯示成功。
func (s *PersistenceSystem) SaveAllPlayersWithError() error {
	return s.savePlayers(false)
}

// savePlayers persists player data. If dirtyOnly is true, only saves players
// whose Dirty flag is set and resets the flag after successful save.
func (s *PersistenceSystem) savePlayers(dirtyOnly bool) error {
	count := 0
	var saveErr error
	s.world.AllPlayers(func(p *world.PlayerInfo) {
		saved, err := s.savePlayer(p, dirtyOnly)
		saveErr = errors.Join(saveErr, err)
		if saved {
			count++
		}
	})
	if count > 0 {
		s.log.Info("自動存檔完成", zap.Int("玩家數", count))
	}
	if saveErr == nil {
		saveErr = s.cleanupWAL()
	}
	return saveErr
}

// savePlayer remains on the game loop: no racing snapshots or stale inventory
// writes. Clear Dirty only after every component has been saved successfully.
func (s *PersistenceSystem) savePlayer(p *world.PlayerInfo, dirtyOnly bool) (bool, error) {
	if dirtyOnly && !p.Dirty {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var playerErr error
	recordError := func(step string, err error) {
		if err == nil {
			return
		}
		s.log.Error(step, zap.String("name", p.Name), zap.Error(err))
		playerErr = errors.Join(playerErr, fmt.Errorf("%s (%s): %w", step, p.Name, err))
	}

	// 儲存時必須扣除裝備加成和 buff 加成，只保存基礎值。
	// 否則重新登入時 InitEquipStats / loadAndRestoreBuffs 會重複疊加，造成屬性膨脹。
	eq := p.EquipBonuses
	var bStr, bDex, bCon, bWis, bIntel, bCha int16
	var bMaxHP, bMaxMP int32
	for _, b := range p.ActiveBuffs {
		bStr += b.DeltaStr
		bDex += b.DeltaDex
		bCon += b.DeltaCon
		bWis += b.DeltaWis
		bIntel += b.DeltaIntel
		bCha += b.DeltaCha
		bMaxHP += b.DeltaMaxHP
		bMaxMP += b.DeltaMaxMP
	}
	row := &persist.CharacterRow{
		Name:        p.Name,
		OriginalStr: p.OriginalStr,
		OriginalCon: p.OriginalCon,
		Level:       p.Level,
		Exp:         int64(p.Exp),
		HP:          p.HP,
		MP:          p.MP,
		MaxHP:       p.MaxHP - int32(eq.AddHP) - bMaxHP,
		MaxMP:       p.MaxMP - int32(eq.AddMP) - bMaxMP,
		X:           p.X,
		Y:           p.Y,
		MapID:       p.MapID,
		Heading:     p.Heading,
		Lawful:      p.Lawful,
		Str:         p.Str - int16(eq.AddStr) - bStr,
		Dex:         p.Dex - int16(eq.AddDex) - bDex,
		Con:         p.Con - int16(eq.AddCon) - bCon,
		Wis:         p.Wis - int16(eq.AddWis) - bWis,
		Cha:         p.Cha - int16(eq.AddCha) - bCha,
		Intel:       p.Intel - int16(eq.AddInt) - bIntel,
		BonusStats:  p.BonusStats,
		ElixirStats: p.ElixirStats,
		ClanID:      p.ClanID,
		ClanName:    p.ClanName,
		ClanRank:    p.ClanRank,
		Title:       p.Title,
		Karma:       p.Karma,
		PKCount:     p.PKCount,
		HellTime:    p.HellTime,
		ElfAttr:     p.ElfAttr,
		Food:        p.Food,
	}
	recordError("自動存檔角色失敗", s.charRepo.SaveCharacter(ctx, row))
	recordError("自動存檔背包失敗", s.itemRepo.SavePlayerInventory(ctx, p))
	recordError("自動存檔書籤失敗", s.charRepo.SaveBookmarks(ctx, p.Name, bookmarksToRows(p.Bookmarks)))
	recordError("自動存檔魔法書失敗", s.charRepo.SaveKnownSpells(ctx, p.Name, p.KnownSpells))
	if len(p.MapTimeUsed) > 0 {
		recordError("自動存檔限時地圖時間失敗", s.charRepo.SaveMapTimes(ctx, p.Name, p.MapTimeUsed))
	}
	// Save active buffs (including polymorph state)
	if s.buffRepo != nil {
		buffRows := handler.BuffRowsFromPlayer(p)
		recordError("自動存檔buff失敗", s.buffRepo.SaveBuffs(ctx, p.CharID, buffRows))
	}
	if playerErr != nil {
		p.Dirty = true
		return false, playerErr
	}
	p.Dirty = false
	return true, nil
}

func (s *PersistenceSystem) cleanupWAL() error {
	// Inventory saves already acknowledge their own WAL side atomically. This
	// cleanup may only complete entries whose BOTH participants were saved.
	if s.walRepo != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := s.walRepo.MarkProcessed(ctx); err != nil {
			s.log.Error("WAL MarkProcessed 失敗", zap.Error(err))
			return err
		}
	}
	return nil
}

// bookmarksToRows is defined in input.go (shared within the system package).
