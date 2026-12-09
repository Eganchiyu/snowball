package tools

import (
	"archive/zip"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"snowball/internal/config"
	"snowball/internal/core"
)

func newTestTurnContext(t *testing.T, cfg *config.Config) *core.TurnContext {
	t.Helper()
	if cfg == nil {
		cfg = config.Default()
	}
	eng := &core.Engine{Config: cfg}
	return &core.TurnContext{
		Engine:  eng,
		Channel: "qq:group:1057020972",
	}
}

func TestWebSearchTavilyAndBatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		q, _ := req["query"].(string)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"answer": "Summary for " + q,
			"results": []map[string]any{
				{"title": "Result " + q, "url": "https://example.com/" + q, "content": "Snippet about " + q},
			},
		})
	}))
	defer srv.Close()

	orig := tavilySearchURL
	tavilySearchURL = srv.URL
	defer func() { tavilySearchURL = orig }()

	cfg := config.Default()
	cfg.Web.TavilyAPIKey = "tvly-test-key"
	tc := newTestTurnContext(t, cfg)
	tool := &webSearchTool{}

	res := tool.Execute(context.Background(), tc, json.RawMessage(`{"query":"snowball"}`))
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.Output)
	}
	if !strings.Contains(res.Output, "【快速摘要】Summary for snowball") || !strings.Contains(res.Output, "https://example.com/snowball") {
		t.Fatalf("unexpected single search output: %s", res.Output)
	}

	resBatch := tool.Execute(context.Background(), tc, json.RawMessage(`{"queries":["alpha","beta"]}`))
	if resBatch.IsError {
		t.Fatalf("unexpected batch error: %s", resBatch.Output)
	}
	if !strings.Contains(resBatch.Output, "### 搜索：alpha") || !strings.Contains(resBatch.Output, "### 搜索：beta") {
		t.Fatalf("unexpected batch output: %s", resBatch.Output)
	}
}

func TestWebSearchFallbackToDDG(t *testing.T) {
	failTavily := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte("quota exceeded"))
	}))
	defer failTavily.Close()

	ddgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<html><body>
			<a class="result__a" href="https://duckduckgo.com/l/?uddg=https%3A%2F%2Fgo.dev%2F">Go Language</a>
			<a class="result__snippet">Build simple, secure, scalable systems with Go.</a>
		</body></html>`))
	}))
	defer ddgSrv.Close()

	origTavily, origDDG := tavilySearchURL, ddgHTMLBase
	tavilySearchURL, ddgHTMLBase = failTavily.URL, ddgSrv.URL
	defer func() { tavilySearchURL, ddgHTMLBase = origTavily, origDDG }()

	cfg := config.Default()
	cfg.Web.TavilyAPIKey = "tvly-test-key"
	tc := newTestTurnContext(t, cfg)

	res := (&webSearchTool{}).Execute(context.Background(), tc, json.RawMessage(`{"query":"golang"}`))
	if res.IsError {
		t.Fatalf("fallback should succeed, got error: %s", res.Output)
	}
	if !strings.Contains(res.Output, "Go Language") || !strings.Contains(res.Output, "https://go.dev/") {
		t.Fatalf("unexpected fallback output: %s", res.Output)
	}
}

func TestWebFetchHTMLAndPagination(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.URL.Path == "/spa" {
			_, _ = w.Write([]byte(`<html><body><div id="root"></div><script>window.__APP__=1;</script></body></html>`))
			return
		}
		_, _ = w.Write([]byte(`<!doctype html><html><head><style>body{color:red}</style></head>
		<body><h1>Yuki News</h1><p>First line &amp; details.</p><p>Second paragraph content here.</p><script>alert(1)</script></body></html>`))
	}))
	defer srv.Close()

	tc := newTestTurnContext(t, config.Default())
	tool := &webFetchTool{}

	args, _ := json.Marshal(map[string]any{"url": srv.URL + "/article", "max_chars": 25})
	res := tool.Execute(context.Background(), tc, args)
	if res.IsError {
		t.Fatalf("unexpected error: %s", res.Output)
	}
	if strings.Contains(res.Output, "alert(1)") || strings.Contains(res.Output, "color:red") {
		t.Fatalf("script/style leaked: %s", res.Output)
	}
	if !strings.Contains(res.Output, "Yuki News") || !strings.Contains(res.Output, "offset=25") {
		t.Fatalf("expected cleaned text + pagination hint, got: %s", res.Output)
	}

	argsSPA, _ := json.Marshal(map[string]any{"url": srv.URL + "/spa"})
	resSPA := tool.Execute(context.Background(), tc, argsSPA)
	if resSPA.IsError || !strings.Contains(resSPA.Output, "browser") {
		t.Fatalf("expected SPA browser hint, got: %s", resSPA.Output)
	}
}

func TestReadDocumentFormatsAndSecurity(t *testing.T) {
	tmp := t.TempDir()
	wsDir := filepath.Join(tmp, "workspace")
	seedDir := filepath.Join(tmp, "seed")
	_ = os.MkdirAll(filepath.Join(wsDir, "group_files"), 0o755)
	_ = os.MkdirAll(seedDir, 0o755)

	cfg := config.Default()
	cfg.SeedDir = seedDir
	cfg.Maid.WorkspaceDir = wsDir
	tc := newTestTurnContext(t, cfg)
	tool := &readDocumentTool{}

	// 1. DOCX with paragraph + table
	docxPath := filepath.Join(wsDir, "group_files", "notes.docx")
	writeTestZip(t, docxPath, map[string]string{
		"word/document.xml": `<?xml version="1.0" encoding="UTF-8"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:body>
    <w:p><w:r><w:t>Hello Yuki</w:t></w:r></w:p>
    <w:tbl><w:tr>
      <w:tc><w:p><w:r><w:t>ColA</w:t></w:r></w:p></w:tc>
      <w:tc><w:p><w:r><w:t>ColB</w:t></w:r></w:p></w:tc>
    </w:tr></w:tbl>
  </w:body>
