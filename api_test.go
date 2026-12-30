package demy

import (
	"image"
	"slices"
	"strings"
	"testing"

	"github.com/boombuler/barcode/qr"
)

// TestGridRowCells checks where cells land. Each is a frame whose width names
// it, in 10 pixel columns and rows.
func TestGridRowCells(t *testing.T) {
	f := func(w float64) *FrameNode { return Frame(w, 10) }
	var none *FrameNode
	cols := Columns(GridFixed(10), GridFixed(10), GridFixed(10))
	// at lists the column, row, and width of each cell.
	tests := map[string]struct {
		grid *GridNode
		at   [][3]float64
	}{
		"short row":        {Grid(cols, GridRow(f(1), f(2)), GridRow(f(3), f(4), f(5))), [][3]float64{{0, 0, 1}, {1, 0, 2}, {0, 1, 3}, {1, 1, 4}, {2, 1, 5}}},
		"nil cells":        {Grid(cols, GridRow(nil, f(1), none, nil), f(2)), nil}, // 4 cells
		"nil in row":       {Grid(cols, GridRow(nil, f(1), none), f(2)), [][3]float64{{1, 0, 1}, {0, 1, 2}}},
		"after bare cells": {Grid(cols, f(1), GridRow(f(2)), f(3), f(4)), [][3]float64{{0, 0, 1}, {0, 1, 2}, {0, 2, 3}, {1, 2, 4}}},
		"full bare row":    {Grid(cols, f(1), f(2), f(3), GridRow(f(4))), [][3]float64{{0, 0, 1}, {1, 0, 2}, {2, 0, 3}, {0, 1, 4}}},
		"bare nils":        {Grid(cols, none, f(1), nil2(), f(2)), [][3]float64{{0, 0, 1}, {1, 0, 2}}},
		"explicit rows":    {Grid(cols, Rows(GridFixed(10), GridFixed(10)), GridRow(f(1)), GridRow(nil, f(2)), GridRow(f(3)), f(4)), [][3]float64{{0, 0, 1}, {1, 1, 2}}},
	}
	for name, tt := range tests {
		if tt.at == nil {
			if _, err := buildNode(tt.grid, &Config{}, nil); err == nil || !strings.Contains(err.Error(), "4 cells in a Grid with 3 columns") {
				t.Errorf("%s: err = %v, want too many cells", name, err)
			}
			continue
		}
		var got [][3]float64
		for _, r := range frames(layoutTree(t, tt.grid, 100, 100)) {
			got = append(got, [3]float64{r.x / 10, r.y / 10, r.w})
		}
		if !slices.Equal(got, tt.at) {
			t.Errorf("%s: cells at %v, want %v", name, got, tt.at)
		}
	}
}

func nil2() Node { return (*TextNode)(nil) }

// TestGridRowEmptyRow checks that a GridRow with no cells takes a row.
func TestGridRowEmptyRow(t *testing.T) {
	g := layoutTree(t, Grid(Columns(GridAuto()), RowGap(5), GridRow(), GridRow(Frame(1, 1))), 100, 100)
	if r := frames(g)[0]; r.y != 5 {
		t.Errorf("second row at %v, want 5", r.y)
	}
}

// TestGridRowPaddingBudget checks that cells GridRows leave empty count toward
// the grid limit before they are allocated.
func TestGridRowPaddingBudget(t *testing.T) {
	n := Grid(Columns(slices.Repeat([]GridTrack{GridAuto()}, 1000)...), children(1000, func() Node { return GridRow() }))
	if _, err := buildNode(n, &Config{}, nil); err == nil || !strings.Contains(err.Error(), "tracks and cells") {
		t.Errorf("err = %v, want grid limit error", err)
	}
}

