package web

import "embed"

//go:embed dist assets
var EmbeddedFS embed.FS
