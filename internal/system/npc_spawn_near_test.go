package system

import (
	"math/rand"
	"testing"

	"github.com/l1jgo/server/internal/world"
)

// openSpawnMap 全圖可通行（fakeSpawnMap.IsInMap 固定 90..130）。
func openSpawnMap() fakeSpawnMap {
	m := fakeSpawnMap{passable: map[[2]int32]bool{}}
	for x := int32(90); x <= 130; x++ {
		for y := int32(90); y <= 130; y++ {
			m.passable[[2]int32{x, y}] = true
		}
	}
	return m
}

func chebyshev(ax, ay, bx, by int32) int32 {
	return max32(abs32(ax-bx), abs32(ay-by))
}

var nearSpawnAreaRule = NpcSpawnRule{
	MapID: 1, X: 112, Y: 112,
	LocX1: 110, LocY1: 110, LocX2: 115, LocY2: 115,
	NearSpawn: true,
}

// Java L1Spawn.doSpawn SPAWN_TYPE_PC_AROUND：隨機挑同地圖玩家，
// 以 L1Location.randomLocation(PC_AROUND_DISTANCE=30) 在其周邊取可通行點。
func TestFindNpcRespawnPointNearSpawnPicksAroundSameMapPlayer(t *testing.T) {
	ws := world.NewState()
	ws.AddPlayer(&world.PlayerInfo{SessionID: 1, CharID: 1001, Name: "far", X: 100, Y: 100, MapID: 2})
	ws.AddPlayer(&world.PlayerInfo{SessionID: 2, CharID: 1002, Name: "near", X: 95, Y: 95, MapID: 1})
	maps := openSpawnMap()
	rng := rand.New(rand.NewSource(7))

	for i := 0; i < 50; i++ {
		x, y, ok := FindNpcRespawnPoint(nearSpawnAreaRule, ws, maps, 0, 0, rng)
		if !ok {
			t.Fatalf("第 %d 次：有同地圖玩家且無 avoid_pc 時應找到生成點", i)
		}
		if chebyshev(x, y, 95, 95) > javaPCAroundDistance {
			t.Fatalf("生成點應在玩家 30 格內（Java PC_AROUND_DISTANCE），got (%d,%d)", x, y)
		}
		if !maps.IsInMap(1, x, y) || !maps.IsPassablePoint(1, x, y) {
			t.Fatalf("生成點需在地圖內且可通行，got (%d,%d)", x, y)
		}
		if x >= 110 && x < 115 && y >= 110 && y < 115 && chebyshev(x, y, 95, 95) > 20 {
			continue // 區域內也可能被隨機命中，不視為錯誤
		}
	}
	// 不可全部落在原區域：near_spawn 時 Java 不走 isAreaSpawn 分支
	inArea := 0
	for i := 0; i < 50; i++ {
		x, y, _ := FindNpcRespawnPoint(nearSpawnAreaRule, ws, maps, 0, 0, rng)
		if x >= 110 && x < 115 && y >= 110 && y < 115 {
			inArea++
		}
	}
	if inArea == 50 {
		t.Fatal("near_spawn 再生不應仍以 locx1~locx2 區域取點")
	}
}

// Java：「フロアにPCがいなければ通常の出現方法」→ 走一般生成（區域範圍）。
func TestFindNpcRespawnPointNearSpawnFallsBackToAreaWithoutPlayers(t *testing.T) {
	ws := world.NewState()
	ws.AddPlayer(&world.PlayerInfo{SessionID: 1, CharID: 1001, Name: "other-map", X: 100, Y: 100, MapID: 2})
	maps := openSpawnMap()
	rng := rand.New(rand.NewSource(3))

	for i := 0; i < 20; i++ {
		x, y, ok := FindNpcRespawnPoint(nearSpawnAreaRule, ws, maps, 0, 0, rng)
		if !ok || x < 110 || x >= 115 || y < 110 || y >= 115 {
			t.Fatalf("同地圖無玩家時應走一般區域生成，got (%d,%d) ok=%v", x, y, ok)
		}
	}
}

// Go ShowID 隔離：其他副本實例的玩家不算同地圖玩家；相同 ShowID 才會被挑中。
func TestFindNpcRespawnPointNearSpawnRespectsShowID(t *testing.T) {
	ws := world.NewState()
	ws.AddPlayer(&world.PlayerInfo{SessionID: 1, CharID: 1001, Name: "instance", X: 95, Y: 95, MapID: 1, ShowID: 7})
	maps := openSpawnMap()
	rng := rand.New(rand.NewSource(5))

	for i := 0; i < 20; i++ {
		x, y, ok := FindNpcRespawnPoint(nearSpawnAreaRule, ws, maps, 0, 0, rng)
		if !ok || x < 110 || x >= 115 || y < 110 || y >= 115 {
			t.Fatalf("主世界再生不應靠近副本玩家，got (%d,%d) ok=%v", x, y, ok)
		}
	}
	for i := 0; i < 20; i++ {
		x, y, ok := FindNpcRespawnPoint(nearSpawnAreaRule, ws, maps, 0, 7, rng)
		if !ok || chebyshev(x, y, 95, 95) > javaPCAroundDistance {
			t.Fatalf("同 ShowID 再生應靠近副本玩家，got (%d,%d) ok=%v", x, y, ok)
		}
	}
}

