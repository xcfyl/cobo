// Package daemonctl manages Cobo's local cobod background daemon lifecycle:
// endpoint discovery, health and version/staleness inspection, authenticated
// graceful shutdown, supervisor-aware restart, automatic stale-daemon recycle,
// and log tailing. Shared by both the cobo CLI and the TUI.
package daemonctl