func TestUnknownEnums(t *testing.T) {
	ff := goSans()
	cfg := &Config{Fonts: map[string]*FontFamily{"f": ff}}
	img := image.NewGray(image.Rect(0, 0, 1, 1))
	st := Style{Font: "f", Size: 10}
	with := func(f func(*Style)) Node { s := st; f(&s); return Text("x", s) }
	for name, n := range map[string]Node{
		"vstack align":   VStack(AlignBaseline + 1),
		"hstack align":   HStack(Alignment(-1)),
		"zstack align":   ZStack(ZAlignBottomTrailing + 1),
		"image scale":    Image(img, ImageStretch+1),
		"image dither":   Image(img, Atkinson+1),
		"barcode type":   Barcode("x", BarcodeType(1)),
		"barcode level":  Barcode("x", ECLevelHigh+1),
		"font weight":    with(func(s *Style) { s.Weight = FontBlack + 1 }),
		"font flag":      with(func(s *Style) { s.Weight = 1 << 9 }),
		"text align":     with(func(s *Style) { s.Align = TextAlignEnd + 1 }),
		"text direction": with(func(s *Style) { s.Direction = TextDirectionRTL + 1 }),
		"text overflow":  with(func(s *Style) { s.Overflow = -1 }),
	} {
		if _, err := buildNode(n, cfg, nil); err == nil || !strings.Contains(err.Error(), "unknown") {
			t.Errorf("%s: err = %v, want an unknown value error", name, err)
		}
	}
	if _, err := buildNode(Text("x", Style{Font: "f", Size: 10, Weight: FontBlack | FontItalic}), cfg, nil); err != nil {
		t.Error(err)
	}
	if err := ff.AddStyle(nil, FontBlack+1); err == nil || !strings.Contains(err.Error(), "unknown font style") {
		t.Errorf("AddStyle: err = %v, want unknown font style", err)
	}
}

// TestECLevels checks each level's code against the encoder's.
func TestECLevels(t *testing.T) {
	if (BarcodeNode{}).ECLevel != ECLevelMedium {
		t.Error("the zero ECLevel is not Medium")
	}
	const content = "https://example.com/a/long/enough/path"
	for level, want := range map[ECLevel]qr.ErrorCorrectionLevel{
		ECLevelLow: qr.L, ECLevelMedium: qr.M, ECLevelQuartile: qr.Q, ECLevelHigh: qr.H,
	} {
		got, err := encodeBarcode(&BarcodeNode{Content: content, ECLevel: level})
		if err != nil {
			t.Fatal(err)
		}
		ref, err := qr.Encode(content, want, qr.Auto)
		if err != nil {
			t.Fatal(err)
		}
		size := ref.Bounds().Dx()
		if got.Bounds().Dx() != size+2*quietZone {
			t.Errorf("level %d: size %d, want %d", level, got.Bounds().Dx(), size+2*quietZone)
			continue
		}
		for y := range size {
			for x := range size {
				if got.At(x+quietZone, y+quietZone) != ref.At(x, y) {
					t.Fatalf("level %d: module (%d,%d) differs", level, x, y)
				}
			}
		}
	}
}

func TestDefaultBorderColor(t *testing.T) {
	cfg := &Config{Roles: Roles{Foreground: Red}}
	b, err := buildNode(Box(Border(2, nil), Spacer()), cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if box := b.(*boxNode); box.borderColor != Red || box.inset() != 2 { //nolint:forcetypeassert // built from a BoxNode
		t.Errorf("border color %v, inset %v; want the foreground color and 2", box.borderColor, box.inset())
	}
}

func TestDividerOptions(t *testing.T) {
	if d := Divider(DividerSize(3), DividerColor(Red)); d.Size != 3 || d.Color != Red {
		t.Errorf("divider = %+v", d)
	}
}

func TestRenderOptions(t *testing.T) {
	cfg := Config{PixelWidth: 8, PixelHeight: 8, PhysicalWidthMM: 8, PhysicalHeightMM: 8, Palette: PaletteBW}
	root := Box(Background(LightGray), Frame(8, 8))
	render := func(cfg Config, opts ...RenderOption) image.Image {
		t.Helper()
		img, err := MustNew(cfg).Render(t.Context(), root, opts...)
		if err != nil {
			t.Fatal(err)
		}
		return img
	}
	if _, ok := render(cfg).(*image.RGBA); !ok {
		t.Error("no options: want *image.RGBA")
	}
	cfg.ColorMode = Paletted
	plain := render(cfg).(*image.Paletted)              //nolint:forcetypeassert // Paletted mode
	dithered := render(cfg, Atkinson).(*image.Paletted) //nolint:forcetypeassert // Paletted mode
	if slices.Contains(plain.Pix, 0) || !slices.Contains(dithered.Pix, 0) {
		t.Error("want black pixels only when dithering")
	}
	if _, ok := render(cfg, FloydSteinberg, Grayscale).(*image.Gray); !ok {
		t.Error("Grayscale: want *image.Gray")
	}
}
