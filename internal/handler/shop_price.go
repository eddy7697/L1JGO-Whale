package handler

import "math"

// Eddy L1TownLocation.getTownIdByNpcid / L1CastleLocation.getCastleIdByNpcid。
// 依商人模板判定，不隨商人移動改變。前十個城鎮有固定 2% 村稅，
// 另加的村稅在 Eddy 初始 town 資料皆為零，Go 尚無村長調稅系統。
func shopRegion(npcID int32) (castleID, townRate int32) {
	switch npcID {
	case 70546, 50020, 70018, 70016, 70544, 70567, 50024, 70019, 70020, 70021, 70022, 70024:
		return 1, 2
	case 70815, 70079, 70836:
		return 2, 2
	case 70799, 50056, 70073, 70074, 70075, 70774, 50054, 70070, 70071, 70072, 70773:
		return 3, 2
	case 70528, 50015, 70010, 70011, 70012, 70014, 70532, 70536,
		70594, 50036, 70026, 70028, 70029, 70030, 70031, 70032, 70033, 70038, 70039, 70043, 70617, 70632:
		return 4, 2
	case 70860, 50066, 70082, 70083, 70084, 70873:
		return 5, 2
	case 70654, 50039, 70045, 70044, 70664, 70748, 50051, 70059, 70060, 70061, 70062, 70063, 70065, 70066, 70067, 70068, 70749:
		return 6, 2
	case 50044, 70057, 70048, 70052, 70053, 70049, 70051, 70047, 70058, 70054, 70055, 70056:
		return 7, 0
	case 70092, 70093:
		return 8, 0
	}
	return 0, 0
}

type ShopTax struct {
	CastleID, CastleRate, TownRate int32
}

func ShopTaxFor(castle CastleManager, npcID int32) ShopTax {
	id, town := shopRegion(npcID)
	t := ShopTax{CastleID: id, TownRate: town}
	if castle != nil && id > 0 {
		t.CastleRate = castle.GetTaxRate(id)
	}
	return t
}

// UnitPrice 對齊 Java L1TaxCalculator.layTax。三項稅率相加再取整，每包計算一次。
func (t ShopTax) UnitPrice(base int32) (int32, bool) {
	if base < 0 || t.CastleRate < 0 || t.CastleRate > 100 {
		return 0, false
	}
	price := int64(base) + int64(base)*(15+int64(t.CastleRate)+int64(t.TownRate))/100
	if price > math.MaxInt32 {
		return 0, false
	}
	return int32(price), true
}
