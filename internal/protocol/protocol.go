package protocol

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

const (
	// Version is the explicit monotonically increasing client/daemon HTTP protocol
	// generation shared by cobod and all Go clients. Bump when making breaking
	// HTTP/SSE contract changes.
	Version = 2

	HeaderProtocol = "X-Cobo-Protocol"
	HeaderSchema   = "X-Cobo-Schema"
	HeaderVersion  = "X-Cobo-Version"
)

// Info captures the protocol identity advertised by a Cobo daemon or client.
type Info struct {
	Protocol int    `json:"protocol,omitempty"`
	Schema   string `json:"schema,omitempty"`
	Version  string `json:"version,omitempty"`
}

// LocalInfo returns this binary's compiled protocol identity.
func LocalInfo(buildVersion string) Info {
	return Info{
		Protocol: Version,
		Schema:   SchemaHash,
		Version:  strings.TrimSpace(buildVersion),
	}
}

// SetHeaders attaches Cobo's extensible protocol negotiation headers to an HTTP response.
func SetHeaders(h http.Header, buildVersion string) {
	if h == nil {
		return
	}
	h.Set(HeaderProtocol, strconv.Itoa(Version))
	if SchemaHash != "" {
		h.Set(HeaderSchema, SchemaHash)
	}
	if v := strings.TrimSpace(buildVersion); v != "" {
		h.Set(HeaderVersion, v)
	}
}

// FromHeaders parses Cobo protocol headers from an HTTP response.
// ok is true when X-Cobo-Protocol is present and parses as a positive integer.
func FromHeaders(h http.Header) (Info, bool) {
	if h == nil {
		return Info{}, false
	}
	rawProto := strings.TrimSpace(h.Get(HeaderProtocol))
	if rawProto == "" {
		return Info{}, false
	}
	p, err := strconv.Atoi(rawProto)
	if err != nil || p <= 0 {
		return Info{}, false
	}
	return Info{
		Protocol: p,
		Schema:   strings.TrimSpace(h.Get(HeaderSchema)),
		Version:  strings.TrimSpace(h.Get(HeaderVersion)),
	}, true
}

// MismatchKind identifies which side is outdated when client and daemon protocols disagree.
type MismatchKind string

const (
	MismatchNone           MismatchKind = ""
	MismatchServerOutdated MismatchKind = "server_outdated"
	MismatchClientOutdated MismatchKind = "client_outdated"
	MismatchDevSchema      MismatchKind = "schema_mismatch"
	MismatchLegacyServer   MismatchKind = "legacy_server"
)

// MismatchError describes a deterministic protocol incompatibility between cobo and cobod.
type MismatchError struct {
	Kind   MismatchKind `json:"kind"`
	Server Info         `json:"server"`
	Client Info         `json:"client"`
}

func (e *MismatchError) Error() string {
	return e.SummaryLoc(false)
}

func formatLabel(info Info) string {
	var parts []string
	if info.Protocol > 0 {
		parts = append(parts, fmt.Sprintf("v%d", info.Protocol))
	}
	if v := strings.TrimSpace(info.Version); v != "" {
		parts = append(parts, v)
	}
	if len(parts) == 0 {
		return "legacy"
	}
	return strings.Join(parts, " / ")
}

