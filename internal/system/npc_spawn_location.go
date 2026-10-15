package system

import (
	"math/rand"
	"sort"

	"github.com/l1jgo/server/internal/world"
)

type npcSpawnMap interface {
	IsInMap(mapID int16, x, y int32) bool
	IsPassablePoint(mapID int16, x, y int32) bool
}

// NpcSpawnRule 保存 Java spawnlist 對生成點有影響的欄位。
type NpcSpawnRule struct {
	MapID         int16
	X             int32
	Y             int32
	Count         int
	RandomX       int32
	RandomY       int32
	LocX1         int32
	LocY1         int32
	LocX2         int32
	LocY2         int32
	AvoidPC       bool
	RespawnScreen bool
	// NearSpawn 對應 spawnlist.near_spawn（Java SpawnTable → setSpawnType(SPAWN_TYPE_PC_AROUND)）。
	// 只影響再生（FindNpcRespawnPoint）；初次配置 Java 以 _initSpawn 無條件走一般生成。
	NearSpawn bool
}

// javaPCAroundDistance 對應 Java L1Spawn.PC_AROUND_DISTANCE = 30。
const javaPCAroundDistance int32 = 30

// javaNearSpawnTryLimit 對應 Java L1Spawn.doSpawn 的 while (tryCount <= 50)。
const javaNearSpawnTryLimit = 51

// FindNpcRespawnPoint 再生用生成點。near_spawn 時對齊 Java L1Spawn.doSpawn（SPAWN_TYPE_PC_AROUND，
// 非 _initSpawn）：
//  1. 收集同地圖玩家（Java getAllPlayers 只比 mapId，不排除死亡／隱身；Go 另以 ShowID 隔離副本）。
//     沒有玩家 → 「フロアにPCがいなければ通常の出現方法」，走 FindNpcSpawnPoint。
//  2. 隨機挑一名玩家，以 L1Location.randomLocation(PC_AROUND_DISTANCE=30, false) 在其周邊取點。
//  3. 候選點需在地圖內且可通行（Java isInMap && isPassable），Go 另要求格子未被佔用；不合格則重挑玩家，
//     最多 51 次（tryCount <= 50）。
//  4. 合格後若 avoid_pc（Java L1MonsterInstance && !isRespawnScreen）且畫面內有玩家，Java 排程 3 秒後
//     重試並 return；Go 回傳 (x, y, false) 表示「本次不生成，稍後重試」，呼叫端據此延後。
//
// Java 在 51 次都不合格時直接用最後一個候選點生成（可能在牆內）；Go 改走 FindNpcSpawnPoint，屬保留差異。
// 非 near_spawn 的規則直接等同 FindNpcSpawnPoint。
func FindNpcRespawnPoint(rule NpcSpawnRule, ws *world.State, maps npcSpawnMap, excludeID int32, showID int32, rng *rand.Rand) (int32, int32, bool) {
	if !rule.NearSpawn || ws == nil {
		return FindNpcSpawnPoint(rule, ws, maps, excludeID, rng)
	}
	players := playersOnMapInShow(ws, rule.MapID, showID)
	if len(players) == 0 {
		return findNearSpawnFallbackPoint(rule, ws, maps, excludeID, showID, rng)
	}
	for try := 0; try < javaNearSpawnTryLimit; try++ {
		pc := players[randIntn(rng, len(players))]
		x, y := randomLocationLikeJava(pc.X, pc.Y, rule.MapID, javaPCAroundDistance, maps, rng)
		if maps != nil && (!maps.IsInMap(rule.MapID, x, y) || !maps.IsPassablePoint(rule.MapID, x, y)) {
			continue
		}
		if ws.IsOccupied(x, y, rule.MapID, excludeID) {
			continue
		}
		if rule.AvoidPC && len(ws.GetNearbyPlayersInShow(x, y, rule.MapID, 0, showID)) > 0 {
			// Java: 画面内にPCが居て出現できない場合は、3秒後にスケジューリングしてやり直し
			return x, y, false
		}
		return x, y, true
	}
	return findNearSpawnFallbackPoint(rule, ws, maps, excludeID, showID, rng)
}

