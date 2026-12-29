package starlarkplugin_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	sl "go.starlark.net/starlark"

	"samuelks.com/demy"
	starlarkplugin "samuelks.com/demy/plugin/starlark"
)

func TestStylesReturnsCopy(t *testing.T) {
	src := "styles = {\"h\": Style(size=20)}\ndef render(d): return Text(\"\")\n"
	p, err := (&starlarkplugin.Environment{}).LoadBytes(t.Context(), "t.star", []byte(src), testCfg(), nil)
	if err != nil {
		t.Fatal(err)
	}
	s := p.Styles()
	s["h"] = demy.Style{Size: 1}
	s["new"] = demy.Style{}
	got := p.Styles()
	if len(got) != 1 || got["h"].Size != 20 {
		t.Errorf("Styles() = %v after modifying an earlier result", got)
	}

	p, err = (&starlarkplugin.Environment{}).LoadBytes(t.Context(), "t.star", []byte("def render(d): return Text(\"\")\n"), testCfg(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if s := p.Styles(); s != nil {
		t.Errorf("Styles() = %v, want nil", s)
	}
}

func TestPluginKeepsEnvironmentFromLoad(t *testing.T) {
	var loadLog, laterLog bytes.Buffer
	loadTime := time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)
	env := &starlarkplugin.Environment{
		Logger: slog.New(slog.NewTextHandler(&loadLog, nil)),
		Now:    func() time.Time { return loadTime },
	}
	env.AddValue("label", sl.String("before"))
	src := `
def render(d):
    print("rendered")
    n = 0
    for i in range(100):
        n += i
    return Text(label + " " + now().format("2006-01-02"))
`
	p, err := env.LoadBytes(t.Context(), "t.star", []byte(src), testCfg(), nil)
	if err != nil {
		t.Fatal(err)
	}

	env.MaxSteps = 1
	env.Logger = slog.New(slog.NewTextHandler(&laterLog, nil))
	env.Now = func() time.Time { return loadTime.AddDate(1, 0, 0) }
	env.AddValue("label", sl.String("after"))

	n, err := p.Render(t.Context(), nil)
	if err != nil {
		t.Fatalf("Render after changing the Environment: %v", err)
	}
	if got := textOf(t, n); got != "before 2026-01-02" {
		t.Errorf("text = %q, want the label and time from Load", got)
	}
	if !strings.Contains(loadLog.String(), "rendered") || laterLog.Len() != 0 {
		t.Errorf("print went to the wrong logger: load %q, later %q", loadLog.String(), laterLog.String())
	}
}

func TestRenderConcurrent(t *testing.T) {
	src := `
rows = [Text("row %d" % i) for i in range(10)]

def render(d):
    return VStack(Text(d["title"]), Children(rows), HStack(Spacer(), Text("x")))
`
	p, err := (&starlarkplugin.Environment{}).LoadBytes(t.Context(), "t.star", []byte(src), testCfg(), nil)
	if err != nil {
		t.Fatal(err)
	}
	c := demy.MustNew(testCfg())
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 5 {
				n, err := p.Render(t.Context(), map[string]any{"title": "t"})
				if err != nil {
					t.Error(err)
					return
				}
				if _, err := c.Render(t.Context(), n, demy.Paletted); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
}

func TestStyleGlobalNames(t *testing.T) {
	cfg := testCfg()
	cfg.Styles = map[string]demy.Style{"h1": {Size: 3}, "H1": {Size: 9}, "none": {Size: 4}, "true": {Size: 4}}
	src := `def render(d): return Text(type(None) + type(True), H1)`
	for range 20 { // map order varies
		n, err := run(t, &starlarkplugin.Environment{}, cfg, src, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := textOf(t, n); got != "NoneTypebool" {
			t.Fatalf("types = %q; a style shadows None or True", got)
		}
		if got := n.(*demy.TextNode).Style.Size; got != 9 { //nolint:forcetypeassert // test
			t.Fatalf("H1 size = %v, want the exact match's 9", got)
		}
	}
}

func TestContextErrors(t *testing.T) {
	env := &starlarkplugin.Environment{MaxSteps: 1 << 60}
	const loop = "for i in range(1 << 40):\n        pass\n"
	p, err := env.LoadBytes(t.Context(), "a.star", []byte("def render(d):\n    "+loop), testCfg(), nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if _, err := p.Render(ctx, nil); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "a.star:") {
		t.Errorf("Render: err = %v, want a positioned context.DeadlineExceeded", err)
	}

	cause := errors.New("shutting down")
	canceled, stop := context.WithCancelCause(t.Context())
	stop(cause)
	_, err = env.LoadBytes(canceled, "b.star", []byte("def f():\n    "+loop+"f()\ndef render(d): return Spacer()\n"), testCfg(), nil)
	if !errors.Is(err, context.Canceled) || !errors.Is(err, cause) {
		t.Errorf("Load: err = %v, want context.Canceled and its cause", err)
	}

	p, err = env.LoadBytes(t.Context(), "c.star", []byte("def render(d): fail('x')"), testCfg(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Render(t.Context(), nil); errors.Is(err, context.Canceled) {
		t.Errorf("script failure matches a context error: %v", err)
	}
}
