// Package docs embeds CastBot's markdown documentation so the web UI and
// agent documentation tools always serve the exact repository docs.
package docs

import "embed"

// FS contains the top-level markdown documentation and connection guides.
//
//go:embed *.md connections/*.md
var FS embed.FS