// findNearSpawnFallbackPoint 是 near_spawn 的一般生成路徑（同地圖無玩家，或 51 次近身候選皆不合格）。
// 與 FindNpcSpawnPoint 走相同的候選順序（隨機 50 次 → 區域掃描 → 環狀擴散 → 基準點），
// 但判定一律嚴格：maps 存在時必須在地圖內且可通行、格子未佔用、avoid_pc 只看同 ShowID 的玩家；
// 沒有合格點時回傳 (rule.X, rule.Y, false) 交由呼叫端稍後重試，不會像 FindNpcSpawnPoint 的
// isUsableNpcFallbackPoint 那樣忽略 maps 退回牆內座標，也不會被其他副本實例的玩家擋住。
func findNearSpawnFallbackPoint(rule NpcSpawnRule, ws *world.State, maps npcSpawnMap, excludeID int32, showID int32, rng *rand.Rand) (int32, int32, bool) {
	valid := func(x, y int32) bool {
		return isValidNpcSpawnPointInShow(rule.MapID, x, y, ws, maps, excludeID, rule.AvoidPC, showID)
	}
	for i := 0; i < 50; i++ {
		x, y := randomSpawnCandidate(rule, rng)
		if valid(x, y) {
			return x, y, true
		}
	}
	if isAreaSpawnRule(rule) {
		for x := rule.LocX1; x < rule.LocX2; x++ {
			for y := rule.LocY1; y < rule.LocY2; y++ {
				if valid(x, y) {
					return x, y, true
				}
			}
		}
	}
	maxRadius := spawnSearchRadius(rule)
	for radius := int32(1); radius <= maxRadius; radius++ {
		for _, pt := range ringCandidates(rule.X, rule.Y, radius) {
			if valid(pt[0], pt[1]) {
				return pt[0], pt[1], true
			}
		}
	}
	if valid(rule.X, rule.Y) {
		return rule.X, rule.Y, true
	}
	return rule.X, rule.Y, false
}

// isValidNpcSpawnPointInShow 同 isValidNpcSpawnPoint，但 avoid_pc 只計入相同 ShowID 的玩家（副本隔離）。
func isValidNpcSpawnPointInShow(mapID int16, x, y int32, ws *world.State, maps npcSpawnMap, excludeID int32, avoidPC bool, showID int32) bool {
	if maps != nil {
		if !maps.IsInMap(mapID, x, y) || !maps.IsPassablePoint(mapID, x, y) {
			return false
		}
	}
	if ws != nil {
		if ws.IsOccupied(x, y, mapID, excludeID) {
			return false
		}
		if avoidPC && len(ws.GetNearbyPlayersInShow(x, y, mapID, 0, showID)) > 0 {
			return false
		}
	}
	return true
}

// playersOnMapInShow 對應 Java 的 getAllPlayers() 依 mapId 篩選，另加 Go ShowID 隔離。
func playersOnMapInShow(ws *world.State, mapID int16, showID int32) []*world.PlayerInfo {
	var players []*world.PlayerInfo
	ws.AllPlayers(func(p *world.PlayerInfo) {
		if p.MapID == mapID && p.ShowID == showID {
			players = append(players, p)
		}
	})
	sort.Slice(players, func(i, j int) bool { return players[i].SessionID < players[j].SessionID })
	return players
}

// randomLocationLikeJava 對應 L1Location.randomLocation(base, min=0, max, false)：
// 在 [x-max, x+max]×[y-max, y+max]（Java 另裁到地圖邊界；Go 以 IsInMap 判斷）內均勻取點，
// 取到地圖內可通行的點即回傳；min=0 時試行上限為 40 * amax / (amax - 0) = 40，用完回傳基準點本身。
func randomLocationLikeJava(baseX, baseY int32, mapID int16, maxDist int32, maps npcSpawnMap, rng *rand.Rand) (int32, int32) {
	if maxDist <= 0 {
		return baseX, baseY
	}
	span := int(maxDist*2 + 1)
	for trial := 0; trial < 40; trial++ {
		x := baseX - maxDist + int32(randIntn(rng, span))
		y := baseY - maxDist + int32(randIntn(rng, span))
		if maps == nil || (maps.IsInMap(mapID, x, y) && maps.IsPassablePoint(mapID, x, y)) {
			return x, y
		}
	}
	return baseX, baseY
}

