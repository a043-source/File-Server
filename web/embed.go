// Package web bettet Templates und statische Dateien in das Binary ein.
package web

import "embed"

// FS enthält templates/ und static/.
//
//go:embed templates/*.html static/*
var FS embed.FS
