package main

import (
	"fmt"
	"time"
)

// observePveProgress catches repeated blocked-target selection as well as no-target idle.
// Only a successful operation resets progress. Recovery uses the existing real teleport
// on the next slot and never changes the result/accounting of the stalled operation.
func (run *worldRun) observePveProgress(c *worldClient, st *actorState, executed bool, err error, now time.Time) {
	if c.actor.Role != roleWorldPvE {
		return
	}
	if st.pveNoProgressSince.IsZero() || (executed && err == nil) {
		st.pveNoProgressSince = now
		return
	}
	if now.Sub(st.pveNoProgressSince) < longIdleAfter || c.isClosed() || c.isDead() {
		return
	}
	x, y, _ := c.position()
	m := c.currentMap()
	if m == c.actor.MapID && x == c.actor.X && y == c.actor.Y {
		return
	}
	if st.needsHomeRecovery && !st.homeFailed {
		return
	}
	st.needsHomeRecovery = true
	st.homeFailed = false
	st.pveNoProgressSince = now // failed recovery may retry after a fresh 30s window
	run.noteAt(c, "pve_progress", "resync", now, fmt.Sprintf("連續 %s 沒有成功操作且已離家：自身 (%d,%d) map %d，出生點 (%d,%d) map %d；排入既有回家傳送恢復",
		longIdleAfter, x, y, m, c.actor.X, c.actor.Y, c.actor.MapID))
}
