package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"snowball/internal/config"
	"snowball/internal/core"
	"snowball/internal/llm"
)

// Client speaks MCP JSON-RPC 2.0 over stdio subprocesses or Streamable HTTP endpoints.
type Client struct {
	cfg config.MCPServerConfig

	reqID atomic.Int64

	// stdio transport state
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
	ioMu   sync.Mutex

	// HTTP transport state
	httpClient *http.Client
	sessionID  string
}

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id,omitempty"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int64           `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

type remoteTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

// Connect starts (stdio) or probes (HTTP) an MCP server and runs the initialize handshake.
func Connect(ctx context.Context, cfg config.MCPServerConfig) (*Client, error) {
	c := &Client{
		cfg:        cfg,
		httpClient: &http.Client{Timeout: 60 * time.Second},
	}
	if strings.TrimSpace(cfg.URL) == "" {
		if strings.TrimSpace(cfg.Command) == "" {
			return nil, fmt.Errorf("mcp server %q requires either command or url", cfg.Name)
		}
		cmd := exec.Command(cfg.Command, cfg.Args...)
		cmd.Env = os.Environ()
		for k, v := range cfg.Env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		stdin, err := cmd.StdinPipe()
		if err != nil {
			return nil, err
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return nil, err
		}
		if err := cmd.Start(); err != nil {
			return nil, fmt.Errorf("start mcp %s: %w", cfg.Name, err)
		}
		c.cmd = cmd
		c.stdin = stdin
		c.stdout = bufio.NewReaderSize(stdout, 1024*1024)
	}

	initParams := map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "snowball", "version": "0.3.0"},
	}
	if _, err := c.call(ctx, "initialize", initParams); err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("mcp %s initialize: %w", cfg.Name, err)
	}
	_ = c.notify("notifications/initialized", map[string]any{})
	return c, nil
}

// Close shuts down a stdio MCP subprocess cleanly.
func (c *Client) Close() error {
	if c == nil || c.cmd == nil {
		return nil
	}
	if c.stdin != nil {
		_ = c.stdin.Close()
	}
	done := make(chan error, 1)
	go func() { done <- c.cmd.Wait() }()
	select {
	case err := <-done:
		return err
	case <-time.After(2 * time.Second):
		if c.cmd.Process != nil {
			_ = c.cmd.Process.Kill()
		}
		return <-done
	}
}

