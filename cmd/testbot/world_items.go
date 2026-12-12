package main

import (
	"fmt"
	"sort"

	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/world"
)

// worldItemIndex 以封包可見欄位（名稱、inv_gfx、itemdesc_id、bless）辨識物品 ID。
// 伺服器封包不含 itemID；同名物品（例如 20034 歐西斯頭盔 bless=1 與 220034 bless=2）
// 可用 bless 區分。Login38 會把未鑑定物品的 bless 隱藏為 3，這時無法唯一辨識，
// 必須在 holdings 以 object_id 列出候選 ID 交由 DB 核對，不能擅自合併。
type worldItemIndex struct {
	byKey map[itemKey][]itemCandidate
}

// itemKey 只用名稱＋inv_gfx；itemdesc_id 另以各封包設定可能的值比對。
type itemKey struct {
	Name string
	Gfx  uint16
}

type itemCandidate struct {
	ID    int32
	Bless byte
	// Desc 包含一般說明、特殊材料代碼或缺少說明時的地面圖號。
	Desc [2]uint16
}

// itemResolution 單一背包物件的辨識結果。
type itemResolution struct {
	ItemID     int32   // 唯一辨識結果；無法唯一時為名稱分組的最小 ID（與 names.lookup 一致）
	Candidates []int32 // 名稱／gfx／desc／bless 過濾後仍符合的候選
	Ambiguous  bool    // 候選多於一個
	Unknown    bool    // 沒有任何候選（名稱／gfx 不在物品表或 desc 不符）
}

func buildWorldItemIndex(table *data.ItemTable) *worldItemIndex {
	idx := &worldItemIndex{byKey: map[itemKey][]itemCandidate{}}
	for id := int32(1); id <= 300000; id++ {
		info := table.Get(id)
		if info == nil || info.Name == "" {
			continue
		}
		yamlDesc := uint16(info.ItemDescID)
		worldDesc := world.ItemDescID(id)
		if yamlDesc == 0 {
			yamlDesc = worldDesc
		}
		// A Godot server may use the ground graphic when neither source
		// has a description. The DB checker enforces the active profile.
		if yamlDesc == 0 && worldDesc == 0 {
			yamlDesc = uint16(info.GrdGfx)
		}
		k := itemKey{Name: info.Name, Gfx: uint16(info.InvGfx)}
		idx.byKey[k] = append(idx.byKey[k], itemCandidate{ID: id, Bless: byte(info.Bless), Desc: [2]uint16{yamlDesc, worldDesc}})
	}
	for k := range idx.byKey {
		list := idx.byKey[k]
		sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
		idx.byKey[k] = list
	}
	return idx
}

func (c itemCandidate) matchesDesc(desc uint16) bool {
	return c.Desc[0] == desc || c.Desc[1] == desc
}

// resolve 依封包欄位辨識：名稱＋gfx 取候選 → desc（兩種來源任一相符）→ bless（3 未鑑定／>=128 封印不過濾）。
// 沒有候選時標 Unknown，不得視為唯一。
func (idx *worldItemIndex) resolve(st invStack) itemResolution {
	if idx == nil {
		return itemResolution{ItemID: st.ItemID, Unknown: st.ItemID == 0}
	}
	list := idx.byKey[itemKey{Name: st.Name, Gfx: st.InvGfx}]
	if len(list) == 0 {
		return itemResolution{ItemID: st.ItemID, Unknown: true}
	}
	filtered := make([]itemCandidate, 0, len(list))
	for _, c := range list {
		if c.matchesDesc(st.DescID) {
			filtered = append(filtered, c)
		}
	}
	if len(filtered) == 0 {
		return itemResolution{ItemID: st.ItemID, Unknown: true}
	}
	if st.Bless != 3 && st.Bless < 128 {
		byBless := make([]itemCandidate, 0, len(filtered))
		for _, c := range filtered {
			if c.Bless == st.Bless {
				byBless = append(byBless, c)
			}
		}
		if len(byBless) > 0 {
			filtered = byBless
		}
	}
	res := itemResolution{ItemID: filtered[0].ID}
	for _, c := range filtered {
		res.Candidates = append(res.Candidates, c.ID)
	}
	if len(filtered) > 1 {
		res.Ambiguous = true
		res.ItemID = st.ItemID // 名稱分組的最小 ID（names.lookup），與 inventory / net_events 的鍵一致
		if res.ItemID == 0 {
			res.ItemID = list[0].ID
		}
	}
	return res
}

// objectHolding 單一背包物件的完整辨識資訊（供 DB 逐物件核對）。
type objectHolding struct {
	ObjectID   int32   `json:"object_id"`
	ItemID     int32   `json:"item_id"`
	Candidates []int32 `json:"candidates,omitempty"`
	Ambiguous  bool    `json:"ambiguous,omitempty"`
	Unknown    bool    `json:"unknown,omitempty"` // 協定欄位對不到任何物品表候選
	Name       string  `json:"name"`
	Gfx        uint16  `json:"gfx"`
	Desc       uint16  `json:"desc_id"`
	Bless      byte    `json:"bless"`
	Count      int32   `json:"count"`
	Equipped   bool    `json:"equipped,omitempty"`
}

func (idx *worldItemIndex) describe(c *worldClient) (objects []objectHolding, ambiguous map[string][]int32) {
	ambiguous = map[string][]int32{}
	for _, st := range c.inventorySnapshot() {
		res := idx.resolve(st)
		objects = append(objects, objectHolding{
			ObjectID: st.ObjectID, ItemID: res.ItemID, Candidates: res.Candidates, Ambiguous: res.Ambiguous, Unknown: res.Unknown,
			Name: st.Name, Gfx: st.InvGfx, Desc: st.DescID, Bless: st.Bless, Count: st.Count, Equipped: c.isEquipped(st.ObjectID),
		})
		if res.Ambiguous || res.Unknown {
			ambiguous[fmt.Sprint(res.ItemID)] = res.Candidates
		}
	}
	sort.Slice(objects, func(i, j int) bool { return objects[i].ObjectID < objects[j].ObjectID })
	return objects, ambiguous
}
