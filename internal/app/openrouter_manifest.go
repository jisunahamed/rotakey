package app

import (
	_ "embed"
	"net/http"
)

//go:embed openrouter_manifest.json
var openRouterManifest []byte

func (s *Server) handleOpenRouterManifest(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(openRouterManifest)
}