// RegisterTools discovers tools from the MCP server and registers them into reg
// as either an eager or lazy deferred tool group (prefixed with mcp_<server>_).
func (c *Client) RegisterTools(ctx context.Context, reg *core.ToolRegistry) (int, error) {
	raw, err := c.call(ctx, "tools/list", map[string]any{})
	if err != nil {
		return 0, err
	}
	var parsed struct {
		Tools []remoteTool `json:"tools"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return 0, err
	}

	allowSet := toSet(c.cfg.Allow)
	denySet := toSet(c.cfg.Deny)
	prefix := "mcp_" + sanitizeName(c.cfg.Name) + "_"
	groupName := sanitizeName(c.cfg.Name)
	summary := strings.TrimSpace(c.cfg.Summary)
	if summary == "" {
		summary = fmt.Sprintf("外部 MCP 扩展工具组（%d 个工具）", len(parsed.Tools))
	}

	count := 0
	for _, rt := range parsed.Tools {
		if len(allowSet) > 0 && !allowSet[rt.Name] {
			continue
		}
		if denySet[rt.Name] {
			continue
		}
		schema := rt.InputSchema
		if schema == nil {
			schema = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		bridge := &mcpToolAdapter{
			client:     c,
			remoteName: rt.Name,
			def: llm.ToolDefinition{
				Type: "function",
				Function: llm.FunctionDefinition{
					Name:        prefix + sanitizeName(rt.Name),
					Description: rt.Description,
					Parameters:  schema,
				},
			},
		}
		if c.cfg.Eager {
			reg.Register(bridge)
		} else {
			reg.RegisterDeferred(groupName, summary, bridge)
		}
		count++
	}
	return count, nil
}

func (c *Client) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.reqID.Add(1)
	req := rpcRequest{JSONRPC: "2.0", ID: id, Method: method, Params: params}
	if strings.TrimSpace(c.cfg.URL) != "" {
		return c.callHTTP(ctx, req)
	}
	return c.callStdio(ctx, req)
}

func (c *Client) notify(method string, params any) error {
	req := rpcRequest{JSONRPC: "2.0", Method: method, Params: params}
	if strings.TrimSpace(c.cfg.URL) != "" {
		return nil
	}
	c.ioMu.Lock()
	defer c.ioMu.Unlock()
	raw, err := json.Marshal(req)
	if err != nil {
		return err
	}
	_, err = c.stdin.Write(append(raw, '\n'))
	return err
}

func (c *Client) callStdio(ctx context.Context, req rpcRequest) (json.RawMessage, error) {
	c.ioMu.Lock()
	defer c.ioMu.Unlock()

	raw, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	if _, err := c.stdin.Write(append(raw, '\n')); err != nil {
		return nil, err
	}

	type lineRes struct {
		line []byte
		err  error
	}
	for {
		ch := make(chan lineRes, 1)
		go func() {
			b, rerr := c.stdout.ReadBytes('\n')
			ch <- lineRes{line: b, err: rerr}
		}()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case r := <-ch:
			if r.err != nil {
				return nil, r.err
			}
			trimmed := bytes.TrimSpace(r.line)
			if len(trimmed) == 0 {
				continue
			}
			var resp rpcResponse
			if err := json.Unmarshal(trimmed, &resp); err != nil {
				continue
			}
			if resp.ID != req.ID {
				continue // skip notifications or unmatched frames
			}
			if resp.Error != nil {
				return nil, fmt.Errorf("mcp error %d: %s", resp.Error.Code, resp.Error.Message)
			}
			return resp.Result, nil
		}
	}
}

func (c *Client) callHTTP(ctx context.Context, req rpcRequest) (json.RawMessage, error) {
	raw, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.URL, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json, text/event-stream")
	if c.sessionID != "" {
		httpReq.Header.Set("Mcp-Session-Id", c.sessionID)
	}
	for k, v := range c.cfg.Headers {
		httpReq.Header.Set(k, v)
	}
	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
		c.sessionID = sid
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("mcp http %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var rpcResp rpcResponse
	if err := json.NewDecoder(resp.Body).Decode(&rpcResp); err != nil {
		return nil, err
	}
	if rpcResp.Error != nil {
		return nil, fmt.Errorf("mcp error %d: %s", rpcResp.Error.Code, rpcResp.Error.Message)
	}
	return rpcResp.Result, nil
}

type mcpToolAdapter struct {
	client     *Client
	remoteName string
	def        llm.ToolDefinition
}

func (*mcpToolAdapter) ConcurrentSafe() bool { return false }

func (m *mcpToolAdapter) Definition() llm.ToolDefinition { return m.def }

func (m *mcpToolAdapter) Execute(ctx context.Context, _ *core.TurnContext, rawArgs json.RawMessage) core.ToolResult {
	args := map[string]any{}
	if len(rawArgs) > 0 {
		_ = json.Unmarshal(rawArgs, &args)
	}
	resRaw, err := m.client.call(ctx, "tools/call", map[string]any{
		"name":      m.remoteName,
		"arguments": args,
	})
	if err != nil {
		return core.ToolResult{Output: "MCP 调用失败: " + err.Error(), IsError: true}
	}
	var parsed struct {
		IsError bool `json:"isError"`
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Data     string `json:"data"`
			MimeType string `json:"mimeType"`
		} `json:"content"`
	}
	if err := json.Unmarshal(resRaw, &parsed); err != nil {
		return core.ToolResult{Output: string(resRaw)}
	}
	var texts []string
	var imgs []string
	for _, block := range parsed.Content {
		switch block.Type {
		case "text":
			if s := strings.TrimSpace(block.Text); s != "" {
				texts = append(texts, s)
			}
		case "image":
			if block.Data != "" {
				mime := block.MimeType
				if mime == "" {
					mime = "image/png"
				}
				imgs = append(imgs, fmt.Sprintf("data:%s;base64,%s", mime, block.Data))
			}
		}
	}
	out := strings.Join(texts, "\n")
	if out == "" && len(imgs) > 0 {
		out = fmt.Sprintf("MCP 工具返回了 %d 张图片。", len(imgs))
	}
	return core.ToolResult{
		Output:     out,
		ImagePaths: imgs,
		IsError:    parsed.IsError,
	}
}

func sanitizeName(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return strings.Trim(b.String(), "_")
}

func toSet(items []string) map[string]bool {
	out := make(map[string]bool, len(items))
	for _, x := range items {
		if s := strings.TrimSpace(x); s != "" {
			out[s] = true
		}
	}
	return out
}
