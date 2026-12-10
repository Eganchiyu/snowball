package art

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"snowball/internal/config"
	"snowball/internal/core"
)

func fixturePNG(w, h int, r uint8, alpha bool) []byte {
	im := image.NewNRGBA(image.Rect(0, 0, w, h))
	if !alpha {
		for i := 3; i < len(im.Pix); i += 4 {
			im.Pix[i] = 255
		}
	}
	im.SetNRGBA(0, 0, color.NRGBA{R: r, A: 255})
	var b bytes.Buffer
	if err := png.Encode(&b, im); err != nil {
		panic(err)
	}
	return b.Bytes()
}

func outputB64(w http.ResponseWriter, images ...[]byte) {
	items := make([]imageItem, 0, len(images))
	for _, im := range images {
		items = append(items, imageItem{B64: base64.StdEncoding.EncodeToString(im)})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": items})
}

func genFor(t *testing.T, s *httptest.Server) *Generator {
	return NewGenerator(config.ArtConfig{Enabled: true, BaseURL: s.URL, APIKey: "test", Model: "gpt-image-2", OutputDir: t.TempDir(), TimeoutSeconds: 3})
}

func TestGeneratorMultiReferenceOrderMaskAndBatch(t *testing.T) {
	dir := t.TempDir()
	var refs []Reference
	var imageBytes [][]byte
	for i := range 16 {
		label := fmt.Sprintf("role-%d", i+1)
		p := filepath.Join(dir, label+".png")
		raw := fixturePNG(8, 8, uint8(i), false)
		if err := os.WriteFile(p, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		refs = append(refs, Reference{Path: p, Label: label})
		imageBytes = append(imageBytes, raw)
	}
	mask := fixturePNG(8, 8, 0, true)
	maskPath := filepath.Join(dir, "mask.png")
	if err := os.WriteFile(maskPath, mask, 0o600); err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/images/edits" || r.ContentLength <= 0 {
			t.Errorf("bad upload: %s (%d)", r.URL, r.ContentLength)
		}
		mr, err := r.MultipartReader()
		if err != nil {
			t.Error(err)
			return
		}
		fields := map[string]string{}
		n := 0
		for {
			p, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Error(err)
				return
			}
			body, err := io.ReadAll(p)
			if err != nil {
				t.Error(err)
				return
			}
			switch p.FormName() {
			case "image":
				if n >= len(imageBytes) || !bytes.Equal(body, imageBytes[n]) || p.FileName() != fmt.Sprintf("reference-%02d.png", n+1) {
					t.Errorf("bad reference %d", n+1)
				}
				n++
			case "mask":
				if !bytes.Equal(body, mask) {
					t.Error("mask bytes changed")
				}
			default:
				fields[p.FormName()] = string(body)
			}
		}
		if n != 16 || fields["size"] != "8x8" || fields["n"] != "2" || fields["seed"] != "0" || fields["input_fidelity"] != "high" {
			t.Errorf("unexpected fields: %d %#v", n, fields)
		}
		prev := -1
		for i := range refs {
			pos := strings.Index(fields["prompt"], fmt.Sprintf("image %d = %s", i+1, refs[i].Label))
			if pos <= prev {
				t.Errorf("reference prompt off: %s", fields["prompt"])
				break
			}
			prev = pos
		}
		outputB64(w, imageBytes[0], imageBytes[1])
	}))
	defer s.Close()
	g := genFor(t, s)
	g.cfg.MaxReferences = 16
	g.cfg.EditImageField = "image"
	seed := int64(0)
	res, err := g.Generate(context.Background(), GenerateRequest{Prompt: "edit", References: refs, MaskPath: maskPath, Size: "8*8", AspectRatio: "16:9", Count: 2, Seed: &seed, OutputFormat: "png"})
	if err != nil || len(res.Images) != 2 {
		t.Fatalf("result=%+v err=%v", res, err)
	}
	if res.Images[0].FilePath == res.Images[1].FilePath {
		t.Fatal("duplicate output path")
	}
	for _, item := range res.Images {
		if item.Size != "8x8" || item.Format != "png" {
			t.Fatal(item)
		}
		if _, err := os.Stat(item.FilePath); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGeneratorMagpieCapabilities(t *testing.T) {
	g := NewGenerator(config.ArtConfig{Enabled: true, BaseURL: "https://magpieimage.sualoom.com/v1", APIKey: "test", Model: "gptfree-pool/gpt-image-2.6-sunburst"})
	if g.ReferenceLimit() != 16 || g.editField(16) != "image" || g.targetSize(GenerateRequest{AspectRatio: "16:9"}) != "1920x1088" {
		t.Fatal("Magpie API capability mismatch")
	}
	if _, err := g.Check(GenerateRequest{Prompt: "test", References: make([]Reference, 16)}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Check(GenerateRequest{Prompt: "test", References: make([]Reference, 17)}); err == nil {
		t.Fatal("17 references exceeded the tested endpoint limit")
	}
}

func TestGeneratorRetriesOnlyRejectedDefaults(t *testing.T) {
	for _, tt := range []struct {
		name, param string
		request     GenerateRequest
		calls       int
	}{
		{"default", "input_fidelity", GenerateRequest{}, 1}, // not sent for text-to-image
		{"default background", "background", GenerateRequest{}, 2},
		{"explicit background", "background", GenerateRequest{Background: "transparent"}, 1},
		{"explicit dimensions", "size", GenerateRequest{Size: "8x8"}, 1},
		{"explicit ratio", "size", GenerateRequest{AspectRatio: "16:9"}, 1},
		{"unclassified 400", "", GenerateRequest{}, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var fields map[string]any
				_ = json.NewDecoder(r.Body).Decode(&fields)
				if calls.Add(1) == 1 {
					w.WriteHeader(400)
					_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"param": tt.param}})
					return
				}
				if _, ok := fields[tt.param]; ok {
					t.Errorf("rejected default still present: %#v", fields)
				}
				outputB64(w, fixturePNG(8, 8, 0, false))
			}))
			defer s.Close()
			g := genFor(t, s)
			req := tt.request
			req.Prompt = "test"
			result, err := g.Generate(context.Background(), req)
			if int(calls.Load()) != tt.calls || (err == nil) != (tt.calls == 2) {
				t.Fatalf("calls=%d result=%+v err=%v", calls.Load(), result, err)
			}
			if tt.calls == 2 && !strings.Contains(strings.Join(result.Warnings, " "), tt.param) {
				t.Fatal(result.Warnings)
			}
		})
	}
}

