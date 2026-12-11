package provider

import (
	"context"
	"sort"
	"sync"

	"github.com/xcfyl/cobo/internal/agent"
	appmodel "github.com/xcfyl/cobo/internal/app/model"
)

// WireProtocol encapsulates one LLM HTTP/SSE wire protocol (endpoint layout,
// authentication headers, model listing, request encoding, and stream decoding).
// Adding a new wire protocol only requires registering an implementation via
// RegisterProtocol without modifying Factory or existing protocols.
type WireProtocol interface {
	Name() string
	Build(tr *transport, p appmodel.Profile, compat ResolvedCompat, cache *compatCache, key string) agent.Model
	ListModels(ctx context.Context, tr *transport, p appmodel.Profile, compat ResolvedCompat, key string) ([]string, error)
}

// Middleware wraps an agent.Model with composable behavior (e.g., opt-in wire
// recovery codecs, recording, or telemetry) without polluting wire protocols.
type Middleware func(next agent.Model) agent.Model

var (
	registryMu sync.RWMutex
	protocols  = map[string]WireProtocol{}
	codecs     = map[string]Middleware{}
)

// RegisterProtocol registers a WireProtocol implementation by its Name().
func RegisterProtocol(proto WireProtocol) {
	if proto == nil || proto.Name() == "" {
		return
	}
	registryMu.Lock()
	protocols[proto.Name()] = proto
	registryMu.Unlock()
}

// LookupProtocol returns the registered WireProtocol for name.
func LookupProtocol(name string) (WireProtocol, bool) {
	registryMu.RLock()
	proto, ok := protocols[name]
	registryMu.RUnlock()
	return proto, ok
}

// SupportedProtocols returns the sorted list of registered wire protocol names.
func SupportedProtocols() []string {
	registryMu.RLock()
	out := make([]string, 0, len(protocols))
	for name := range protocols {
		out = append(out, name)
	}
	registryMu.RUnlock()
	sort.Strings(out)
	return out
}

// RegisterToolCallCodec registers a named Middleware codec (e.g. "dsml") that
// Factory attaches only when ResolvedCompat.ToolCallCodec selects it.
func RegisterToolCallCodec(name string, mw Middleware) {
	if name == "" || mw == nil {
		return
	}
	registryMu.Lock()
	codecs[name] = mw
	registryMu.Unlock()
}

// LookupToolCallCodec returns the registered codec Middleware for name.
func LookupToolCallCodec(name string) (Middleware, bool) {
	registryMu.RLock()
	mw, ok := codecs[name]
	registryMu.RUnlock()
	return mw, ok
}
