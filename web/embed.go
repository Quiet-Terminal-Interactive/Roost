// Package web embeds the templates and static files.
package web

import "embed"

//go:embed static templates icons.json
var FS embed.FS