func TestGeneratorValidatesActualOutput(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { outputB64(w, fixturePNG(8, 8, 0, false)) }))
	defer s.Close()
	g := genFor(t, s)
	for _, req := range []GenerateRequest{{Prompt: "test", Size: "12x8"}, {Prompt: "test", AspectRatio: "16:9"}, {Prompt: "test", Background: "transparent"}, {Prompt: "test", OutputFormat: "webp"}} {
		if _, err := g.Generate(context.Background(), req); err == nil {
			t.Fatalf("accepted downgraded output for %+v", req)
		}
	}
	if entries, err := os.ReadDir(g.cfg.OutputDir); err != nil || len(entries) != 0 {
		t.Fatalf("invalid outputs saved: %v %v", entries, err)
	}
}

func TestGeneratorDashScopeOrderedImagesAndSeed(t *testing.T) {
	raw := fixturePNG(8, 8, 5, false)
	ref := filepath.Join(t.TempDir(), "ref.png")
	if err := os.WriteFile(ref, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			if r.Header.Get("Authorization") != "" {
				t.Error("download received credential")
			}
			_, _ = w.Write(raw)
			return
		}
		if r.URL.Path != "/api/v1/services/aigc/multimodal-generation/generation" {
			t.Error(r.URL.Path)
		}
		body, _ := io.ReadAll(r.Body)
		if !bytes.Contains(body, []byte(`"seed":42`)) || !bytes.Contains(body, []byte(`"size":"8*8"`)) || !bytes.Contains(body, []byte(`"content":[{"image":"data:image/png;base64,`)) {
			t.Errorf("bad payload: %s", body)
		}
		_, _ = fmt.Fprintf(w, `{"output":{"choices":[{"message":{"content":[{"text":"done"},{"image":%q}]}}]}}`, srv.URL+"/output.png")
	}))
	defer srv.Close()
	g := genFor(t, srv)
	g.cfg.BaseURL += "/compatible-mode/v1"
	g.cfg.Model = "wan-test"
	seed := int64(42)
	res, err := g.Generate(context.Background(), GenerateRequest{Prompt: "test", Size: "8x8", References: []Reference{{Path: ref}}, Seed: &seed})
	if err != nil || len(res.Images) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestArtJobQueueCancellationAndDelivery(t *testing.T) {
	raw := fixturePNG(8, 8, 7, false)
	started := make(chan struct{}, 4)
	release := make(chan struct{})
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		started <- struct{}{}
		select {
		case <-r.Context().Done():
		case <-release:
			outputB64(w, raw)
		}
	}))
	defer s.Close()
	g := genFor(t, s)
	g.cfg.MaxConcurrent = 1
	g.cfg.MaxQueued = 1
	got := make(chan core.Event, 2)
	sender := &mockSender{}
	pool := NewJobPool(g, sender, func(ev core.Event) { got <- ev }, nil)
	defer pool.Close()
	req := GenerateRequest{Prompt: "test", Size: "8x8"}
	meta := JobMeta{Channel: "qq:group:1", Actor: core.Actor{ID: "artist"}}
	a, err := pool.Submit(req, meta)
	if err != nil || a.Status != "running" {
		t.Fatalf("%+v %v", a, err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("first job did not start")
	}
	b, err := pool.Submit(req, meta)
	if err != nil || b.Status != "queued" {
		t.Fatalf("%+v %v", b, err)
	}
	if _, err := pool.Submit(req, meta); err == nil {
		t.Fatal("queue exceeded limit")
	}
	if _, ok := pool.Get("qq:group:2", a.ID); ok {
		t.Fatal("cross-channel access")
	}
	if err := pool.Cancel(meta.Channel, "other", a.ID, false); err == nil {
		t.Fatal("cancelled another user's job")
	}
	if err := pool.Cancel(meta.Channel, "artist", b.ID, false); err != nil {
		t.Fatal(err)
	}
	meta.SkipAutoSend = false
	c, err := pool.Submit(req, meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.Cancel(meta.Channel, "artist", a.ID, false); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("queued job not promoted")
	}
	close(release)
	select {
	case e := <-got:
		if e.Kind != "art_done" || len(e.Media) != 1 || !strings.Contains(e.HistorySummary, c.ID) {
			t.Fatalf("unexpected event: %+v", e)
		}
	case <-time.After(time.Second):
		t.Fatal("missing completion callback")
	}
	for _, id := range []string{a.ID, b.ID} {
		if j, _ := pool.Get(meta.Channel, id); j.Status != "cancelled" {
			t.Fatal(j.Status)
		}
	}
	sender.mu.Lock()
	defer sender.mu.Unlock()
	if len(sender.images) != 1 {
		t.Fatal(sender.images)
	}
	select {
	case e := <-got:
		t.Fatalf("unexpected extra callback: %+v", e)
	default:
	}
}

func TestArtPinnedInputRejectsReplacement(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "original.png")
	replacement := filepath.Join(dir, "replacement.png")
	if err := os.WriteFile(path, fixturePNG(8, 8, 1, false), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(replacement, fixturePNG(8, 8, 2, false), 0o600); err != nil {
		t.Fatal(err)
	}
	req := GenerateRequest{References: []Reference{{Path: path}}}
	if err := req.pinInputs(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	if u, err := openUpload(path, maxRefFileBytes, req.inputAt(0)); err == nil {
		u.file.Close()
		t.Fatal("replacement silently accepted")
	}
}
