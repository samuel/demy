// Package jsonscene provides JSON serialization for demy Node trees, for passing
// scenes across process boundaries (e.g. WASM plugins).
//
// Colors are encoded as role names ("foreground", "background", "accent", "muted"),
// which unmarshal to demy.RoleColor and resolve against Config.Roles at render time,
// or as "#rgb", "#rrggbb", or "#rrggbbaa" hex strings.
//
// Decoding is strict: unknown or duplicate fields, field names that differ in
// case, fields that don't apply to a node's type (unless they hold the zero
// value), unknown enum names, children on leaf nodes, nesting deeper than 1000
// nodes, more than 16384 nodes, invalid UTF-8, and trailing data are errors.
// The node limits are checked after the whole document is parsed, so limit the
// size of untrusted input before unmarshaling it.
//
// Two formats are supported:
//   - Bare node: {"type":"vstack",...} — Marshal/Unmarshal
//   - Scene envelope: {"styles":{...},"root":{...}} — MarshalScene/UnmarshalScene
package jsonscene

import (
	"encoding/json/v2"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"samuelks.com/demy"
	"samuelks.com/demy/internal/codec"
)

// GridTrackDef serializes a single GridTrack.
type GridTrackDef struct {
	Kind   string  `json:"kind"`            // "auto", "fixed", or "fr"
	Size   float64 `json:"size,omitzero"`   // "fixed" only
	Weight float64 `json:"weight,omitzero"` // "fr" only
}

// Node is the JSON form of a demy.Node. Type selects the node kind; only the
// fields relevant to that kind are set.
type Node struct {
	Type         string         `json:"type"`
	Gap          float64        `json:"gap,omitzero"`
	Padding      float64        `json:"padding,omitzero"`
	BorderWidth  float64        `json:"border_width,omitzero"`
	BorderColor  string         `json:"border_color,omitempty"`
	Background   string         `json:"background,omitempty"`
	CornerRadius float64        `json:"corner_radius,omitzero"`
	Clip         bool           `json:"clip,omitzero"`
	Width        float64        `json:"width,omitzero"`
	Height       float64        `json:"height,omitzero"`
	Weight       float64        `json:"weight,omitzero"`
	Color        string         `json:"color,omitempty"`
	Size         float64        `json:"size,omitzero"`
	Align        string         `json:"align,omitempty"`
	Columns      []GridTrackDef `json:"columns,omitempty"`
	Rows         []GridTrackDef `json:"rows,omitempty"`
	RowGap       float64        `json:"row_gap,omitzero"`
	ColGap       float64        `json:"col_gap,omitzero"`
	Text         string         `json:"text,omitempty"`
	Class        string         `json:"class,omitempty"`
	Style        *Style         `json:"style,omitzero"`
	ImageKey     string         `json:"image_key,omitempty"`
	Scale        string         `json:"scale,omitempty"`
	Dither       string         `json:"dither,omitempty"`
	Content      string         `json:"content,omitempty"`
	BarcodeType  string         `json:"barcode_type,omitempty"`
	ECLevel      string         `json:"ec_level,omitempty"`
	Children     []Node         `json:"children,omitempty"`
}

// Style is the JSON form of demy.Style.
type Style struct {
	Font       string  `json:"font,omitempty"`
	Size       float64 `json:"size,omitzero"`
	Weight     string  `json:"weight,omitempty"`
	Color      string  `json:"color,omitempty"`
	Align      string  `json:"align,omitempty"`
	LineHeight float64 `json:"line_height,omitzero"`
	MaxLines   int     `json:"max_lines,omitzero"`
	Overflow   string  `json:"overflow,omitempty"`
	Direction  string  `json:"direction,omitempty"`
}

// Scene is the top-level JSON envelope for a node tree with embedded style definitions.
type Scene struct {
	Styles map[string]Style `json:"styles,omitempty"`
	Root   Node             `json:"root"`
}

// Marshal serializes a Node tree to JSON (bare node format, no styles envelope).
// Options are passed to json.Marshal, e.g. jsontext.WithIndent for readable output.
func Marshal(n demy.Node, opts ...json.Options) ([]byte, error) {
	sn, err := rootToScene(n)
	if err != nil {
		return nil, err
	}
	return marshal(sn, opts)
}

// Unmarshal deserializes bare-node JSON to a Node tree. Image keys are resolved
// against Config.Images at render time.
func Unmarshal(data []byte) (demy.Node, error) {
	var sn Node
	if err := decodeStrict(data, &sn); err != nil {
		return nil, err
	}
	n, err := sceneToNode(sn, 1, new(int))
	if err != nil {
		return nil, fmt.Errorf("jsonscene: %w", err)
	}
	return n, nil
}

