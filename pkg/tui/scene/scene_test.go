package scene

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/term"
	"github.com/xcfyl/cobo/pkg/tui/theme"
)

type stubRoot struct {
	label  string
	paints atomic.Int64
}

func (s *stubRoot) Paint(ctx *Context, _ buffer.Rect) {
	s.paints.Add(1)
	ctx.Buf.DrawText(0, 0, ctx.Width, s.label, color.RGB(230, 230, 230), color.None, 0)
}

func (s *stubRoot) HandleKey(_ *Context, _ input.KeyEvent) bool           { return false }
func (s *stubRoot) HandleMouse(_ *Context, _ input.MouseEvent, _ uint32) bool { return false }
func (s *stubRoot) Tick(_ *Context) bool                                  { return false }
func (s *stubRoot) NeedsTick(_ time.Time) bool                            { return false }

func TestPostUnboundedConcurrentNoDrop(t *testing.T) {
	mt := term.NewMemory(40, 4, term.Capabilities{TrueColor: true})
	root := &stubRoot{label: "init"}
	app, err := NewApp(mt, root, theme.Builtins[0], nil)
	if err != nil {
		t.Fatal(err)
	}
	app.SetMinFrameInterval(10 * time.Millisecond)

	done := make(chan error, 1)
	go func() {
		done <- app.Run()
	}()
	defer mt.Close()

	const workers = 8
	const perWorker = 2000
	const total = workers * perWorker

	var count int
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for range perWorker {
				app.Post(func(ctx *Context) {
					count++
					root.label = fmt.Sprintf("n=%d", count)
					if count == total {
						ctx.Quit()
					}
				})
			}
		}()
	}
	wg.Wait()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("App.Run returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %d Post callbacks (executed=%d)", total, count)
	}
	if count != total {
		t.Fatalf("Post dropped callbacks: got %d, want %d", count, total)
	}
}

func TestPostBatchCoalescingReducesRepaints(t *testing.T) {
	mt := term.NewMemory(40, 4, term.Capabilities{TrueColor: true})
	root := &stubRoot{label: "init"}
	app, err := NewApp(mt, root, theme.Builtins[0], nil)
	if err != nil {
		t.Fatal(err)
	}
	app.SetMinFrameInterval(30 * time.Millisecond)

	done := make(chan error, 1)
	go func() {
		done <- app.Run()
	}()
	defer mt.Close()

	const total = 400
	var count int
	for i := 1; i <= total; i++ {
		v := i
		app.Post(func(_ *Context) {
			count++
			root.label = fmt.Sprintf("tok=%d", v)
		})
		if i%40 == 0 {
			time.Sleep(time.Millisecond)
		}
	}
	app.Post(func(ctx *Context) {
		ctx.Quit()
	})

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("App.Run returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for coalesced Post batch (count=%d)", count)
	}
	if count != total {
		t.Fatalf("got %d callbacks, want %d", count, total)
	}
	if paints := root.paints.Load(); paints >= 40 {
		t.Fatalf("expected burst Post callbacks to coalesce frames, got %d paints for %d posts", paints, total)
	}
}

