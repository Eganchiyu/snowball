package llm

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInlineImageURLResizesLocalPNG(t *testing.T) {
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "big.png")

	img := image.NewRGBA(image.Rect(0, 0, 2000, 1000))
	for y := 0; y < 1000; y++ {
		for x := 0; x < 2000; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 120, G: 180, B: 240, A: 255})
		}
	}
	f, err := os.Create(imgPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	got := InlineImageURL(imgPath, 640)
	if !strings.HasPrefix(got, "data:image/jpeg;base64,") {
		t.Fatalf("expected JPEG data URI, got prefix %q", got[:min(40, len(got))])
	}

	// Passthrough for existing data/http URLs
	if u := InlineImageURL("https://example.com/a.jpg", 640); u != "https://example.com/a.jpg" {
		t.Fatalf("unexpected remote url rewrite: %q", u)
	}
	if u := InlineImageURL("data:image/png;base64,AAAA", 640); u != "data:image/png;base64,AAAA" {
		t.Fatalf("unexpected data url rewrite: %q", u)
	}

	// Verify buildWireMessages inlines for vision providers and degrades for text-only providers.
	msgs := []Message{{
		Role: "user",
		Content: []ContentPart{
			{Type: "text", Text: "看看这张图"},
			{Type: "image_url", ImageURL: &ImageURL{URL: imgPath}},
		},
	}}
	visWire := buildWireMessages("sys", msgs, true)
	parts, ok := visWire[1].Content.([]ContentPart)
	if !ok || len(parts) != 2 || !strings.HasPrefix(parts[1].ImageURL.URL, "data:image/jpeg;base64,") {
		t.Fatalf("expected inlined vision image part, got %#v", visWire[1].Content)
	}
	txtWire := buildWireMessages("sys", msgs, false)
	s, ok := txtWire[1].Content.(string)
	if !ok || !strings.Contains(s, "不支持原生识图") {
		t.Fatalf("expected text degradation, got %#v", txtWire[1].Content)
	}
}