// MarshalScene serializes a Node tree and named style definitions to a JSON Scene
// envelope. Options are passed to json.Marshal. Style keys are sorted.
func MarshalScene(n demy.Node, styles map[string]demy.Style, opts ...json.Options) ([]byte, error) {
	root, err := rootToScene(n)
	if err != nil {
		return nil, err
	}
	s := Scene{Root: root}
	if len(styles) > 0 {
		s.Styles = make(map[string]Style, len(styles))
		for k, v := range styles {
			ss, err := styleToScene(v)
			if err != nil {
				return nil, fmt.Errorf("jsonscene: style %q: %w", k, err)
			}
			s.Styles[k] = ss
		}
	}
	return marshal(s, opts)
}

// UnmarshalScene deserializes a JSON Scene envelope, returning the root node and
// style definitions. Merge the returned styles into Config.Styles before rendering
// so that class references in the node tree resolve correctly.
func UnmarshalScene(data []byte) (demy.Node, map[string]demy.Style, error) {
	var s Scene
	if err := decodeStrict(data, &s); err != nil {
		return nil, nil, err
	}
	n, err := sceneToNode(s.Root, 1, new(int))
	if err != nil {
		return nil, nil, fmt.Errorf("jsonscene: %w", err)
	}
	var outStyles map[string]demy.Style
	if len(s.Styles) > 0 {
		outStyles = make(map[string]demy.Style, len(s.Styles))
		for k, ss := range s.Styles {
			parsed, err := parseStyle(&ss)
			if err != nil {
				return nil, nil, fmt.Errorf("jsonscene: style %q: %w", k, err)
			}
			outStyles[k] = parsed
		}
	}
	return n, outStyles, nil
}

// marshal encodes v with deterministic map key order, then applies opts.
func marshal(v any, opts []json.Options) ([]byte, error) {
	data, err := json.Marshal(v, json.Deterministic(true), json.JoinOptions(opts...))
	if err != nil {
		return nil, fmt.Errorf("jsonscene: %w", err)
	}
	return data, nil
}

// decodeStrict decodes a single JSON value, rejecting unknown fields. Trailing
// data, duplicate names, and invalid UTF-8 are rejected by json/v2 by default,
// and field names match case-sensitively.
func decodeStrict(data []byte, v any) error {
	if err := json.Unmarshal(data, v, json.RejectUnknownMembers(true)); err != nil {
		return fmt.Errorf("jsonscene: %w", err)
	}
	return nil
}

// --- marshal helpers ---

func rootToScene(n demy.Node) (Node, error) {
	if codec.IsNilNode(n) {
		return Node{}, fmt.Errorf("jsonscene: %w", codec.ErrNilRoot)
	}
	sn, err := nodeToScene(n)
	if err != nil {
		return Node{}, fmt.Errorf("jsonscene: %w", err)
	}
	return sn, nil
}

// childrenToScene encodes children, skipping nil entries as rendering does.
func childrenToScene(children []demy.Node) ([]Node, error) {
	var out []Node
	for _, child := range children {
		if codec.IsNilNode(child) {
			continue
		}
		cs, err := nodeToScene(child)
		if err != nil {
			return nil, err
		}
		out = append(out, cs)
	}
	return out, nil
}

func nodeToScene(n demy.Node) (Node, error) {
	// Field encoders below record the first error in err.
	var (
		err      error
		sn       Node
		children []demy.Node
	)
	switch v := n.(type) {
	case *demy.VStackNode:
		sn = Node{Type: "vstack", Gap: v.Gap, Padding: v.Padding, Align: codec.Align.Encode(v.Align, &err)}
		children = v.Children
	case *demy.HStackNode:
		sn = Node{Type: "hstack", Gap: v.Gap, Padding: v.Padding, Align: codec.Align.Encode(v.Align, &err)}
		children = v.Children
	case *demy.ZStackNode:
		sn = Node{Type: "zstack", Align: codec.ZAlign.Encode(v.Align, &err)}
		children = v.Children
	case *demy.BoxNode:
		sn = Node{
			Type:         "box",
			Padding:      v.Padding,
			BorderWidth:  v.BorderWidth,
			BorderColor:  codec.EncodeColor(v.BorderColor, &err),
			Background:   codec.EncodeColor(v.Background, &err),
			CornerRadius: v.CornerRadius,
			Clip:         v.Clip,
		}
		children = v.Children
	case *demy.FrameNode:
		sn = Node{Type: "frame", Width: v.Width, Height: v.Height}
		children = v.Children
	case *demy.SpacerNode:
		sn = Node{Type: "spacer", Weight: v.Weight}
	case *demy.WeightedNode:
		sn = Node{Type: "weighted", Weight: v.Weight}
		children = []demy.Node{v.Child}
	case *demy.DividerNode:
		sn = Node{Type: "divider", Color: codec.EncodeColor(v.Color, &err), Size: v.Size}
	case *demy.TextNode:
		sn = Node{Type: "text", Text: v.Text, Class: string(v.Class)}
		if v.Style != (demy.Style{}) {
			var st Style
			st, err = styleToScene(v.Style)
			sn.Style = &st
		}
	case *demy.ImageNode:
		if err := codec.CheckImage(v); err != nil {
			return Node{}, err
		}
		sn = Node{
			Type:     "image",
			ImageKey: v.Key,
			Scale:    codec.ImageScale.Encode(v.Scale, &err),
			Dither:   codec.Dither.Encode(v.Dither, &err),
		}
	case *demy.BarcodeNode:
		sn = Node{
			Type:        "barcode",
			Content:     v.Content,
			BarcodeType: codec.BarcodeType.Encode(v.Type, &err),
			ECLevel:     codec.ECLevel.Encode(v.ECLevel, &err),
		}
	case *demy.GridNode:
		sn = Node{
			Type:    "grid",
			Padding: v.Padding,
			RowGap:  v.RowGap,
			ColGap:  v.ColGap,
			Columns: trackDefsFromTracks(v.Columns),
			Rows:    trackDefsFromTracks(v.Rows),
		}
		children = v.Children
	case *demy.GridRowNode:
		sn = Node{Type: "row"}
		children = codec.RowCells(v)
	default:
		return Node{}, fmt.Errorf("unknown node type %T", n)
	}
	if err != nil {
		return Node{}, fmt.Errorf("%s: %w", sn.Type, err)
	}
	cs, err := childrenToScene(children)
	if err != nil {
		return Node{}, err
	}
	sn.Children = cs
	return sn, nil
}