// FindNpcSpawnPoint 依 yiwei L1Spawn 的順序抽候選點，並額外保證不進牆、不重疊。
func FindNpcSpawnPoint(rule NpcSpawnRule, ws *world.State, maps npcSpawnMap, excludeID int32, rng *rand.Rand) (int32, int32, bool) {
	var fallbackX, fallbackY int32
	hasFallback := false
	avoidPC := rule.AvoidPC
	for i := 0; i < 50; i++ {
		x, y := randomSpawnCandidate(rule, rng)
		if isValidNpcSpawnPoint(rule.MapID, x, y, ws, maps, excludeID, avoidPC) {
			return x, y, true
		}
		if !hasFallback && isUsableNpcFallbackPoint(rule.MapID, x, y, ws, excludeID, avoidPC) {
			fallbackX, fallbackY, hasFallback = x, y, true
		}
	}

	if isAreaSpawnRule(rule) {
		for x := rule.LocX1; x < rule.LocX2; x++ {
			for y := rule.LocY1; y < rule.LocY2; y++ {
				if isValidNpcSpawnPoint(rule.MapID, x, y, ws, maps, excludeID, avoidPC) {
					return x, y, true
				}
				if !hasFallback && isUsableNpcFallbackPoint(rule.MapID, x, y, ws, excludeID, avoidPC) {
					fallbackX, fallbackY, hasFallback = x, y, true
				}
			}
		}
	}

	maxRadius := spawnSearchRadius(rule)
	for radius := int32(1); radius <= maxRadius; radius++ {
		for _, pt := range ringCandidates(rule.X, rule.Y, radius) {
			if isValidNpcSpawnPoint(rule.MapID, pt[0], pt[1], ws, maps, excludeID, avoidPC) {
				return pt[0], pt[1], true
			}
			if !hasFallback && isUsableNpcFallbackPoint(rule.MapID, pt[0], pt[1], ws, excludeID, avoidPC) {
				fallbackX, fallbackY, hasFallback = pt[0], pt[1], true
			}
		}
	}

	if isValidNpcSpawnPoint(rule.MapID, rule.X, rule.Y, ws, maps, excludeID, avoidPC) {
		return rule.X, rule.Y, true
	}
	if isUsableNpcFallbackPoint(rule.MapID, rule.X, rule.Y, ws, excludeID, avoidPC) {
		return rule.X, rule.Y, true
	}
	if hasFallback {
		return fallbackX, fallbackY, true
	}
	return rule.X, rule.Y, false
}

// NpcSpawnRuleFromNpc 以 NPC 保存的原始 spawnlist 規則建立重生選點規則。
func NpcSpawnRuleFromNpc(npc *world.NpcInfo) NpcSpawnRule {
	if npc == nil {
		return NpcSpawnRule{}
	}
	x, y := npc.SpawnBaseX, npc.SpawnBaseY
	if x == 0 && y == 0 {
		x, y = npc.SpawnX, npc.SpawnY
	}
	return NpcSpawnRule{
		MapID:         npc.SpawnMapID,
		X:             x,
		Y:             y,
		Count:         npc.SpawnCount,
		RandomX:       npc.SpawnRandomX,
		RandomY:       npc.SpawnRandomY,
		LocX1:         npc.SpawnLocX1,
		LocY1:         npc.SpawnLocY1,
		LocX2:         npc.SpawnLocX2,
		LocY2:         npc.SpawnLocY2,
		AvoidPC:       npc.SpawnAvoidPC,
		RespawnScreen: npc.SpawnScreen,
		NearSpawn:     npc.SpawnNear,
	}
}

// ApplyNpcSpawnRule 保存原始 spawn 規則，讓後續重生能重新抽點。
func ApplyNpcSpawnRule(npc *world.NpcInfo, rule NpcSpawnRule) {
	if npc == nil {
		return
	}
	npc.SpawnBaseX = rule.X
	npc.SpawnBaseY = rule.Y
	npc.SpawnMapID = rule.MapID
	npc.SpawnCount = rule.Count
	npc.SpawnRandomX = rule.RandomX
	npc.SpawnRandomY = rule.RandomY
	npc.SpawnLocX1 = rule.LocX1
	npc.SpawnLocY1 = rule.LocY1
	npc.SpawnLocX2 = rule.LocX2
	npc.SpawnLocY2 = rule.LocY2
	npc.SpawnAvoidPC = rule.AvoidPC
	npc.SpawnScreen = rule.RespawnScreen
	npc.SpawnNear = rule.NearSpawn
}

