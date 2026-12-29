package demy

import (
	"slices"
	"strings"
	"testing"
)

func TestGridCellBudget(t *testing.T) {
	auto := func(n int) []GridTrack { return slices.Repeat([]GridTrack{GridAuto()}, n) }
	grids := func(n int, g *GridNode) Node {
		return ZStack(children(n, func() Node { return g }))
	}
	tests := map[string]struct {
		tree Node
		ok   bool
	}{
		"most implied rows":  {Grid(Columns(GridAuto()), children(maxNodes-1, func() Node { return Spacer() })), true},
		"most columns used":  {Grid(Columns(auto(maxNodes-1)...), children(maxNodes-1, func() Node { return Spacer() })), true},
		"100 by 100":         {&GridNode{Columns: auto(100), Rows: auto(100)}, true},
		"200 by 200":         {&GridNode{Columns: auto(200), Rows: auto(200)}, false},
		"too many columns":   {&GridNode{Columns: auto(maxGridCells + 1)}, false},
		"too many rows":      {&GridNode{Columns: auto(1), Rows: auto(maxGridCells + 1)}, false},
		"shared tracks":      {grids(4, &GridNode{Columns: auto(100), Rows: auto(100)}), false},
		"shared, no content": {grids(3, &GridNode{Columns: auto(maxGridCells / 2)}), false},
	}
	for name, tt := range tests {
		_, err := buildNode(tt.tree, &Config{}, nil)
		if tt.ok && err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if !tt.ok && (err == nil || !strings.Contains(err.Error(), "tracks and cells")) {
			t.Errorf("%s: err = %v, want grid limit error", name, err)
		}
	}
}
