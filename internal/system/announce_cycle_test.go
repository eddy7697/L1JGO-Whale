package system

import (
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/l1jgo/server/internal/config"
	"github.com/l1jgo/server/internal/handler"
	l1net "github.com/l1jgo/server/internal/net"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

func TestNextAnnounceLinesSkipsCommentsAndStripsOneBOM(t *testing.T) {
	lines, strip := nextAnnounceLines("\uFEFF# hidden\n\nhello\n# later\nworld\n", true)
	if strip || len(lines) != 2 || lines[0] != "hello" || lines[1] != "world" {
		t.Fatalf("lines=%q strip=%v", lines, strip)
	}
	lines, strip = nextAnnounceLines("\uFEFFagain\n", strip)
	if strip || len(lines) != 1 || lines[0] != "\uFEFFagain" {
		t.Fatalf("BOM flag must stay off, lines=%q strip=%v", lines, strip)
	}
	lines, strip = nextAnnounceLines("\uFEFFplain\n", true)
	if strip || len(lines) != 1 || lines[0] != "plain" {
		t.Fatalf("fresh flag should strip, lines=%q strip=%v", lines, strip)
	}
}

func TestAnnounceCycleRotatesAndReloadsWhenFileChanges(t *testing.T) {
	ws := world.NewState()
	path := filepath.Join(t.TempDir(), "announceCycle.txt")
	writeAnnounceFile(t, path, "alpha\nbeta\n")
	old := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	s := newAnnounceCycleForTest(t, ws, path, true)
	a := addAnnouncePlayer(t, ws, 1, "a", 0)
	b := addAnnouncePlayer(t, ws, 2, "b", 1)
	ws.AddPlayer(&world.PlayerInfo{SessionID: 3, CharID: 3, Name: "silent", X: 2})

	s.Update(announceCycleInitialDelay - time.Second)
	if got := announceTexts(a); len(got) != 0 {
		t.Fatalf("before the initial delay: %q", got)
	}
	s.Update(time.Second)
	wantDate := "(" + s.lastMod.Format("2006.01.02") + ")"
	assertAnnounce(t, a, wantDate, "alpha")
	assertAnnounce(t, b, wantDate, "alpha")

	writeAnnounceFile(t, path, "changed\n")
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	s.Update(s.interval)
	assertAnnounce(t, a, wantDate, "beta")

	newer := old.Add(2 * time.Second)
	if err := os.Chtimes(path, newer, newer); err != nil {
		t.Fatal(err)
	}
	s.Update(s.interval)
	assertAnnounce(t, a, "("+s.lastMod.Format("2006.01.02")+")", "changed")
}

func TestAnnounceCycleHidesDateAndSkipsEmptyFile(t *testing.T) {
	ws := world.NewState()
	dir := t.TempDir()
	path := filepath.Join(dir, "announceCycle.txt")
	writeAnnounceFile(t, path, "# only\n\n")
	s := newAnnounceCycleForTest(t, ws, path, false)
	p := addAnnouncePlayer(t, ws, 1, "a", 0)
	s.Update(announceCycleInitialDelay)
	if got := announceTexts(p); len(got) != 0 {
		t.Fatalf("comments only should send nothing when the date is hidden, got %q", got)
	}

	disabled := NewAnnounceCycleSystem(ws, &handler.Deps{Config: &config.Config{}})
	disabled.path = filepath.Join(dir, "missing.txt")
	disabled.Update(time.Hour)
	if _, err := os.Stat(disabled.path); !os.IsNotExist(err) {
		t.Fatal("a zero interval must not create the announcement file")
	}
}

func TestAnnounceCycleNilConfigUsesJavaDefaults(t *testing.T) {
	s := NewAnnounceCycleSystem(nil, nil)
	if s.interval != 10*time.Minute || !s.showTime || s.initial != announceCycleInitialDelay || s.path != announceCycleFile {
		t.Fatalf("defaults: interval=%s show=%v initial=%s path=%s", s.interval, s.showTime, s.initial, s.path)
	}
}

func newAnnounceCycleForTest(t *testing.T, ws *world.State, path string, showTime bool) *AnnounceCycleSystem {
	t.Helper()
	s := NewAnnounceCycleSystem(ws, &handler.Deps{Config: &config.Config{Gameplay: config.GameplayConfig{
		AnnouncementsCycleMinutes: 10,
		AnnounceTimeDisplay:       showTime,
	}}})
	s.path = path
	return s
}

func writeAnnounceFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func addAnnouncePlayer(t *testing.T, ws *world.State, id uint64, name string, x int32) *world.PlayerInfo {
	t.Helper()
	p := &world.PlayerInfo{
		SessionID: id,
		CharID:    int32(id),
		Name:      name,
		Session:   newAnnounceSession(t, id),
		X:         x,
		HP:        10,
		MaxHP:     10,
	}
	ws.AddPlayer(p)
	return p
}

func newAnnounceSession(t *testing.T, id uint64) *l1net.Session {
	t.Helper()
	client, server := net.Pipe()
	t.Cleanup(func() { _ = client.Close() })
	sess := l1net.NewSession(server, id, 8, 8, 0, zap.NewNop())
	t.Cleanup(sess.Close)
	return sess
}

func announceTexts(p *world.PlayerInfo) []string {
	p.Session.FlushOutput()
	var out []string
	for {
		select {
		case pkt := <-p.Session.OutQueue:
			if len(pkt) < 3 || pkt[0] != packet.S_OPCODE_MESSAGE || pkt[1] != 9 {
				continue
			}
			end := 2
			for end < len(pkt) && pkt[end] != 0 {
				end++
			}
			out = append(out, string(pkt[2:end]))
		default:
			return out
		}
	}
}

func assertAnnounce(t *testing.T, p *world.PlayerInfo, want ...string) {
	t.Helper()
	got := announceTexts(p)
	if len(got) != len(want) {
		t.Fatalf("messages=%q want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("messages=%q want %q", got, want)
		}
	}
}
