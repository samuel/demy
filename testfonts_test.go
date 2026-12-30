package demy

import "testing"

// TestTestFonts checks that the fonts in testdata cover the characters tests
// need.
func TestTestFonts(t *testing.T) {
	for file, text := range map[string]string{
		"NotoSansHebrew-subset.ttf":   "שלום עולם",
		"NotoSansArabic-subset.ttf":   "مرحبا 12",
		"NotoSansSymbols2-subset.ttf": "☀☁☂✓✔🔒🌡",
	} {
		ff, err := LoadFontFile(file, "testdata/fonts/"+file)
		if err != nil {
			t.Fatal(err)
		}
		lay := ff.layoutText(text, Style{}, 16, unbounded)
		if len(lay.lines) != 1 || len(lay.lines[0].glyphs) == 0 {
			t.Fatalf("%s: laid out %d lines, want 1 with glyphs", file, len(lay.lines))
		}
		for i, g := range lay.lines[0].glyphs {
			if g.id == 0 {
				t.Errorf("%s: glyph %d of %q is missing", file, i, text)
			}
		}
	}
}
