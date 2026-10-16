package main

import (
	"errors"
	"testing"
	"time"

	"github.com/l1jgo/server/internal/net/packet"
)

func TestWorldPveBlockedTargetsRecoverWithoutClaimingProgress(t *testing.T) {
	terrain := writeTerrainRoot(t, map[[2]int32]bool{{32026, 32019}: true, {32026, 32020}: true, {32026, 32021}: true})
	run, c, obs, st := pveTestRun(t, terrain)
	defer close(c.packets)
	defer close(obs.packets)
	c.setPosition(32025, 32020, 2)
	obs.setPosition(32025, 32019, 2)
	putMob(c, 555, 32027, 32020)
	now := time.Now()
	ctx := contextWithTimeout(t)
	for _, elapsed := range []time.Duration{0, 15 * time.Second, 31 * time.Second} {
		// Finding the same blocked target clears idleSince; choosing/avoiding a target is not a completed operation.
		delete(st.avoidTargets, 555)
		st.lastMove = time.Now().Add(-time.Hour)
		op, executed, err := run.pveStep(ctx, c, st)
		if op != "move" || executed || !errors.Is(err, errNoAction) {
			t.Fatalf("blocked chase must remain idle: %s %v %v", op, executed, err)
		}
		run.observePveProgress(c, st, executed, err, now.Add(elapsed))
		run.recordSlot(c, op, now, now, executed, err)
	}
	if !st.needsHomeRecovery || c.sentTotal.Load() != 0 {
		t.Fatalf("30s without progress must queue recovery, not send/fake success: recovery=%v sent=%d", st.needsHomeRecovery, c.sentTotal.Load())
	}
	stats := run.stats(roleWorldPvE)
	if stats.Idle != 3 || stats.Completed != 0 || stats.Attempted != 0 {
		t.Fatalf("recovery request must not change original accounting: %+v", stats)
	}
	run.m.Items.TeleportScroll = 40100
	c.actor.BookmarkHome = 2
	c.mu.Lock()
	c.inv[21] = &invStack{ObjectID: 21, ItemID: 40100, Name: "傳送卷軸", Count: 10}
	c.mu.Unlock()
	done := startOpAfterSend(t, c, func() error { _, _, err := run.lifecycleStep(ctx, c, st); return err })
	c.packets <- buildRaw(opWorldMapID, func(w *packet.Writer) { w.WriteH(4) })
	c.packets <- selfPutObjectPacket(c.actor.X, c.actor.Y)
	if err := awaitOp(t, done); err != nil {
		t.Fatal(err)
	}
	x, y, _ := c.position()
	if st.needsHomeRecovery || x != c.actor.X || y != c.actor.Y || c.sentTotal.Load() != 1 {
		t.Fatalf("existing teleport must confirm home: recovery=%v pos=%d,%d sent=%d", st.needsHomeRecovery, x, y, c.sentTotal.Load())
	}
}

func TestWorldPveProgressResetsOnlyOnSuccessAndRateLimitsRecovery(t *testing.T) {
	run, c, obs, st := pveTestRun(t, "")
	defer close(c.packets)
	defer close(obs.packets)
	c.setPosition(c.actor.X+5, c.actor.Y, 2)
	now := time.Now()
	run.observePveProgress(c, st, false, nil, now)
	run.observePveProgress(c, st, true, nil, now.Add(25*time.Second))
	run.observePveProgress(c, st, false, errNoAction, now.Add(40*time.Second))
	if st.needsHomeRecovery {
		t.Fatal("a completed operation restarts the progress window")
	}
	// Real failure and neutral outcomes remain failures/neutral and do not count as progress.
	run.observePveProgress(c, st, true, errTimeout, now.Add(45*time.Second))
	run.observePveProgress(c, st, true, errTargetLost, now.Add(56*time.Second))
	if !st.needsHomeRecovery {
		t.Fatal("failed/neutral operations cannot keep a stalled actor away forever")
	}
	st.homeFailed = true
	run.observePveProgress(c, st, false, errNoAction, now.Add(66*time.Second))
	if !st.homeFailed {
		t.Fatal("failed recovery must not retry before 30s")
	}
	run.observePveProgress(c, st, false, errNoAction, now.Add(87*time.Second))
	if st.homeFailed || !st.needsHomeRecovery {
		t.Fatal("failed recovery should rearm after 30s without a lifetime cap")
	}
	if c.sentTotal.Load() != 0 {
		t.Fatal("watchdog only queues the existing lifecycle")
	}
}

func TestWorldPveProgressDoesNotRecallHomeDeadOrOtherRoles(t *testing.T) {
	for _, mode := range []string{"home", "dead", "other_role"} {
		t.Run(mode, func(t *testing.T) {
			run, c, obs, st := pveTestRun(t, "")
			defer close(c.packets)
			defer close(obs.packets)
			if mode != "home" {
				c.setPosition(c.actor.X+5, c.actor.Y, 2)
			}
			if mode == "dead" {
				c.stateMu.Lock()
				c.dead = true
				c.stateMu.Unlock()
			}
			if mode == "other_role" {
				c.actor.Role = roleWorldNpc
			}
			now := time.Now()
			run.observePveProgress(c, st, false, nil, now)
			run.observePveProgress(c, st, false, nil, now.Add(time.Minute))
			if st.needsHomeRecovery || c.sentTotal.Load() != 0 {
				t.Fatal("should not recall home, dead or non-PvE actors")
			}
		})
	}
}
