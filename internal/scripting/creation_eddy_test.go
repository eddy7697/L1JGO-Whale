package scripting

import (
	"slices"
	"testing"

	"go.uber.org/zap"
)

func TestEddyCreationStatsAndSpells(t *testing.T) {
	e, err := NewEngine("../../scripts", zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)
	// CalcInitHpMp.java cases for WIS 9..19, including the default above 18.
	for class, tc := range []struct {
		hp int
		mp [11]int
	}{
		{14, [11]int{2, 2, 2, 3, 3, 3, 3, 4, 4, 4, 2}},
		{16, [11]int{1, 1, 1, 2, 2, 1, 1, 1, 1, 1, 1}},
		{15, [11]int{4, 4, 4, 4, 4, 4, 4, 6, 6, 6, 4}},
		{12, [11]int{6, 6, 6, 6, 6, 6, 6, 8, 8, 8, 6}},
		{12, [11]int{3, 3, 3, 4, 4, 4, 4, 6, 6, 6, 3}},
		{16, [11]int{2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2}},
		{14, [11]int{5, 5, 5, 5, 5, 5, 5, 6, 6, 6, 5}},
	} {
		d := e.GetCharCreateData(class)
		var spells []int
		if class == 3 {
			spells = []int{4}
		}
		if d == nil || !slices.Equal(d.InitialSpells, spells) {
			t.Fatalf("class %d: %+v, want spells %v", class, d, spells)
		}
		for con := d.BaseCON; con <= d.BaseCON+d.BonusAmount; con++ {
			if got := e.CalcInitHP(class, con); got != tc.hp {
				t.Errorf("class %d CON %d: HP=%d want %d", class, con, got, tc.hp)
			}
		}
		for i, want := range tc.mp {
			if got := e.CalcInitMP(class, 9+i); got != want {
				t.Errorf("class %d WIS %d: MP=%d want %d", class, 9+i, got, want)
			}
		}
	}
}