</w:document>`,
	})
	resDocx := tool.Execute(context.Background(), tc, json.RawMessage(`{"path":"group_files/notes.docx"}`))
	if resDocx.IsError || !strings.Contains(resDocx.Output, "Hello Yuki") || !strings.Contains(resDocx.Output, "| ColA | ColB |") {
		t.Fatalf("docx parse mismatch: err=%v out=%s", resDocx.IsError, resDocx.Output)
	}

	// 2. XLSX with workbook sheet name + shared strings
	xlsxPath := filepath.Join(wsDir, "sheet.xlsx")
	writeTestZip(t, xlsxPath, map[string]string{
		"xl/workbook.xml":      `<workbook><sheets><sheet name="预算表"/></sheets></workbook>`,
		"xl/sharedStrings.xml": `<sst><si><t>项目</t></si><si><t>预算</t></si></sst>`,
		"xl/worksheets/sheet1.xml": `<worksheet><sheetData>
			<row><c t="s"><v>0</v></c><c t="s"><v>1</v></c></row>
			<row><c t="inlineStr"><is><t>零食</t></is></c><c><v>120</v></c></row>
		</sheetData></worksheet>`,
	})
	resXlsx := tool.Execute(context.Background(), tc, json.RawMessage(`{"path":"sheet.xlsx"}`))
	if resXlsx.IsError || !strings.Contains(resXlsx.Output, "预算表") || !strings.Contains(resXlsx.Output, "零食\t120") {
		t.Fatalf("xlsx parse mismatch: err=%v out=%s", resXlsx.IsError, resXlsx.Output)
	}

	// 3. PPTX with start_page / end_page
	pptxPath := filepath.Join(wsDir, "deck.pptx")
	writeTestZip(t, pptxPath, map[string]string{
		"ppt/slides/slide1.xml": `<p:sld xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"><a:p><a:t>Slide One</a:t></a:p></p:sld>`,
		"ppt/slides/slide2.xml": `<p:sld xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"><a:p><a:t>Slide Two</a:t></a:p></p:sld>`,
		"ppt/slides/slide3.xml": `<p:sld xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"><a:p><a:t>Slide Three</a:t></a:p></p:sld>`,
	})
	resPptx := tool.Execute(context.Background(), tc, json.RawMessage(`{"path":"deck.pptx","start_page":2,"end_page":2}`))
	if resPptx.IsError || !strings.Contains(resPptx.Output, "Slide Two") || strings.Contains(resPptx.Output, "Slide One") {
		t.Fatalf("pptx parse mismatch: err=%v out=%s", resPptx.IsError, resPptx.Output)
	}

	// 4. Secret file blocked
	secretPath := filepath.Join(tmp, "config.yaml")
	_ = os.WriteFile(secretPath, []byte("api_key: secret"), 0o644)
	argsSec, _ := json.Marshal(map[string]any{"path": secretPath})
	resSec := tool.Execute(context.Background(), tc, argsSec)
	if !resSec.IsError {
		t.Fatalf("expected config.yaml to be blocked, got: %s", resSec.Output)
	}

	// 5. Binary file rejected
	binPath := filepath.Join(wsDir, "blob.bin")
	_ = os.WriteFile(binPath, []byte{0x00, 0x01, 0x02, 0x03}, 0o644)
	resBin := tool.Execute(context.Background(), tc, json.RawMessage(`{"path":"blob.bin"}`))
	if !resBin.IsError {
		t.Fatalf("expected binary file rejection, got: %s", resBin.Output)
	}

	// 6. PDF extraction via pdftotext (if installed on host)
	if _, err := exec.LookPath("pdftotext"); err == nil {
		pdfPath := filepath.Join(wsDir, "sample.pdf")
		_ = os.WriteFile(pdfPath, minimalSamplePDF(), 0o644)
		resPDF := tool.Execute(context.Background(), tc, json.RawMessage(`{"path":"sample.pdf"}`))
		if resPDF.IsError || !strings.Contains(resPDF.Output, "Hello Snowball PDF") {
			t.Fatalf("pdf parse mismatch: err=%v out=%s", resPDF.IsError, resPDF.Output)
		}
	}
}

func writeTestZip(t *testing.T, path string, files map[string]string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
}

func minimalSamplePDF() []byte {
	return []byte("%PDF-1.4\n" +
		"1 0 obj << /Type /Catalog /Pages 2 0 R >> endobj\n" +
		"2 0 obj << /Type /Pages /Kids [3 0 R] /Count 1 >> endobj\n" +
		"3 0 obj << /Type /Page /Parent 2 0 R /MediaBox [0 0 300 144] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >> endobj\n" +
		"4 0 obj << /Length 55 >> stream\nBT /F1 18 Tf 20 80 Td (Hello Snowball PDF) Tj ET\nendstream endobj\n" +
		"5 0 obj << /Type /Font /Subtype /Type1 /BaseFont /Helvetica >> endobj\n" +
		"xref\n0 6\n0000000000 65535 f \n0000000009 00000 n \n0000000058 00000 n \n0000000115 00000 n \n0000000241 00000 n \n0000000346 00000 n \n" +
		"trailer << /Size 6 /Root 1 0 R >>\nstartxref\n416\n%%EOF\n")
}
