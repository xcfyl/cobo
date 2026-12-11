package localtool

import (
	"context"
	"encoding/json"
	"os/exec"
	"runtime"
	"strings"

	"github.com/xcfyl/cobo/internal/adapters/memory"
	"github.com/xcfyl/cobo/internal/adapters/workspace"
	"github.com/xcfyl/cobo/internal/app"
)

// InspectMemory lists transparent Markdown memory files and discovered project/user
// instruction files for /memory without modifying disk state.
func (f Factory) InspectMemory(dir string, maxIndexBytes int) (app.MemoryOverview, error) {
	store := memory.NewStore(f.HomeDir, dir, "")
	memFiles := store.ListFiles()
	entries := make([]app.MemoryEntry, 0, len(memFiles)+8)
	for _, mf := range memFiles {
		entries = append(entries, app.MemoryEntry{
			Kind:    "memory",
			Scope:   mf.Scope,
			Name:    mf.Name,
			Path:    mf.Path,
			Bytes:   mf.Bytes,
			Exists:  mf.Exists,
			Preview: mf.Preview,
		})
	}
	for _, inst := range workspace.ListInstructionFiles(dir, f.HomeDir) {
		entries = append(entries, app.MemoryEntry{
			Kind:    "instruction",
			Scope:   inst.Scope,
			Name:    inst.Label,
			Path:    inst.Path,
			Bytes:   inst.Bytes,
			Exists:  true,
			Preview: inst.Preview,
		})
	}
	return app.MemoryOverview{
		Enabled:       true,
		MaxIndexBytes: maxIndexBytes,
		GlobalDir:     store.GlobalDir(),
		ProjectDir:    store.ProjectDir(),
		Entries:       entries,
	}, nil
}

// SaveMemory writes or appends a global/project Markdown memory file atomically.
func (f Factory) SaveMemory(dir, scope, file, content string, appendMode bool) (app.MemoryEntry, error) {
	store := memory.NewStore(f.HomeDir, dir, "tui")
	saved, err := store.Upsert(scope, file, content, appendMode)
	if err != nil {
		return app.MemoryEntry{}, app.InputError(err.Error())
	}
	return app.MemoryEntry{
		Kind:    "memory",
		Scope:   saved.Scope,
		Name:    saved.Name,
		Path:    saved.Path,
		Bytes:   saved.Bytes,
		Exists:  saved.Exists,
		Preview: saved.Preview,
	}, nil
}

// ContextStatic measures the static prompt/tool/memory byte footprint for /context.
func (f Factory) ContextStatic(ctx context.Context, dir string, globalMCP []app.MCPServer, mcpOpts app.MCPReadOptions, memoryEnabled bool, memoryMaxBytes int, deferBuiltins bool) app.ContextStaticInfo {
	var out app.ContextStaticInfo
	// Base system + runtime instructions overhead.
	out.SystemBytes = 2400
	if inst := workspace.DiscoverInstructions(dir, f.HomeDir); inst != "" {
		out.InstructionsBytes = len(inst)
	}
	if memoryEnabled {
		if idx := memory.NewStore(f.HomeDir, dir, "").BuildIndex(memoryMaxBytes); idx != "" {
			out.MemoryBytes = len(idx)
		}
	}
	if dir != "" {
		if w, wErr := workspace.Open(dir); wErr == nil {
			coreTools := Core(w, workspace.CommandOptions{Sandbox: workspace.ModeReadOnly, HomeDir: f.HomeDir}, nil)
			for _, t := range coreTools {
				sp := t.Spec()
				if deferBuiltins && lowFreqBuiltinTools[sp.Name] {
					out.BuiltinToolsBytes += len(sp.Name) + 32
					continue
				}
				if raw, err := json.Marshal(sp); err == nil {
					out.BuiltinToolsBytes += len(raw)
				}
			}
		}
	}
	if statuses, err := f.MCPHealth(ctx, dir, globalMCP, mcpOpts); err == nil {
		for _, st := range statuses {
			if !st.Enabled || !st.Healthy {
				continue
			}
			out.MCPToolCount += len(st.Tools)
			for _, name := range st.Tools {
				out.MCPToolsBytes += len(name) + 360
			}
		}
	}
	return out
}

// ProbeEnvironment checks OS sandbox support, ripgrep availability, and common LSP binaries.
func (f Factory) ProbeEnvironment() app.EnvProbe {
	engine := "none"
	switch runtime.GOOS {
	case "darwin":
		engine = "macOS Seatbelt (sandbox-exec)"
	case "linux":
		engine = "Linux Bubblewrap (bwrap)"
	default:
		engine = runtime.GOOS
	}
	rgPath, _ := exec.LookPath("rg")
	candidates := []struct {
		label string
		bin   string
	}{
		{"gopls", "gopls"},
		{"typescript-language-server", "typescript-language-server"},
		{"pyright-langserver", "pyright-langserver"},
		{"basedpyright-langserver", "basedpyright-langserver"},
		{"rust-analyzer", "rust-analyzer"},
		{"clangd", "clangd"},
	}
	var lsps []string
	for _, c := range candidates {
		if _, err := exec.LookPath(c.bin); err == nil {
			lsps = append(lsps, c.label)
		}
	}
	return app.EnvProbe{
		SandboxAvailable: workspace.SandboxAvailable(),
		SandboxEngine:    engine,
		RipgrepPath:      strings.TrimSpace(rgPath),
		AvailableLSPs:    lsps,
	}
}
