package llm

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"net/http"
	"os"
	"strings"
)

const (
	defaultVisionMaxDim     = 1280
	defaultVisionQuality    = 82
	maxInlineImageBytes     = 15 * 1024 * 1024
	maxRawFallbackImageBytes = 512 * 1024
	maxInlineDataURIChars   = 900 * 1024
)

// InlineImageURL converts a local image file path into a compact data: URI so
// OpenAI-compatible vision providers (DeepSeek / Gemini / OpenAI) never receive
// unreachable local paths or oversized raw PNGs. Already-encoded data: URIs and
// remote http(s) URLs are returned unchanged (oversized raw data URIs are rejected).
func InlineImageURL(src string, maxDim int) string {
	src = strings.TrimSpace(src)
	if src == "" {
		return ""
	}
	if strings.HasPrefix(src, "data:") {
		if len(src) > maxInlineDataURIChars {
			return ""
		}
		return src
	}
	if strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://") {
		return src
	}
	if maxDim <= 0 {
		maxDim = defaultVisionMaxDim
	}

	info, err := os.Stat(src)
	if err != nil || info.IsDir() || info.Size() <= 0 || info.Size() > maxInlineImageBytes {
		return ""
	}
	raw, err := os.ReadFile(src)
	if err != nil || len(raw) == 0 {
		return ""
	}

	mime := http.DetectContentType(raw)
	if !strings.HasPrefix(mime, "image/") {
		return ""
	}

	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		// Formats not decoded by stdlib (e.g. WebP) only travel inline when compact;
		// never dump multi-megabyte raw base64 blobs into an LLM payload.
		if len(raw) > maxRawFallbackImageBytes {
			return ""
		}
		return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(raw)
	}

	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 {
		if len(raw) > maxRawFallbackImageBytes {
			return ""
		}
		return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(raw)
	}

	// Keep small JPEGs untouched to avoid generational recompression loss.
	if mime == "image/jpeg" && w <= maxDim && h <= maxDim && len(raw) <= 512*1024 {
		return "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(raw)
	}

	resized := img
	if w > maxDim || h > maxDim {
		var nw, nh int
		if w >= h {
			nw = maxDim
			nh = max(1, h*maxDim/w)
		} else {
			nh = maxDim
			nw = max(1, w*maxDim/h)
		}
		resized = scaleBilinear(img, nw, nh)
	} else {
		// Flatten alpha onto a white canvas before JPEG encoding.
		rgba := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.Draw(rgba, rgba.Bounds(), image.White, image.Point{}, draw.Src)
		draw.Draw(rgba, rgba.Bounds(), img, bounds.Min, draw.Over)
		resized = rgba
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, resized, &jpeg.Options{Quality: defaultVisionQuality}); err != nil {
		return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(raw)
	}
	return "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
}

// scaleBilinear performs fast pure-Go bilinear downscaling onto a white-backed RGBA canvas.
func scaleBilinear(src image.Image, dstW, dstH int) *image.RGBA {
	sb := src.Bounds()
	srcW, srcH := sb.Dx(), sb.Dy()
	rgbaSrc := image.NewRGBA(image.Rect(0, 0, srcW, srcH))
	draw.Draw(rgbaSrc, rgbaSrc.Bounds(), image.White, image.Point{}, draw.Src)
	draw.Draw(rgbaSrc, rgbaSrc.Bounds(), src, sb.Min, draw.Over)

	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	xRatio := float64(srcW) / float64(dstW)
	yRatio := float64(srcH) / float64(dstH)

	for y := 0; y < dstH; y++ {
		sy := (float64(y)+0.5)*yRatio - 0.5
		if sy < 0 {
			sy = 0
		}
		y0 := int(sy)
		y1 := min(y0+1, srcH-1)
		wy := sy - float64(y0)

		for x := 0; x < dstW; x++ {
			sx := (float64(x)+0.5)*xRatio - 0.5
			if sx < 0 {
				sx = 0
			}
			x0 := int(sx)
			x1 := min(x0+1, srcW-1)
			wx := sx - float64(x0)

			i00 := y0*rgbaSrc.Stride + x0*4
			i10 := y0*rgbaSrc.Stride + x1*4
			i01 := y1*rgbaSrc.Stride + x0*4
			i11 := y1*rgbaSrc.Stride + x1*4

			di := y*dst.Stride + x*4
			for c := 0; c < 3; c++ {
				top := float64(rgbaSrc.Pix[i00+c])*(1-wx) + float64(rgbaSrc.Pix[i10+c])*wx
				bot := float64(rgbaSrc.Pix[i01+c])*(1-wx) + float64(rgbaSrc.Pix[i11+c])*wx
				v := top*(1-wy) + bot*wy
				if v < 0 {
					v = 0
				} else if v > 255 {
					v = 255
				}
				dst.Pix[di+c] = uint8(v + 0.5)
			}
			dst.Pix[di+3] = 255
		}
	}
	return dst
}