// SummaryLoc returns a concise, actionable upgrade message in English or Simplified Chinese.
func (e *MismatchError) SummaryLoc(zh bool) string {
	if e == nil {
		return ""
	}
	srv := formatLabel(e.Server)
	cli := formatLabel(e.Client)
	switch e.Kind {
	case MismatchServerOutdated:
		if zh {
			return fmt.Sprintf("后台 cobod 协议过旧（服务端 %s，客户端 %s），请升级并重启 cobod（brew services restart cobo 或 cobo daemon restart）", srv, cli)
		}
		return fmt.Sprintf("running cobod protocol is outdated (server %s, client %s); upgrade/restart cobod (`brew services restart cobo` or `cobo daemon restart`)", srv, cli)
	case MismatchClientOutdated:
		if zh {
			return fmt.Sprintf("当前 cobo 客户端版本过旧（客户端 %s，服务端 %s），请升级客户端（brew upgrade cobo）", cli, srv)
		}
		return fmt.Sprintf("cobo client protocol is outdated (client %s, server %s); upgrade cobo (`brew upgrade cobo`)", cli, srv)
	case MismatchDevSchema:
		if zh {
			return fmt.Sprintf("客户端与 cobod 协议指纹不一致（服务端 %s，客户端 %s），请重新编译并重启 cobod", e.Server.Schema, e.Client.Schema)
		}
		return fmt.Sprintf("client and cobod protocol schemas differ (server %s, client %s); rebuild and restart cobod", e.Server.Schema, e.Client.Schema)
	case MismatchLegacyServer:
		if zh {
			return fmt.Sprintf("检测到旧版不兼容 cobod 仍在运行（客户端需要协议 %s），请停止旧进程并重启新版 cobod", cli)
		}
		return fmt.Sprintf("an older incompatible cobod is running (client requires protocol %s); stop the old daemon and restart cobod", cli)
	default:
		if zh {
			return fmt.Sprintf("客户端与 cobod 协议不兼容（服务端 %s，客户端 %s）", srv, cli)
		}
		return fmt.Sprintf("protocol mismatch between cobo and cobod (server %s, client %s)", srv, cli)
	}
}

// CheckResponse inspects HTTP response status and headers to detect protocol incompatibility.
// Returns nil when compatible (or when a non-404 test stub omits headers).
func CheckResponse(statusCode int, h http.Header, clientVersion string) *MismatchError {
	local := LocalInfo(clientVersion)
	remote, hasHeader := FromHeaders(h)
	if !hasHeader {
		if statusCode == http.StatusNotFound && strings.HasPrefix(h.Get("Content-Type"), "text/plain") {
			return &MismatchError{
				Kind:   MismatchLegacyServer,
				Client: local,
			}
		}
		return nil
	}
	if remote.Protocol < local.Protocol {
		return &MismatchError{
			Kind:   MismatchServerOutdated,
			Server: remote,
			Client: local,
		}
	}
	if remote.Protocol > local.Protocol {
		return &MismatchError{
			Kind:   MismatchClientOutdated,
			Server: remote,
			Client: local,
		}
	}
	if remote.Schema != "" && local.Schema != "" && remote.Schema != local.Schema {
		kind := MismatchDevSchema
		if cmp, ok := compareSemver(remote.Version, local.Version); ok {
			if cmp < 0 {
				kind = MismatchServerOutdated
			} else if cmp > 0 {
				kind = MismatchClientOutdated
			}
		}
		return &MismatchError{
			Kind:   kind,
			Server: remote,
			Client: local,
		}
	}
	return nil
}

// compareSemver compares two vX.Y.Z / X.Y.Z strings, returning (-1, 0, +1, true)
// when both are valid dotted numeric versions.
func compareSemver(a, b string) (int, bool) {
	pa, okA := parseSemver(a)
	pb, okB := parseSemver(b)
	if !okA || !okB {
		return 0, false
	}
	for i := 0; i < 3; i++ {
		if pa[i] < pb[i] {
			return -1, true
		}
		if pa[i] > pb[i] {
			return 1, true
		}
	}
	return 0, true
}

func parseSemver(raw string) ([3]int, bool) {
	var out [3]int
	s := strings.TrimPrefix(strings.TrimSpace(raw), "v")
	if s == "" || s == "dev" {
		return out, false
	}
	// Strip prerelease/build suffixes (-rc.1, +meta).
	if idx := strings.IndexAny(s, "-+"); idx >= 0 {
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return out, false
		}
		out[i] = n
	}
	return out, true
}