// Java：候選點合格但 L1MonsterInstance && !isRespawnScreen 且畫面內有玩家 → 排程 3 秒後重試並 return。
// Go 以 ok=false 表示「本次不生成、稍後重試」。
func TestFindNpcRespawnPointNearSpawnAvoidPCDefersWhenPlayerVisible(t *testing.T) {
	ws := world.NewState()
	ws.AddPlayer(&world.PlayerInfo{SessionID: 1, CharID: 1001, Name: "pc", X: 110, Y: 110, MapID: 1})
	maps := openSpawnMap() // 90..130 全在 (110,110) 的 20 格畫面內
	rule := nearSpawnAreaRule
	rule.AvoidPC = true
	rng := rand.New(rand.NewSource(11))

	for i := 0; i < 20; i++ {
		x, y, ok := FindNpcRespawnPoint(rule, ws, maps, 0, 0, rng)
		if ok {
			t.Fatalf("畫面內有玩家時 avoid_pc 應延後生成，got (%d,%d)", x, y)
		}
		if chebyshev(x, y, 110, 110) > javaPCAroundDistance || !maps.IsPassablePoint(1, x, y) {
			t.Fatalf("延後時仍應回傳合格候選點，got (%d,%d)", x, y)
		}
	}
}

// 候選點不可通行或被佔用時重挑玩家（Java tryCount++）；可通行點在玩家 30 格內但在畫面外時可生成。
func TestFindNpcRespawnPointNearSpawnSkipsBlockedAndOccupiedTiles(t *testing.T) {
	ws := world.NewState()
	ws.AddPlayer(&world.PlayerInfo{SessionID: 1, CharID: 1001, Name: "pc", X: 100, Y: 100, MapID: 1})
	ws.AddNpc(&world.NpcInfo{ID: 9001, NpcID: 45001, X: 125, Y: 125, MapID: 1})
	// 只有 (125,125)（被 NPC 佔用）與 (126,126)（畫面外、可通行）
	maps := fakeSpawnMap{passable: map[[2]int32]bool{{125, 125}: true, {126, 126}: true}}
	rule := nearSpawnAreaRule
	rule.AvoidPC = true
	rng := rand.New(rand.NewSource(1))

	for i := 0; i < 10; i++ {
		x, y, ok := FindNpcRespawnPoint(rule, ws, maps, 0, 0, rng)
		if !ok {
			// 40 次 randomLocation 都沒命中兩格時 Java 回傳玩家本身座標，之後 51 次皆不合格 → Go 走一般生成
			if x != rule.X || y != rule.Y {
				t.Fatalf("近身候選全數不合格時應回到一般生成結果，got (%d,%d)", x, y)
			}
			continue
		}
		if x != 126 || y != 126 {
			t.Fatalf("應避開被佔用的 (125,125) 與畫面內玩家，選 (126,126)，got (%d,%d)", x, y)
		}
	}
}

// 非 near_spawn 的規則與 FindNpcSpawnPoint 完全相同。
func TestFindNpcRespawnPointWithoutNearSpawnMatchesFindNpcSpawnPoint(t *testing.T) {
	ws := world.NewState()
	ws.AddPlayer(&world.PlayerInfo{SessionID: 1, CharID: 1001, Name: "pc", X: 95, Y: 95, MapID: 1})
	maps := openSpawnMap()
	rule := nearSpawnAreaRule
	rule.NearSpawn = false

	ax, ay, aok := FindNpcSpawnPoint(rule, ws, maps, 0, rand.New(rand.NewSource(9)))
	bx, by, bok := FindNpcRespawnPoint(rule, ws, maps, 0, 0, rand.New(rand.NewSource(9)))
	if ax != bx || ay != by || aok != bok {
		t.Fatalf("非 near_spawn 應與一般生成一致：(%d,%d,%v) vs (%d,%d,%v)", ax, ay, aok, bx, by, bok)
	}
}

func TestNpcSpawnRuleRoundTripsNearSpawn(t *testing.T) {
	npc := &world.NpcInfo{ID: 1}
	ApplyNpcSpawnRule(npc, NpcSpawnRule{MapID: 4, X: 1, Y: 2, NearSpawn: true})
	if !npc.SpawnNear {
		t.Fatal("ApplyNpcSpawnRule 應保存 NearSpawn")
	}
	if !NpcSpawnRuleFromNpc(npc).NearSpawn {
		t.Fatal("NpcSpawnRuleFromNpc 應還原 NearSpawn")
	}
}

// L1Location.randomLocation(min=0,max)：40 次內取到地圖內可通行點即回傳；否則回傳基準點本身。
func TestRandomLocationLikeJavaReturnsBaseWhenNothingPassable(t *testing.T) {
	maps := fakeSpawnMap{passable: map[[2]int32]bool{}}
	x, y := randomLocationLikeJava(100, 100, 1, javaPCAroundDistance, maps, rand.New(rand.NewSource(2)))
	if x != 100 || y != 100 {
		t.Fatalf("無可通行點時應回傳基準點，got (%d,%d)", x, y)
	}
	maps = openSpawnMap()
	for i := 0; i < 200; i++ {
		x, y = randomLocationLikeJava(100, 100, 1, javaPCAroundDistance, maps, rand.New(rand.NewSource(int64(i))))
		if chebyshev(x, y, 100, 100) > javaPCAroundDistance || !maps.IsPassablePoint(1, x, y) {
			t.Fatalf("應在 30 格內的可通行點，got (%d,%d)", x, y)
		}
	}
}
