// Package tui is a standalone, pure-Go (CGO_ENABLED=0) retained terminal UI
// engine and reusable Agent UI component library.
//
// Most applications only need two or three imports:
//
//	import (
//	    "github.com/xcfyl/cobo/pkg/tui"
//	    "github.com/xcfyl/cobo/pkg/tui/widget"
//	    "github.com/xcfyl/cobo/pkg/tui/agentkit"
//	)
//
// Architecture Layers (strict acyclic DAG):
//   - Layer 0 (Core Engine): color, hitgrid, text, anim, input, term, buffer, render, image
//   - Layer 1 (Retained Runtime): state, i18n, theme, layout, scene, ui
//   - Layer 2 (Content & Widgets): syntax, diffview, markdown, edit, selection, toolrender, widget
//   - Layer 3 (Agent UI & Tooling): agentkit, gallery, testkit
package tui
