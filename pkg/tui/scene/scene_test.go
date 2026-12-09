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
		if strings.Contains(src, "cobo.local/agent/internal/") {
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
