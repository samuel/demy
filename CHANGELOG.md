# Changelog

All notable changes to demy are listed here. Until v1.0.0, minor releases may include breaking
changes; they are called out under each release.

## v0.4.0 — 2026-12-29

Adds font fallback and bidirectional text, and ties each option to the constructors it applies
to. Upgrade if you render untrusted input: v0.3.0 can panic on some text, and small scenes and
templates can exhaust its memory.

Breaking changes:

- Constructors accept only the options that apply to them. `Box(Gap(4))` used to do nothing and
  no longer compiles, and is an error in Starlark. `Option` is replaced by one interface per
  constructor:

  ```go
  opts := []demy.Option{demy.Padding(4), demy.Clip}    // before
  opts := []demy.BoxOption{demy.Padding(4), demy.Clip} // after
  ```

- `Render` takes its color mode as an option. Calls that pass one still compile, but the
  method's type changed, and the last of several `Dither` values is used instead of the first:

  ```go
  img, err := c.Render(ctx, root, demy.ColorModeDefault) // before
  img, err := c.Render(ctx, root)                        // after
  ```

- The font loading functions no longer take a name, which had no effect:

  ```go
  demy.LoadFontBytes("sans", goregular.TTF) // before
  demy.LoadFontBytes(goregular.TTF)         // after
  ```

- `GridRow` always starts a new row, leaves missing and nil cells empty, and must not have more
  cells than the grid has columns. Its cells used to run together with the ones around them.
- `ECLevelMedium` is the zero `ECLevel`, so `&BarcodeNode{Content: s}` uses it instead of Low.
- Unknown enum values, such as `Alignment(9)`, are errors instead of acting as the default.
- A box with a border width and no border color draws the border in the foreground role color. It
  used to draw none.
- A key missing from an XML template's data is an error instead of printing `<nil>`:

  ```
  {{if .Note}}…{{end}}           before
  {{if index . "Note"}}…{{end}}  after
  ```

Layouts change in this release:

- Paragraphs whose first letter is Hebrew, Arabic, or another right-to-left script are laid out
  right to left, and align right unless `Align` is set. `TextAlignLeft` keeps them on the left.
- Stacks with `Spacer` or `Weighted` children fill the size available along their axis in every
  container. They used to collapse to their other children's size inside a `ZStack`, a centered
  `VStack`, or another stack.
- An `HStack` whose children don't fit shrinks the widest first instead of all of them, and Auto
  grid columns use width that narrower columns leave free.
- QR codes include the 4 module margin that scanners need. Codes are smaller in the same space,
  and need 8 more modules of room.

Added:

- `AlignBaseline` lines up text of different sizes in an `HStack` (`"baseline"` in scenes).
- A `Node` can be passed to any container directly, without `Children`.
- `Divider` takes `DividerSize` and `DividerColor`.
- Starlark containers skip `None` and accept any iterable, and `Border`'s color is optional.
- Bidirectional text: numbers and Latin text in right-to-left paragraphs, and the reverse, are in
  the right order. `Style.Direction` sets a paragraph's direction (`direction` in scenes and
  Starlark), and `TextAlignStart` and `TextAlignEnd` align by it.
- `FontFamily.AddFallback` names families to take characters from when a font lacks them.

Improved:

- Dithering to a gray palette no longer allocates 8 bytes per pixel.
- `Render` checks its context while quantizing and dithering.

Limits for untrusted input:

- Grids in a tree may have at most 32768 tracks and cells in total. A small scene with many
  rows and columns could exhaust memory.
- Strings built by XML template functions are limited to 4 MiB each and 32 MiB per execution.
  A short template could exhaust memory without printing anything.

Fixed:

- Text containing a paragraph separator (U+2029) no longer makes `Render` panic; it breaks the
  line.
- `Divider` draws a rule, not a filled block, in `Box`, `Frame`, `Grid` cells, and `Weighted`,
  and as the root. A stack containing one no longer takes the full width of an enclosing
  `HStack`.
- `ImageFill` draws images whose crop is less than one source pixel, and no longer distorts
  small images by cropping to whole source pixels.
- Bitmap text that fits no longer wraps at fractional scales, tabs draw as spaces, a leading
  space is kept when wrapping, and a missing style uses the closest loaded one.
- Palette colors that are close together map to themselves.
- Nil `Config.Roles` have consistent defaults: black foreground, white background, and
  foreground for accent and muted. Unknown role names are errors.
- Text shaping no longer depends on the host's locale.
- `GridFr(0)`, and `fr` tracks with no weight in scenes, have weight 1 instead of no width.
- `jsonscene` rejects fields that don't apply to a node's type or track's kind instead of
  ignoring them.
- Starlark `Load` and `Render` errors match the context's error with `errors.Is` after a
  timeout or cancellation.
- Starlark style globals no longer replace names such as `None`, and `H1` always refers to a
  style named `H1` when both it and `h1` exist.

## v0.3.0 — 2026-10-01

First public release. demy renders declarative layouts to images for e-ink and other displays
with few colors. Scenes, templates, and BDF fonts from untrusted sources can be rendered within
fixed limits; untrusted Starlark scripts also need a memory limit from outside the process (see
"Security and untrusted input" in the README). See "Limitations" in the README for known gaps.

- Declarative layout: `VStack`, `HStack`, `ZStack`, `Grid`, `Box`, `Frame`, `Spacer`,
  `Weighted`, and `Divider`, measured in logical pixels with a display `Scale`. Layout time
  grows linearly with nesting depth.
- Text with vector (TTF/OTF, shaped with go-text/typesetting) or bitmap (BDF) fonts, named
  styles, Unicode line breaking, line limits, and ellipsis. Bitmap text is never antialiased
  and snaps to the nearest palette color. Concurrent renders that share a font family shape
  text in parallel.
- Images with fit, fill, and stretch scaling. QR codes.
- Rendering to `RGBA`, `Grayscale`, or `Paletted` images. `Paletted` quantizes to
  `Config.Palette`, with Floyd-Steinberg or Atkinson dithering for the whole scene or per
  image. Gray presets (`PaletteBW`, `PaletteGray4`, `PaletteGray16`), color e-paper presets
  (`PaletteBWR`, `PaletteBWY`, `PaletteBWRY`, `PaletteSpectra6`, `PaletteACeP7`), or any
  palette of 2 to 256 colors. Display presets for TRMNL Original and TRMNL X.
- Strict JSON (`scene/jsonscene`) and XML (`scene/xmlscene`) scene formats. XML scenes can be
  `text/template` templates with escaped output; `xmlscene.ParseTemplate` parses one once for
  repeated, concurrent execution.
- Starlark plugin host (`plugin/starlark`) with step limits, cancellation, custom builtins and
  modules, and errors that start with the script position. A panic in a custom builtin fails
  the call instead of crashing.
- `Canvas.Render` and template execution take a `context.Context` and stop when it's done.
- Invalid trees, fonts, images, and configs return errors instead of panicking. Limits: 16384
  nodes, 128 clipped nodes, and 16 barcodes per tree; 8192 bytes per `Text` and 65536 bytes of
  text per tree; 4 MiB of template output; dimensions in [0, 32768]; BDF metrics within ±4096
  pixels and glyph bitmaps within 16 MiB; Starlark `Render` data at most 100 levels deep and
  262144 values, with no cycles.
