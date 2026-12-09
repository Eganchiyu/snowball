package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"
)

// Embedder converts text into L2-normalized dense embeddings.
// Returning nil, err allows the store to degrade gracefully to pure FTS5 recall.
type Embedder interface {
	Embed(ctx context.Context, text string) ([]float32, error)
}

// NoopEmbedder disables dense vector encoding so retrieval runs in pure FTS5 mode.
type NoopEmbedder struct{}

func (NoopEmbedder) Embed(context.Context, string) ([]float32, error) {
	return nil, nil
}

// HTTPEmbedder talks to the local INT8 ONNX sidecar (or any OpenAI-compatible /v1/embeddings endpoint).
type HTTPEmbedder struct {
	Endpoint string
	APIKey   string
	Model    string
	Client   *http.Client
}

// NewHTTPEmbedder constructs a low-latency HTTP embedder with tight default timeout.
func NewHTTPEmbedder(endpoint string, timeout time.Duration) *HTTPEmbedder {
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	ep := strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if ep != "" && !strings.HasSuffix(ep, "/embeddings") {
		ep += "/v1/embeddings"
	}
	return &HTTPEmbedder{
		Endpoint: ep,
		Client:   &http.Client{Timeout: timeout},
	}
}

func (e *HTTPEmbedder) Embed(ctx context.Context, text string) ([]float32, error) {
	if e == nil || e.Endpoint == "" || strings.TrimSpace(text) == "" {
		return nil, nil
	}
	payload := map[string]any{"input": text}
	if e.Model != "" {
		payload["model"] = e.Model
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.Endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if e.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+e.APIKey)
	}
	resp, err := e.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("embedder http %d", resp.StatusCode)
	}
	var parsed struct {
		Data []struct {
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, err
	}
	if len(parsed.Data) == 0 || len(parsed.Data[0].Embedding) == 0 {
		return nil, fmt.Errorf("empty embedding response")
	}
	vec := parsed.Data[0].Embedding
	NormalizeL2(vec)
	return vec, nil
}

// NormalizeL2 normalizes vec in-place so dot product equals cosine similarity.
func NormalizeL2(vec []float32) {
	var sum float64
	for _, v := range vec {
		sum += float64(v) * float64(v)
	}
	norm := float32(math.Sqrt(sum))
	if norm <= 1e-12 {
		return
	}
	inv := 1.0 / norm
	for i := range vec {
		vec[i] *= inv
	}
}

// Dot computes the dot product of two equal-length normalized float32 vectors.
func Dot(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var acc float64
	// Unroll 4x for fast pure-Go CPU vector scan (~1.5ms for 7k x 768d).
	n := len(a)
	i := 0
	for ; i+3 < n; i += 4 {
		acc += float64(a[i])*float64(b[i]) +
			float64(a[i+1])*float64(b[i+1]) +
			float64(a[i+2])*float64(b[i+2]) +
			float64(a[i+3])*float64(b[i+3])
	}
	for ; i < n; i++ {
		acc += float64(a[i]) * float64(b[i])
	}
	return acc
}