func styleToScene(s demy.Style) (Style, error) {
	var err error
	st := Style{
		Font:       s.Font,
		Size:       s.Size,
		Weight:     codec.EncodeWeight(s.Weight, &err),
		Color:      codec.EncodeColor(s.Color, &err),
		Align:      codec.TextAlign.Encode(s.Align, &err),
		LineHeight: s.LineHeight,
		MaxLines:   s.MaxLines,
		Overflow:   codec.Overflow.Encode(s.Overflow, &err),
		Direction:  codec.TextDirection.Encode(s.Direction, &err),
	}
	return st, err
}

// --- unmarshal helpers ---

func childrenFromScene(children []Node, depth int, nodes *int) ([]demy.Node, error) {
	var out []demy.Node
	for _, child := range children {
		c, err := sceneToNode(child, depth, nodes)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// allowedFields lists the JSON fields each node type accepts besides type.
var allowedFields = map[string][]string{
	"vstack":   {"gap", "padding", "align", "children"},
	"hstack":   {"gap", "padding", "align", "children"},
	"zstack":   {"align", "children"},
	"box":      {"padding", "border_width", "border_color", "background", "corner_radius", "clip", "children"},
	"frame":    {"width", "height", "children"},
	"spacer":   {"weight"},
	"weighted": {"weight", "children"},
	"divider":  {"color", "size"},
	"text":     {"text", "class", "style"},
	"image":    {"image_key", "scale", "dither"},
	"barcode":  {"content", "barcode_type", "ec_level"},
	"grid":     {"padding", "row_gap", "col_gap", "columns", "rows", "children"},
	"row":      {"children"},
}

// nodeFields holds the JSON name of each field of Node, by field index.
var nodeFields = func() []string {
	t := reflect.TypeFor[Node]()
	names := make([]string, t.NumField())
	for i := range names {
		names[i], _, _ = strings.Cut(t.Field(i).Tag.Get("json"), ",")
	}
	return names
}()

// checkFields reports an error for an unknown node type or a set field that
// the type doesn't use.
func checkFields(sn *Node) error {
	allowed, ok := allowedFields[sn.Type]
	if !ok {
		return fmt.Errorf("unknown node type %q", sn.Type)
	}
	v := reflect.ValueOf(sn).Elem()
	for i, name := range nodeFields {
		f := v.Field(i)
		if f.IsZero() || f.Kind() == reflect.Slice && f.Len() == 0 || name == "type" {
			continue
		}
		if !slices.Contains(allowed, name) {
			return fmt.Errorf("%s: field %q is not allowed", sn.Type, name)
		}
	}
	return nil
}

// sceneToNode converts sn, which is nested depth levels deep (the root is 1).
// nodes counts the nodes converted so far.
func sceneToNode(sn Node, depth int, nodes *int) (demy.Node, error) {
	if depth > codec.MaxDepth {
		return nil, fmt.Errorf("nodes nested deeper than %d", codec.MaxDepth)
	}
	if *nodes++; *nodes > codec.MaxNodes {
		return nil, fmt.Errorf("more than %d nodes", codec.MaxNodes)
	}
	if sn.Type == "weighted" && len(sn.Children) > 1 {
		return nil, fmt.Errorf("weighted: has %d children, want at most 1", len(sn.Children))
	}
	if err := checkFields(&sn); err != nil {
		return nil, err
	}
	children, err := childrenFromScene(sn.Children, depth+1, nodes)
	if err != nil {
		return nil, err
	}

	// Field decoders below record the first error in err.
	var n demy.Node
	switch sn.Type {
	case "vstack":
		n = &demy.VStackNode{Gap: sn.Gap, Padding: sn.Padding, Align: codec.Align.Decode(sn.Align, &err), Children: children}
	case "hstack":
		n = &demy.HStackNode{Gap: sn.Gap, Padding: sn.Padding, Align: codec.Align.Decode(sn.Align, &err), Children: children}
	case "zstack":
		n = &demy.ZStackNode{Align: codec.ZAlign.Decode(sn.Align, &err), Children: children}
	case "box":
		n = &demy.BoxNode{
			Padding:      sn.Padding,
			BorderWidth:  sn.BorderWidth,
			BorderColor:  codec.DecodeColor(sn.BorderColor, &err),
			Background:   codec.DecodeColor(sn.Background, &err),
			CornerRadius: sn.CornerRadius,
			Clip:         sn.Clip,
			Children:     children,
		}
	case "frame":
		n = &demy.FrameNode{Width: sn.Width, Height: sn.Height, Children: children}
	case "spacer":
		n = &demy.SpacerNode{Weight: sn.Weight}
	case "weighted":
		w := &demy.WeightedNode{Weight: sn.Weight}
		if len(children) == 1 {
			w.Child = children[0]
		}
		n = w
	case "divider":
		n = &demy.DividerNode{Color: codec.DecodeColor(sn.Color, &err), Size: sn.Size}
	case "text":
		var style demy.Style
		style, err = parseStyle(sn.Style)
		n = &demy.TextNode{Text: sn.Text, Class: demy.StyleClass(sn.Class), Style: style}
	case "image":
		n = &demy.ImageNode{
			Key:    sn.ImageKey,
			Scale:  codec.ImageScale.Decode(sn.Scale, &err),
			Dither: codec.Dither.Decode(sn.Dither, &err),
		}
	case "barcode":
		n = &demy.BarcodeNode{
			Content: sn.Content,
			Type:    codec.BarcodeType.Decode(sn.BarcodeType, &err),
			ECLevel: codec.ECLevel.Decode(sn.ECLevel, &err),
		}
	case "grid":
		g := &demy.GridNode{
			Padding:  sn.Padding,
			RowGap:   sn.RowGap,
			ColGap:   sn.ColGap,
			Children: children,
		}
		if g.Columns, err = tracksFromDefs(sn.Columns); err == nil {
			g.Rows, err = tracksFromDefs(sn.Rows)
		}
		n = g
	case "row":
		n = &demy.GridRowNode{Children: children}
	default:
		return nil, fmt.Errorf("unknown node type %q", sn.Type)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", sn.Type, err)
	}
	return n, nil
}

func parseStyle(ss *Style) (demy.Style, error) {
	if ss == nil {
		return demy.Style{}, nil
	}
	var err error
	st := demy.Style{
		Font:       ss.Font,
		Size:       ss.Size,
		Weight:     codec.DecodeWeight(ss.Weight, &err),
		Color:      codec.DecodeColor(ss.Color, &err),
		Align:      codec.TextAlign.Decode(ss.Align, &err),
		LineHeight: ss.LineHeight,
		MaxLines:   ss.MaxLines,
		Overflow:   codec.Overflow.Decode(ss.Overflow, &err),
		Direction:  codec.TextDirection.Decode(ss.Direction, &err),
	}
	return st, err
}

// --- grid track helpers ---

func trackDefsFromTracks(tracks []demy.GridTrack) []GridTrackDef {
	if len(tracks) == 0 {
		return nil
	}
	defs := make([]GridTrackDef, len(tracks))
	for i, t := range tracks {
		defs[i] = GridTrackDef{Kind: codec.TrackKind(t)}
		switch defs[i].Kind {
		case codec.TrackFixed:
			defs[i].Size = t.Size()
		case codec.TrackFr:
			defs[i].Weight = t.Weight()
		}
	}
	return defs
}

func tracksFromDefs(defs []GridTrackDef) ([]demy.GridTrack, error) {
	if len(defs) == 0 {
		return nil, nil
	}
	if len(defs) > codec.MaxGridCells {
		return nil, fmt.Errorf("more than %d tracks", codec.MaxGridCells)
	}
	tracks := make([]demy.GridTrack, len(defs))
	for i, d := range defs {
		t, err := codec.ParseTrack(d.Kind, d.Size, d.Weight)
		if err != nil {
			return nil, err
		}
		tracks[i] = t
	}
	return tracks, nil
}
