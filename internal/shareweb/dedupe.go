package shareweb

import (
	"net/http"

	"github.com/JzeroM/189pic/internal/dedupe"
	"github.com/JzeroM/189pic/internal/store"
)

func (s *Server) getDedupePriority(w http.ResponseWriter, r *http.Request) {
	cfg := s.st.Config()
	writeJSON(w, map[string]any{
		"config":   dedupe.Resolve(cfg.DedupePriority),
		"defaults": dedupe.Default(),
		"labels": map[string]string{
			dedupe.KeyResolution:    "分辨率",
			dedupe.KeyHDR:           "HDR",
			dedupe.KeyBitDepth:      "位深",
			dedupe.KeySource:        "片源",
			dedupe.KeyVideoCodec:    "视频编码",
			dedupe.KeyFPS:           "帧率",
			dedupe.KeyAudio:         "音频编码",
			dedupe.KeyAudioChannels: "音频声道",
			dedupe.KeyEdition:       "版本",
			dedupe.KeyCustomization: "修正标记",
			dedupe.KeyReleaseGroup:  "发布组",
		},
	})
}

func (s *Server) saveDedupePriority(w http.ResponseWriter, r *http.Request) {
	var in dedupe.Config
	if !decodeJSON(w, r, &in) {
		return
	}
	norm, err := dedupe.ValidateAndNormalize(in)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.st.UpdateConfig(func(c *store.Config) { c.DedupePriority = &norm }); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true, "config": norm})
}

func (s *Server) resetDedupePriority(w http.ResponseWriter, r *http.Request) {
	def := dedupe.Default()
	if err := s.st.UpdateConfig(func(c *store.Config) { c.DedupePriority = &def }); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true, "config": def})
}
