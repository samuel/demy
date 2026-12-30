# Test fonts

Subsets of [Noto](https://github.com/notofonts) fonts, for tests that need scripts and symbols
the Go fonts don't have. Each is licensed under the SIL Open Font License 1.1; see the
`-OFL.txt` file of the same name.

| File | Characters |
|------|------------|
| `NotoSans-subset.ttf` | space, e, x, combining acute accent, combining dot below |
| `NotoSansHebrew-subset.ttf` | Hebrew block, space, hyphen; no digits or parentheses |
| `NotoSansArabic-subset.ttf` | Arabic block, space, hyphen, period, digits; no parentheses |
| `NotoSansSymbols2-subset.ttf` | a few weather and check mark symbols, a thermometer, and a lock |

The sources are the unhinted Regular fonts from
`https://github.com/notofonts/notofonts.github.io/tree/main/fonts/<name>/unhinted/ttf`,
downloaded 2026-12-29 and
renamed without `-Regular`. They were subset with hb-subset 15.2.0:

```sh
subset() {
  hb-subset "$1.ttf" --unicodes="$2" --layout-features='*' --no-hinting -o "$1-subset.ttf"
}
subset NotoSans "20,65,78,301,323"
subset NotoSansHebrew "20,2D,590-5FF"
subset NotoSansArabic "20,2D,2E,30-39,600-6FF"
subset NotoSansSymbols2 "20,2600-2604,2611,2612,2614,2713,2714,2717,1F321,1F512"
```
