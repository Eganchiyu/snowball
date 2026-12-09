package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"snowball/internal/config"
	"snowball/internal/core"
)

func TestHTTPMCPDeferredRegistrationAndImageResult(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req rpcRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "sess-1")

		var result any
		switch req.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2024-11-05"}
		case "tools/list":
			result = map[string]any{
				"tools": []map[string]any{
					{
						"name":        "snap_screen",
						"description": "截取页面截图",
						"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
					},
					{
						"name":        "danger_tool",
						"description": "应被黑名单过滤",
					},
				},
			}
		case "tools/call":
			result = map[string]any{
				"content": []map[string]any{
					{"type": "text", "text": "已打开目标页面"},
					{"type": "image", "data": "QUFBQQ==", "mimeType": "image/png"},
				},
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result":  result,
		})
	}))
	defer srv.Close()

	client, err := Connect(context.Background(), config.MCPServerConfig{
		Name:    "browser",
		Summary: "控制宿主机 Chrome 浏览器",
		URL:     srv.URL,
		Deny:    []string{"danger_tool"},
		Eager:   false,
	})
	if err != nil {
		t.Fatalf("Connect HTTP MCP: %v", err)
	}
	defer client.Close()

	reg := core.NewToolRegistry()
	n, err := client.RegisterTools(context.Background(), reg)
	if err != nil || n != 1 {
		t.Fatalf("expected 1 allowed tool registered, got n=%d err=%v", n, err)
	}

	// Deferred by default: 0 schemas when no groups loaded.
	if defs := reg.DefinitionsFor(nil, nil); len(defs) != 0 {
		t.Fatalf("expected 0 eager defs for deferred MCP, got %d", len(defs))
	}
	// Visible once "browser" group is loaded via load_tools.
	defs := reg.DefinitionsFor(map[string]bool{"browser": true}, nil)
	if len(defs) != 1 || defs[0].Function.Name != "mcp_browser_snap_screen" {
		t.Fatalf("unexpected loaded defs: %+v", defs)
	}

	res := reg.Execute(context.Background(), &core.TurnContext{}, "mcp_browser_snap_screen", json.RawMessage(`{}`), nil)
	if res.IsError || !strings.Contains(res.Output, "已打开目标页面") || len(res.ImagePaths) != 1 {
		t.Fatalf("unexpected MCP call result: %+v", res)
	}
}
