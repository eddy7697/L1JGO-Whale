package main

import (
	"fmt"
	"path/filepath"

	"github.com/l1jgo/server/internal/data"
)

// worldTerrain 是由 -world-map-root 載入的伺服器地形（data/yaml/map_list.yaml ＋ map/<id>.txt），
// 供 PvE 施法前做 LOS 預檢與選擇合法步伐。這是「不送出會被規則拒絕的請求」的客戶端知識，
// 不改任何證據規則：被伺服器拒絕的請求仍如實計 rejected，預檢只決定要不要送。
// nil 表示未提供靜態地形資料；追怪半徑與回彈遮罩仍生效。
type worldTerrain struct {
	table *data.MapDataTable
}

// loadWorldTerrain 載入地形並 fail-closed：有給 root 就必須載到 manifest 用到的每張地圖
// （actor 出生圖、teleport_to 圖、NPC 圖），且每個出生點都在圖內；缺一即錯，不得靜默退回無地形模式。
func loadWorldTerrain(root string, m *worldManifest) (*worldTerrain, error) {
	if root == "" {
		return nil, nil
	}
	table, err := data.LoadMapData(filepath.Join(root, "data", "yaml", "map_list.yaml"), filepath.Join(root, "map"))
	if err != nil {
		return nil, fmt.Errorf("載入地形 %s: %w", root, err)
	}
	need := map[int16]string{}
	for i := range m.Actors {
		a := &m.Actors[i]
		need[a.MapID] = fmt.Sprintf("actor %d 出生圖", a.Index)
		if a.TeleportTo != nil {
			need[a.TeleportTo.MapID] = fmt.Sprintf("actor %d teleport_to", a.Index)
		}
	}
	for i := range m.Npcs {
		need[m.Npcs[i].MapID] = fmt.Sprintf("npc %d 所在圖", i)
	}
	for mapID, why := range need {
		if table.GetInfo(mapID) == nil {
			return nil, fmt.Errorf("地形缺少地圖 %d（%s）：map_list.yaml 無此圖或 %s 缺失", mapID, why, filepath.Join(root, "map", fmt.Sprintf("%d.txt", mapID)))
		}
	}
	for i := range m.Actors {
		a := &m.Actors[i]
		// 以 map_list 的範圍檢查，不用 IsInMap：後者對地圖 4 另有本島棕色區排除（x<32520），
		// 合成測試地圖可以有自己的範圍；LOS／通行查表只看 tile 範圍，伺服器仍裁決可用位置。
		info := table.GetInfo(a.MapID)
		if a.X < info.StartX || a.X > info.EndX || a.Y < info.StartY || a.Y > info.EndY {
			return nil, fmt.Errorf("actor %d 出生點 (%d,%d) 不在地圖 %d 的 tile 範圍 (%d..%d,%d..%d) 內", a.Index, a.X, a.Y, a.MapID, info.StartX, info.EndX, info.StartY, info.EndY)
		}
	}
	return &worldTerrain{table: table}, nil
}

// hasLOS 與伺服器 canSkillReachTarget 相同的視線判定（相鄰永遠為真）。
func (t *worldTerrain) hasLOS(mapID int16, x1, y1, x2, y2 int32) bool {
	return t.table.HasLineOfSight(mapID, x1, y1, x2, y2)
}

// canStep 與伺服器移動 handler 相同的靜態通行判定（不含其他角色佔格）。
func (t *worldTerrain) canStep(mapID int16, x, y int32, heading byte) bool {
	return t.table.IsPassable(mapID, x, y, int(heading))
}

// stepPlan 描述一次追怪步伐的選擇條件。
type stepPlan struct {
	mapID         int16
	px, py        int32 // 自身座標
	tx, ty        int32 // 目標座標
	anchorX       int32 // 錨點（確認移動廣播的 observer 目前位置）；步後與錨點距離不得超過 maxFromAnchor
	anchorY       int32
	maxFromAnchor int32 // 0 表示不限制
	avoidMask     uint8 // 本位置已回彈過的朝向（bit=heading），不盲目重送
	wantLOS       bool  // 優先選步後對目標有視線的格
	terrain       *worldTerrain
}

// pickStep 從八個朝向中選出一步：縮短與目標的距離、步後與 observer 錨點距離不超過 maxFromAnchor
// （移動證據仍必須由 observer 收到廣播）、不在回彈遮罩內；有地形時還要靜態可通行，並優先選步後有視線的格。
// 沒有合法步回 ok=false。
func pickStep(p stepPlan) (heading byte, ok bool) {
	cur := chebyshev(p.px, p.py, p.tx, p.ty)
	var bestScore int64 // 以 ok 判斷是否已有候選，不以哨兵值隱性截斷距離較遠的合法步
	// 候選順序以 headingToward 為首，其餘依序；同分時保留先出現者（南北優先的既有偏好）
	first := headingToward(p.px, p.py, p.tx, p.ty)
	order := make([]byte, 0, 8)
	order = append(order, first)
	for h := byte(0); h < 8; h++ {
		if h != first {
			order = append(order, h)
		}
	}
	for _, h := range order {
		if p.avoidMask&(1<<h) != 0 {
			continue
		}
		nx, ny := p.px+headingDeltaX[h], p.py+headingDeltaY[h]
		d := chebyshev(nx, ny, p.tx, p.ty)
		if d >= cur {
			continue
		}
		if p.maxFromAnchor > 0 && chebyshev(nx, ny, p.anchorX, p.anchorY) > p.maxFromAnchor {
			continue
		}
		los := true
		if p.terrain != nil {
			if !p.terrain.canStep(p.mapID, p.px, p.py, h) {
				continue
			}
			los = p.terrain.hasLOS(p.mapID, nx, ny, p.tx, p.ty)
		}
		// 分數：有視線（若要求）最優先，其次距離更近；同分保留先出現者
		score := -int64(d)
		if p.wantLOS && los {
			score += 1 << 20
		}
		if !ok || score > bestScore {
			bestScore, heading, ok = score, h, true
		}
	}
	return heading, ok
}
