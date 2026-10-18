// Package web embeds the observability dashboard assets so the bot ships as a
// single binary.
package web

import (
	"embed"
	"io/fs"
)

//go:embed static
var static embed.FS

// Assets returns the dashboard file system rooted at static/.
func Assets() fs.FS {
	sub, err := fs.Sub(static, "static")
	if err != nil {
		return nil
	}
	return sub
}