func randomSpawnCandidate(rule NpcSpawnRule, rng *rand.Rand) (int32, int32) {
	if isAreaSpawnRule(rule) {
		return randomInHalfOpenRange(rule.LocX1, rule.LocX2, rng),
			randomInHalfOpenRange(rule.LocY1, rule.LocY2, rng)
	}

	x, y := rule.X, rule.Y
	if rule.RandomX > 0 || rule.RandomY > 0 {
		x += randomJavaDelta(rule.RandomX, rng)
		y += randomJavaDelta(rule.RandomY, rng)
		return x, y
	}

	if rule.Count > 1 {
		radius := int32(rule.Count * 6)
		if radius > 30 {
			radius = 30
		}
		x = randomInHalfOpenRange(rule.X-radius, rule.X+radius, rng)
		y = randomInHalfOpenRange(rule.Y-radius, rule.Y+radius, rng)
	}
	return x, y
}

func isAreaSpawnRule(rule NpcSpawnRule) bool {
	return rule.LocX1 != 0 && rule.LocY1 != 0 && rule.LocX2 != 0 && rule.LocY2 != 0 &&
		rule.LocX2 > rule.LocX1 && rule.LocY2 > rule.LocY1
}

func randomInHalfOpenRange(min, max int32, rng *rand.Rand) int32 {
	if max <= min {
		return min
	}
	return min + int32(randIntn(rng, int(max-min)))
}

func randomJavaDelta(limit int32, rng *rand.Rand) int32 {
	if limit <= 0 {
		return 0
	}
	return int32(randIntn(rng, int(limit))) - int32(randIntn(rng, int(limit)))
}

func randIntn(rng *rand.Rand, n int) int {
	if n <= 0 {
		return 0
	}
	if rng != nil {
		return rng.Intn(n)
	}
	return rand.Intn(n)
}

func isValidNpcSpawnPoint(mapID int16, x, y int32, ws *world.State, maps npcSpawnMap, excludeID int32, avoidPC bool) bool {
	if maps != nil {
		if !maps.IsInMap(mapID, x, y) || !maps.IsPassablePoint(mapID, x, y) {
			return false
		}
	}
	if ws != nil {
		if ws.IsOccupied(x, y, mapID, excludeID) {
			return false
		}
		if avoidPC && len(ws.GetNearbyPlayersAt(x, y, mapID)) > 0 {
			return false
		}
	}
	return true
}

func isUsableNpcFallbackPoint(mapID int16, x, y int32, ws *world.State, excludeID int32, avoidPC bool) bool {
	if x == 0 && y == 0 {
		return false
	}
	if ws == nil {
		return true
	}
	if ws.IsOccupied(x, y, mapID, excludeID) {
		return false
	}
	if avoidPC && len(ws.GetNearbyPlayersAt(x, y, mapID)) > 0 {
		return false
	}
	return true
}

func spawnSearchRadius(rule NpcSpawnRule) int32 {
	radius := max32(rule.RandomX, rule.RandomY)
	if isAreaSpawnRule(rule) {
		radius = max32(abs32(rule.LocX2-rule.LocX1), abs32(rule.LocY2-rule.LocY1))
	} else if rule.Count > 1 {
		radius = int32(rule.Count * 6)
		if radius > 30 {
			radius = 30
		}
	}
	if radius < 3 {
		return 3
	}
	if radius > 50 {
		return 50
	}
	return radius
}

func ringCandidates(cx, cy, radius int32) [][2]int32 {
	result := make([][2]int32, 0, radius*8)
	result = append(result,
		[2]int32{cx + radius, cy},
		[2]int32{cx - radius, cy},
		[2]int32{cx, cy + radius},
		[2]int32{cx, cy - radius},
	)
	for dx := -radius; dx <= radius; dx++ {
		for dy := -radius; dy <= radius; dy++ {
			if abs32(dx) != radius && abs32(dy) != radius {
				continue
			}
			if (dx == radius && dy == 0) || (dx == -radius && dy == 0) ||
				(dx == 0 && dy == radius) || (dx == 0 && dy == -radius) {
				continue
			}
			result = append(result, [2]int32{cx + dx, cy + dy})
		}
	}
	return result
}

func max32(a, b int32) int32 {
	if a > b {
		return a
	}
	return b
}

func abs32(v int32) int32 {
	if v < 0 {
		return -v
	}
	return v
}
