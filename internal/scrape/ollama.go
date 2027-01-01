package scrape

import (
	"io"
	"time"

	"github.com/langstroth-ai/swarmwatch/internal/model"
)

// Ollama has no Prometheus endpoint, so its profile polls /api/ps (the
// loaded models and their memory) and turns it into metric points
// (DESIGN.md §6.2). Per-request timings come from the agents' own spans.
// Written against the documented /api/ps response with a synthetic fixture
// (testdata/ollama); no Ollama server was available for a capture.

// OllamaModel is the subset of an /api/ps entry we use.
type OllamaModel struct {
	Name          string    `json:"name"`
	Model         string    `json:"model"`
	Size          int64     `json:"size"`      // bytes resident (RAM + VRAM)
	SizeVRAM      int64     `json:"size_vram"` // bytes in GPU memory
	ExpiresAt     time.Time `json:"expires_at"`
	ContextLength int64     `json:"context_length"`
	Details       struct {
		ParameterSize     string `json:"parameter_size"`
		QuantizationLevel string `json:"quantization_level"`
	} `json:"details"`
}

// ParseOllamaPS decodes an /api/ps response.
func ParseOllamaPS(r io.Reader) ([]OllamaModel, error) {
	return decodeField[OllamaModel](r, "models")
}

// Ollama metric names emitted by the poller.
const (
	OllamaModelsLoaded = "ollama:models_loaded"
	OllamaVRAMBytes    = "ollama:vram_bytes"       // total over loaded models
	OllamaModelBytes   = "ollama:model_size_bytes" // per model
	OllamaModelVRAM    = "ollama:model_vram_bytes" // per model
	OllamaModelCtx     = "ollama:model_context_length"
)

// OllamaPoints turns loaded models into gauge points labelled with the
// endpoint and, per model, the model name.
func OllamaPoints(models []OllamaModel, endpoint string, at time.Time) []model.MetricPoint {
	var vram int64
	out := make([]model.MetricPoint, 0, 2+3*len(models))
	pt := func(name string, v float64, labels map[string]string) {
		out = append(out, model.MetricPoint{Name: name, Runtime: "ollama", Time: at, Value: v, Labels: labels, Scraped: true})
	}
	for _, m := range models {
		name := m.Name
		if name == "" {
			name = m.Model
		}
		l := map[string]string{"endpoint": endpoint, "model": name}
		pt(OllamaModelBytes, float64(m.Size), l)
		pt(OllamaModelVRAM, float64(m.SizeVRAM), l)
		if m.ContextLength > 0 {
			pt(OllamaModelCtx, float64(m.ContextLength), l)
		}
		vram += m.SizeVRAM
	}
	pt(OllamaModelsLoaded, float64(len(models)), map[string]string{"endpoint": endpoint})
	pt(OllamaVRAMBytes, float64(vram), map[string]string{"endpoint": endpoint})
	return out
}

// OllamaHealth is the health view for one Ollama endpoint.
type OllamaHealth struct {
	LoadedModels int      `json:"loaded_models"`
	VRAMBytes    int64    `json:"vram_bytes"`
	Models       []string `json:"models"`
	// CPUOffload is true when a loaded model does not fit in VRAM (part of
	// it runs on the CPU, which is much slower).
	CPUOffload bool `json:"cpu_offload"`
}

// OllamaHealthFrom derives the health view from /api/ps.
func OllamaHealthFrom(models []OllamaModel) OllamaHealth {
	h := OllamaHealth{LoadedModels: len(models), Models: []string{}}
	for _, m := range models {
		h.VRAMBytes += m.SizeVRAM
		h.Models = append(h.Models, m.Name)
		if m.SizeVRAM < m.Size {
			h.CPUOffload = true
		}
	}
	return h
}
