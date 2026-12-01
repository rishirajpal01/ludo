// Package web holds the browser client, embedded so the server is one binary.
package web

import "embed"

//go:embed index.html
var FS embed.FS
