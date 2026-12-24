package system

import (
	"os"
	"strings"
	"time"

	coresys "github.com/l1jgo/server/internal/core/system"
	"github.com/l1jgo/server/internal/handler"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

// Eddy AnnouncementsCycle: data/announceCycle.txt, first broadcast after 100s,
// then one line every AnnouncementsCycleTime minutes. Login announcements are
// loaded by Announcements.java but showAnnouncements has no caller, and
// S_CommonNews is commented out in C_AuthLogin, so this server does not send them.
const (
	announceCycleFile         = "data/announceCycle.txt"
	announceCycleInitialDelay = 100 * time.Second
)

// AnnounceCycleSystem broadcasts one server announcement per cycle.
type AnnounceCycleSystem struct {
	deps     *handler.Deps
	ws       *world.State
	path     string
	interval time.Duration
	initial  time.Duration
	showTime bool

	elapsed   time.Duration
	started   bool
	round     int
	lines     []string
	lastMod   time.Time
	firstBoot bool
	stripBOM  bool
}

// NewAnnounceCycleSystem builds the cycle. A missing or non-positive
// AnnouncementsCycleTime disables it. Zero Config keeps the Java defaults
// (10 minutes, show the file date) only when Config itself is nil; Load sets
// the same defaults before TOML is applied.
func NewAnnounceCycleSystem(ws *world.State, deps *handler.Deps) *AnnounceCycleSystem {
	minutes := 10
	show := true
	if deps != nil && deps.Config != nil {
		minutes = deps.Config.Gameplay.AnnouncementsCycleMinutes
		show = deps.Config.Gameplay.AnnounceTimeDisplay
	}
	s := &AnnounceCycleSystem{
		deps:      deps,
		ws:        ws,
		path:      announceCycleFile,
		showTime:  show,
		initial:   announceCycleInitialDelay,
		firstBoot: true,
		stripBOM:  true,
	}
	if minutes > 0 {
		s.interval = time.Duration(minutes) * time.Minute
	}
	return s
}

func (s *AnnounceCycleSystem) Phase() coresys.Phase { return coresys.PhasePostUpdate }

func (s *AnnounceCycleSystem) Update(dt time.Duration) {
	if s == nil || s.interval <= 0 {
		return
	}
	s.elapsed += dt
	wait := s.initial
	if s.started {
		wait = s.interval
	}
	if wait <= 0 || s.elapsed < wait {
		return
	}
	// One line per due tick. A stalled loop does not burst the missed rounds.
	s.elapsed = 0
	s.started = true
	s.broadcast()
}

func (s *AnnounceCycleSystem) broadcast() {
	s.reload()
	if s.firstBoot {
		return
	}
	if s.showTime && !s.lastMod.IsZero() {
		s.sendAll("(" + s.lastMod.Format("2006.01.02") + ")")
	}
	if len(s.lines) == 0 {
		return
	}
	s.round %= len(s.lines)
	s.sendAll(s.lines[s.round])
	s.round++
}

func (s *AnnounceCycleSystem) sendAll(msg string) {
	if s.ws == nil || msg == "" {
		return
	}
	s.ws.AllPlayers(func(p *world.PlayerInfo) {
		if p == nil || p.Session == nil {
			return
		}
		handler.SendSystemMessage(p.Session, msg)
	})
}

// reload matches AnnouncementsCycle.scanfile. The UTF-8 BOM flag stays false
// after the first stripped line, including across later file updates.
func (s *AnnounceCycleSystem) reload() {
	info, err := os.Stat(s.path)
	if err != nil {
		if !os.IsNotExist(err) {
			s.warn("讀取公告循環檔失敗", err)
			return
		}
		f, createErr := os.OpenFile(s.path, os.O_CREATE|os.O_RDONLY, 0644)
		if createErr != nil {
			s.warn("建立公告循環檔失敗", createErr)
			return
		}
		_ = f.Close()
		info, err = os.Stat(s.path)
		if err != nil {
			s.warn("讀取公告循環檔失敗", err)
			return
		}
	}
	if !s.firstBoot && !info.ModTime().After(s.lastMod) {
		return
	}
	text, err := os.ReadFile(s.path)
	if err != nil {
		s.warn("讀取公告循環檔失敗", err)
		return
	}
	lines, strip := nextAnnounceLines(string(text), s.stripBOM)
	s.lines = lines
	s.stripBOM = strip
	s.lastMod = info.ModTime()
	s.firstBoot = false
}

func (s *AnnounceCycleSystem) warn(msg string, err error) {
	if s.deps == nil || s.deps.Log == nil {
		return
	}
	s.deps.Log.Warn(msg, zap.String("path", s.path), zap.Error(err))
}

// nextAnnounceLines keeps Java's filters: drop blanks and '#' lines, and strip
// one leading BOM while stripBOM is still set.
func nextAnnounceLines(text string, stripBOM bool) ([]string, bool) {
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimRight(line, "\r")
		if stripBOM && strings.HasPrefix(line, "\uFEFF") {
			line = strings.TrimPrefix(line, "\uFEFF")
			stripBOM = false
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		lines = append(lines, line)
	}
	return lines, stripBOM
}
