package httpapi_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app"
)

func decodeStrict(t *testing.T, raw []byte, dst any) {
	t.Helper()
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil {
		t.Fatalf("strict decode into %T failed: %v\npayload: %s", dst, err, raw)
	}
}

// TestSharedProtocolFixtures verifies that the canonical JSON fixtures shared
// with the TypeScript TUI strictly match the Go protocol structs.
func TestSharedProtocolFixtures(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "protocol", "fixtures", "session_events.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Snapshot app.Snapshot  `json:"snapshot"`
		Partials []app.Partial `json:"partials"`
		Events   []app.Event   `json:"events"`
	}
	decodeStrict(t, raw, &fixture)

	if fixture.Snapshot.Session.ID != "sess_1" {
		t.Fatalf("unexpected snapshot: %+v", fixture.Snapshot)
	}
	if len(fixture.Partials) != 4 || fixture.Partials[0].Phase != "requesting" || fixture.Partials[1].Phase != "retrying" {
		t.Fatalf("unexpected partials: %+v", fixture.Partials)
	}
	seenTypes := map[string]bool{}
	var prevID int64
	for _, ev := range fixture.Events {
		if ev.ID <= prevID {
			t.Fatalf("event IDs not strictly increasing: %d <= %d", ev.ID, prevID)
		}
		prevID = ev.ID
		seenTypes[ev.Type] = true
		switch ev.Type {
		case "message.added":
			var msg agent.Entry
			decodeStrict(t, ev.Data, &msg)
		case "run.queued", "run.started", "run.waiting", "run.resumed", "run.completed", "run.failed", "run.cancelled", "run.interrupted":
			var r app.Run
			decodeStrict(t, ev.Data, &r)
		case "run.usage":
			var usage app.RunUsage
			decodeStrict(t, ev.Data, &usage)
			if usage.InputTokens <= 0 || usage.ContextWindow <= 0 {
				t.Fatalf("incomplete usage payload: %+v", usage)
			}
		case "tool.pending", "tool.started", "tool.finished":
			var rec app.ToolRecord
			decodeStrict(t, ev.Data, &rec)
		case "tool.output":
			var out app.ToolOutput
			decodeStrict(t, ev.Data, &out)
		case "approval.requested", "approval.resolved":
			var appr app.Approval
			decodeStrict(t, ev.Data, &appr)
		case "input.accepted":
			var in app.RunInput
			decodeStrict(t, ev.Data, &in)
		case "context.compacted":
			var payload struct {
				Through  int64  `json:"through"`
				Reason   string `json:"reason"`
				Estimate int    `json:"estimate"`
				Budget   int    `json:"budget"`
			}
			decodeStrict(t, ev.Data, &payload)
			if payload.Through <= 0 || payload.Reason == "" {
				t.Fatalf("incomplete compaction payload: %+v", payload)
			}
		case "session.rewound":
			var rewound app.RewindResult
			decodeStrict(t, ev.Data, &rewound)
			if rewound.CheckpointID <= 0 || rewound.RunID == "" || rewound.Scope == "" {
				t.Fatalf("incomplete rewind payload: %+v", rewound)
			}
		case "subagent.updated":
			var sub app.SubagentEvent
			decodeStrict(t, ev.Data, &sub)
			if sub.ID == "" || sub.CallID == "" || sub.Role == "" || sub.Phase == "" {
				t.Fatalf("incomplete subagent payload: %+v", sub)
			}
		default:
			t.Fatalf("unhandled fixture event type %q", ev.Type)
		}
	}
	for _, required := range []string{
		"message.added", "run.queued", "run.started", "run.usage", "tool.pending", "tool.started",
		"tool.output", "tool.finished", "approval.requested", "run.waiting",
		"approval.resolved", "run.resumed", "input.accepted", "context.compacted", "run.completed",
		"session.rewound", "subagent.updated",
	} {
		if !seenTypes[required] {
			t.Fatalf("shared protocol fixture missing required event type %q", required)
		}
	}
}