func TestPostReentrantDrainFIFOAndStopOnQuit(t *testing.T) {
	mt := term.NewMemory(20, 2, term.Capabilities{})
	root := &stubRoot{}
	app, err := NewApp(mt, root, theme.Builtins[0], nil)
	if err != nil {
		t.Fatal(err)
	}

	var order []int
	app.Post(nil) // must be ignored safely
	app.Post(func(ctx *Context) {
		order = append(order, 1)
		ctx.Post(func(_ *Context) {
			order = append(order, 3)
		})
	})
	app.Post(func(_ *Context) {
		order = append(order, 2)
	})
	app.Post(func(ctx *Context) {
		ctx.Quit()
		order = append(order, 4)
	})
	app.Post(func(_ *Context) {
		order = append(order, 99) // must not execute after Quit
	})

	ran := app.DrainPosts(time.Unix(1, 0))
	if ran != 3 {
		t.Fatalf("expected 3 callbacks before Quit, got %d (order=%v)", ran, order)
	}
	want := []int{1, 2, 4}
	if fmt.Sprint(order) != fmt.Sprint(want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
}

func TestTuiPackagesHaveNoInternalImportsOrBrandEnvLeaks(t *testing.T) {
	tuiRoot := filepath.Clean("..")
	err := filepath.WalkDir(tuiRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		src := string(raw)
		if strings.Contains(src, "github.com/xcfyl/cobo/internal/") {
			t.Errorf("%s imports internal/ package, breaking standalone pkg/tui boundary", path)
		}
		if strings.Contains(src, "COBO_") {
			t.Errorf("%s references host-specific COBO_* env var", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

type themeAwareRoot struct {
	stubRoot
	got []bool
}

func (r *themeAwareRoot) HandleThemeChange(_ *Context, light bool) bool {
	r.got = append(r.got, light)
	return true
}

func TestDEC2031ThemeChangeEventRouting(t *testing.T) {
	mt := term.NewMemory(20, 2, term.Capabilities{})
	root := &themeAwareRoot{}
	app, err := NewApp(mt, root, theme.Builtins[0], nil)
	if err != nil {
		t.Fatal(err)
	}
	var cb []bool
	app.OnThemeChange(func(_ *Context, light bool) { cb = append(cb, light) })

	now := time.Unix(1, 0)
	evs := app.Parser().Feed([]byte("\x1b[?997;2n\x1b[?997;1n"), now)
	if len(evs) != 2 {
		t.Fatalf("expected 2 ThemeChangeEvents, got %#v", evs)
	}
	for _, ev := range evs {
		app.Dispatch(ev, now)
	}
	if fmt.Sprint(cb) != "[true false]" || fmt.Sprint(root.got) != "[true false]" {
		t.Fatalf("unexpected theme callbacks: cb=%v root=%v", cb, root.got)
	}
}

func TestShowToastKeyReplacesInPlaceAndDistinctTones(t *testing.T) {
	mt := term.NewMemory(120, 12, term.Capabilities{TrueColor: true})
	root := &stubRoot{label: "stage"}
	app, err := NewApp(mt, root, theme.Builtins[0], nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(100, 0)
	ctx := app.makeCtx(now)

	// Simulate /reload issuing "Reloading..." then "Reloaded..." milliseconds later.
	ctx.ShowToastKey("reload", "Reloading config, skills, extensions, and roles…", ToastInfo)
	ctx.Now = now.Add(5 * time.Millisecond)
	ctx.ShowToastKey("reload", "Reloaded: 0 skills · 0 ext · 0 roles · 0 MCP", ToastOK)
	if len(app.toasts) != 1 {
		t.Fatalf("expected keyed reload toast to replace in-place, got %d toasts: %#v", len(app.toasts), app.toasts)
	}
	if app.toasts[0].tone != ToastOK || !strings.Contains(app.toasts[0].text, "Reloaded:") {
		t.Fatalf("unexpected replaced toast: %#v", app.toasts[0])
	}

	// Plain ShowToast deduplicates identical messages in-place.
	ctx.ShowToast("Copied output", ToastOK)
	ctx.ShowToast("Copied output", ToastOK)
	if len(app.toasts) != 2 {
		t.Fatalf("expected duplicate plain toast to coalesce, got %d toasts", len(app.toasts))
	}

	// Distinct semantic bar colors for Info vs OK across all builtin themes.
	for _, th := range theme.Builtins {
		infoBar, infoIcon := toastStyle(ToastInfo, th)
		okBar, okIcon := toastStyle(ToastOK, th)
		if infoBar == okBar {
			t.Errorf("theme %q ToastInfo bar collides with ToastOK (%v)", th.ID, infoBar)
		}
		if infoIcon == okIcon {
			t.Errorf("theme %q ToastInfo icon collides with ToastOK (%q)", th.ID, infoIcon)
		}
	}

	// Render frame to ensure shadow + tinted surface paint cleanly without panic.
	if _, err := app.StepFrame(ctx.Now, true); err != nil {
		t.Fatal(err)
	}
	buf := app.Buffer()
	screen := buf.ExtractText(buf.Bounds(), buffer.Point{X: 0, Y: 0}, buffer.Point{X: buf.Width() - 1, Y: buf.Height() - 1})
	if !strings.Contains(screen, "✓ Reloaded:") {
		t.Fatalf("expected rendered toast with ✓ icon, got:\n%s", screen)
	}
}

func TestLongToastWrapsAcrossMultipleLines(t *testing.T) {
	mt := term.NewMemory(80, 14, term.Capabilities{TrueColor: true})
	root := &stubRoot{label: "stage"}
	app, err := NewApp(mt, root, theme.Builtins[0], nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(200, 0)
	ctx := app.makeCtx(now)
	ctx.ShowToast("Failed to connect to MCP server: dial tcp 127.0.0.1:9222: connection refused (check /mcp health)", ToastError)
	if _, err := app.StepFrame(now, true); err != nil {
		t.Fatal(err)
	}
	buf := app.Buffer()
	screen := buf.ExtractText(buf.Bounds(), buffer.Point{}, buffer.Point{X: buf.Width() - 1, Y: buf.Height() - 1})
	if !strings.Contains(screen, "✕ Failed to connect") || !strings.Contains(screen, "check /mcp health)") {
		t.Fatalf("expected long toast to wrap across multiple lines without slicing off the tail:\n%s", screen)
	}
}
