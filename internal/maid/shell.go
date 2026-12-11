package maid

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	ptyRingMaxBytes    = 512 * 1024
	defaultBashTimeout = 120 * time.Second
	maxBashTimeout     = 600 * time.Second
)

// ptySession wraps one live interactive bash PTY with a bounded ring scrollback buffer
// and full process-group signal / teardown control.
type ptySession struct {
	id        string
	name      string
	initialWD string

	master *os.File
	cmd    *exec.Cmd
	pid    int

	mu        sync.Mutex
	buf       []byte
	dropped   int64 // total bytes evicted from the front of the ring buffer
	cursor    int64 // absolute byte offset consumed by terminal_read
	closed    bool
	exitCode  int
	exitErr   error
	exited    bool
	notifyCh  chan struct{}
	createdAt time.Time
}

func startPTYSession(id, name, workdir string, env []string) (*ptySession, error) {
	master, slave, err := openPTY(40, 160)
	if err != nil {
		return nil, err
	}

	shellBin := "/bin/bash"
	if _, statErr := os.Stat(shellBin); statErr != nil {
		shellBin = "/bin/sh"
	}
	cmd := exec.Command(shellBin, "--norc", "--noprofile")
	if strings.TrimSpace(workdir) != "" {
		_ = os.MkdirAll(workdir, 0o755)
		cmd.Dir = workdir
	}
	baseEnv := env
	if len(baseEnv) == 0 {
		baseEnv = os.Environ()
	}
	baseEnv = sanitizeHostEnv(enrichHostPath(baseEnv))
	cmd.Env = append(baseEnv,
		"TERM=dumb",
		"PAGER=cat",
		"GIT_PAGER=cat",
		"NO_COLOR=1",
		"PS1=",
		"PS2=",
		"PROMPT_COMMAND=",
	)
	cmd.Stdin = slave
	cmd.Stdout = slave
	cmd.Stderr = slave
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setsid:  true,
		Setctty: true,
		Ctty:    0,
	}

	if err := cmd.Start(); err != nil {
		_ = master.Close()
		_ = slave.Close()
		return nil, fmt.Errorf("start pty bash: %w", err)
	}
	// Parent closes slave fd immediately so EOF fires cleanly when child exits.
	_ = slave.Close()

	s := &ptySession{
		id:        id,
		name:      name,
		initialWD: workdir,
		master:    master,
		cmd:       cmd,
		pid:       cmd.Process.Pid,
		notifyCh:  make(chan struct{}, 1),
		createdAt: time.Now(),
	}

	go s.readLoop()
	go s.waitLoop()

	// Disable PTY echo so injected commands do not echo back into captured stdout.
	_, _ = s.Write([]byte("stty -echo 2>/dev/null; export PS1='' PS2='' PROMPT_COMMAND=''; set +o history 2>/dev/null\n"))
	return s, nil
}

func (s *ptySession) readLoop() {
	tmp := make([]byte, 8192)
	for {
		n, err := s.master.Read(tmp)
		if n > 0 {
			s.mu.Lock()
			s.buf = append(s.buf, tmp[:n]...)
			if len(s.buf) > ptyRingMaxBytes {
				evict := len(s.buf) - ptyRingMaxBytes
				s.buf = append([]byte(nil), s.buf[evict:]...)
				s.dropped += int64(evict)
			}
			select {
			case s.notifyCh <- struct{}{}:
			default:
			}
			s.mu.Unlock()
		}
		if err != nil {
			if err != io.EOF {
				// Expected EIO on Linux PTY master when slave closes.
			}
			return
		}
	}
}

func (s *ptySession) waitLoop() {
	err := s.cmd.Wait()
	s.mu.Lock()
	s.exited = true
	s.exitErr = err
	if s.cmd.ProcessState != nil {
		s.exitCode = s.cmd.ProcessState.ExitCode()
	}
	select {
	case s.notifyCh <- struct{}{}:
	default:
	}
	s.mu.Unlock()
}

func (s *ptySession) Write(data []byte) (int, error) {
	s.mu.Lock()
	if s.closed || s.exited {
		s.mu.Unlock()
		return 0, fmt.Errorf("terminal session already closed")
	}
	m := s.master
	s.mu.Unlock()
	return m.Write(data)
}

func (s *ptySession) totalBytesLocked() int64 {
	return s.dropped + int64(len(s.buf))
}

func (s *ptySession) TotalBytes() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.totalBytesLocked()
}

func (s *ptySession) ReadFrom(absOffset int64) (chunk string, nextOffset int64, truncated bool, exited bool, exitCode int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	total := s.totalBytesLocked()
	if absOffset < s.dropped {
		truncated = true
		absOffset = s.dropped
	}
	if absOffset > total {
		absOffset = total
	}
	rel := int(absOffset - s.dropped)
	chunk = string(s.buf[rel:])
	return chunk, total, truncated, s.exited, s.exitCode
}

func (s *ptySession) ReadDelta() (chunk string, truncated bool, exited bool, exitCode int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	total := s.totalBytesLocked()
	off := s.cursor
	if off < s.dropped {
		truncated = true
		off = s.dropped
	}
	if off > total {
		off = total
	}
	rel := int(off - s.dropped)
	chunk = string(s.buf[rel:])
	s.cursor = total
	return chunk, truncated, s.exited, s.exitCode
}

func (s *ptySession) Signal(sig syscall.Signal) error {
	s.mu.Lock()
	pid := s.pid
	exited := s.exited
	s.mu.Unlock()
	if exited || pid <= 0 {
		return fmt.Errorf("terminal session already exited")
	}
	// Deliver signal to the entire process group of this PTY session.
	return syscall.Kill(-pid, sig)
}

func (s *ptySession) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	pid := s.pid
	m := s.master
	s.mu.Unlock()

	if pid > 0 {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}
	if m != nil {
		_ = m.Close()
	}
}

func (s *ptySession) IsAlive() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.closed && !s.exited
}

// PersistentBash provides a DSH-style persistent PTY bash session for one Maid job.
// State (cwd, exported env vars, conda/venv activations, functions) persists across calls.
type PersistentBash struct {
	mu      sync.Mutex
	workdir string
	tmpDir  string
	sess    *ptySession
	cwd     string
}

// NewPersistentBash creates a lazy persistent bash runner rooted at workdir.
func NewPersistentBash(workdir, tmpDir string) *PersistentBash {
	return &PersistentBash{
		workdir: workdir,
		tmpDir:  tmpDir,
		cwd:     workdir,
	}
}

func (b *PersistentBash) ensureSessionLocked() error {
	if b.sess != nil && b.sess.IsAlive() {
		return nil
	}
	if b.sess != nil {
		b.sess.Close()
		b.sess = nil
	}
	sess, err := startPTYSession("main", "persistent-bash", b.workdir, nil)
	if err != nil {
		return err
	}
	b.sess = sess
	b.cwd = b.workdir
	// Sync shell readiness using a quick sentinel probe so stty -echo finishes cleanly.
	readyTok := randomHex(6)
	readyMarker := "__MIO_READY_" + readyTok + "__"
	startOff := sess.TotalBytes()
	_, _ = sess.Write([]byte(fmt.Sprintf("printf '\\n%s\\n'\n", readyMarker)))
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		chunk, _, _, exited, _ := sess.ReadFrom(startOff)
		if strings.Contains(chunk, readyMarker) || exited {
			break
		}
		select {
		case <-sess.notifyCh:
		case <-time.After(40 * time.Millisecond):
		}
	}
	return nil
}

// BashResult holds structured execution output from one persistent bash invocation.
type BashResult struct {
	Output   string
	ExitCode int
	CWD      string
	TimedOut bool
	Reset    bool
}

// Exec executes command inside the persistent bash PTY by sourcing a one-shot temp script,
// guaranteeing 100% shell-escaping immunity for multiline scripts/heredocs while retaining
// cd/export/conda state across calls.
func (b *PersistentBash) Exec(ctx context.Context, command string, timeout time.Duration, resetBefore bool) (BashResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if resetBefore && b.sess != nil {
		b.sess.Close()
		b.sess = nil
	}
	if err := b.ensureSessionLocked(); err != nil {
		return BashResult{}, err
	}
	if timeout <= 0 {
		timeout = defaultBashTimeout
	}
	if timeout > maxBashTimeout {
		timeout = maxBashTimeout
	}

	if err := os.MkdirAll(b.tmpDir, 0o755); err != nil {
		return BashResult{}, fmt.Errorf("create shell tmp dir: %w", err)
	}
	tok := randomHex(8)
	scriptPath := filepath.Join(b.tmpDir, "cmd_"+tok+".sh")
	if err := os.WriteFile(scriptPath, []byte(command+"\n"), 0o600); err != nil {
		return BashResult{}, fmt.Errorf("write cmd script: %w", err)
	}
	defer os.Remove(scriptPath)

	beginMark := "__MIO_BEGIN_" + tok + "__"
	endPrefix := "__MIO_END_" + tok + ":"
	endRe := regexp.MustCompile(`__MIO_END_` + regexp.QuoteMeta(tok) + `:(-?\d+):([^\r\n]*)__`)

	startOff := b.sess.TotalBytes()
	// Source in current shell process so cd/export/conda persist across calls.
	wrapper := fmt.Sprintf(
		"printf '\\n%s\\n'; source %s; __mio_rc=$?; printf '\\n%s%%d:%%s__\\n' \"$__mio_rc\" \"$PWD\"\n",
		beginMark, shellQuote(scriptPath), endPrefix,
	)
	if _, err := b.sess.Write([]byte(wrapper)); err != nil {
		b.sess.Close()
		b.sess = nil
		return BashResult{Reset: true}, fmt.Errorf("write to persistent bash failed (shell reset): %w", err)
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	for {
		chunk, _, truncated, exited, exitCode := b.sess.ReadFrom(startOff)
		if loc := endRe.FindStringSubmatchIndex(chunk); loc != nil {
			rc, _ := strconv.Atoi(chunk[loc[2]:loc[3]])
			cwd := strings.TrimSpace(chunk[loc[4]:loc[5]])
			if cwd != "" {
				b.cwd = cwd
			}
			body := extractBetweenSentinel(chunk[:loc[0]], beginMark)
			if truncated {
				body = "[早期输出超出终端缓冲已裁剪]\n" + body
			}
			return BashResult{
				Output:   strings.TrimRight(StripANSI(body), "\n"),
				ExitCode: rc,
				CWD:      b.cwd,
			}, nil
		}
		if exited {
			body := extractBetweenSentinel(chunk, beginMark)
			b.sess.Close()
			b.sess = nil
			return BashResult{
				Output:   strings.TrimRight(StripANSI(body), "\n") + fmt.Sprintf("\n[shell 已退出: code=%d，下次调用将自动重启干净终端]", exitCode),
				ExitCode: exitCode,
				CWD:      b.workdir,
				Reset:    true,
			}, nil
		}

		select {
		case <-ctx.Done():
			b.sess.Close()
			b.sess = nil
			return BashResult{Reset: true}, ctx.Err()
		case <-timer.C:
			partial := extractBetweenSentinel(chunk, beginMark)
			// Reset indeterminate shell per DSH philosophy: a clean shell beats a hung half-known shell.
			b.sess.Close()
			b.sess = nil
			return BashResult{
				Output:   strings.TrimRight(StripANSI(partial), "\n"),
				ExitCode: -1,
				CWD:      b.workdir,
				TimedOut: true,
				Reset:    true,
			}, nil
		case <-b.sess.notifyCh:
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// Close tears down the persistent PTY process group cleanly.
func (b *PersistentBash) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.sess != nil {
		b.sess.Close()
		b.sess = nil
	}
}

// CurrentWD returns the latest tracked working directory of the persistent shell.
func (b *PersistentBash) CurrentWD() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.cwd
}

func extractBetweenSentinel(raw, beginMark string) string {
	idx := strings.Index(raw, beginMark)
	if idx < 0 {
		return raw
	}
	after := raw[idx+len(beginMark):]
	after = strings.TrimPrefix(after, "\r\n")
	after = strings.TrimPrefix(after, "\n")
	return after
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// enrichHostPath ensures common user toolchains (~/.local/go/bin, ~/.local/bin, ~/miniconda3/bin)
// are discoverable even when snowball runs under a minimal daemon PATH.
func enrichHostPath(env []string) []string {
	out := append([]string(nil), env...)
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return out
	}
	extras := []string{
		filepath.Join(home, ".local", "go", "bin"),
		filepath.Join(home, ".local", "bin"),
		filepath.Join(home, "miniconda3", "bin"),
	}
	pathIdx := -1
	curPath := ""
	for i, kv := range out {
		if strings.HasPrefix(kv, "PATH=") {
			pathIdx = i
			curPath = strings.TrimPrefix(kv, "PATH=")
			break
		}
	}
	parts := filepath.SplitList(curPath)
	seen := make(map[string]bool, len(parts))
	for _, p := range parts {
		seen[p] = true
	}
	for _, ex := range extras {
		if seen[ex] {
			continue
		}
		if st, serr := os.Stat(ex); serr == nil && st.IsDir() {
			parts = append(parts, ex)
			seen[ex] = true
		}
	}
	joined := "PATH=" + strings.Join(parts, string(os.PathListSeparator))
	if pathIdx >= 0 {
		out[pathIdx] = joined
	} else {
		out = append(out, joined)
	}
	return out
}

var caEnvKeys = map[string]bool{
	"CURL_CA_BUNDLE":      true,
	"SSL_CERT_FILE":       true,
	"SSL_CERT_DIR":        true,
	"REQUESTS_CA_BUNDLE":  true,
	"PIP_CERT":            true,
	"GIT_SSL_CAINFO":      true,
	"NODE_EXTRA_CA_CERTS": true,
}

// sanitizeHostEnv strips dangling CA bundle env vars (e.g. deleted sandbox /tmp/proxy_cert_*.pem)
// so curl, git, pip, python requests, and node work reliably inside Mio's persistent PTY.
func sanitizeHostEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		eq := strings.IndexByte(kv, '=')
		if eq > 0 {
			k := kv[:eq]
			v := strings.TrimSpace(kv[eq+1:])
			if caEnvKeys[k] && v != "" {
				if _, err := os.Stat(v); err != nil {
					continue
				}
			}
		}
		out = append(out, kv)
	}
	return out
}

// TerminalHub manages multiple named interactive/background PTY sessions per task
// (for REPLs, SSH, dev servers, long training commands, and real SIGINT delivery).
type TerminalHub struct {
	mu        sync.Mutex
	defaultWD string
	seq       int
	sessions  map[string]*ptySession
}

// NewTerminalHub constructs a multi-terminal PTY manager rooted at defaultWD.
func NewTerminalHub(defaultWD string) *TerminalHub {
	return &TerminalHub{
		defaultWD: defaultWD,
		sessions:  make(map[string]*ptySession),
	}
}

func (h *TerminalHub) Open(name, cwd string) (string, error) {
	h.mu.Lock()
	h.seq++
	id := fmt.Sprintf("t%d", h.seq)
	if strings.TrimSpace(name) == "" {
		name = "term-" + id
	}
	if strings.TrimSpace(cwd) == "" {
		cwd = h.defaultWD
	}
	h.mu.Unlock()

	sess, err := startPTYSession(id, name, cwd, nil)
	if err != nil {
		return "", err
	}
	// Let bash initialize stty -echo cleanly.
	time.Sleep(120 * time.Millisecond)
	_, _, _, _ = sess.ReadDelta()

	h.mu.Lock()
	h.sessions[id] = sess
	h.mu.Unlock()
	return fmt.Sprintf("已打开终端会话 %s (name=%s, pid=%d, cwd=%s)", id, name, sess.pid, cwd), nil
}

func (h *TerminalHub) Send(ctx context.Context, id, input string, pressEnter bool, waitMs int) (string, error) {
	sess, err := h.get(id)
	if err != nil {
		return "", err
	}
	payload := input
	if pressEnter && !strings.HasSuffix(payload, "\n") {
		payload += "\n"
	}
	if payload != "" {
		if _, err := sess.Write([]byte(payload)); err != nil {
			return "", err
		}
	}
	return h.waitAndRead(ctx, sess, waitMs), nil
}

func (h *TerminalHub) Read(ctx context.Context, id string, waitMs int) (string, error) {
	sess, err := h.get(id)
	if err != nil {
		return "", err
	}
	return h.waitAndRead(ctx, sess, waitMs), nil
}

func (h *TerminalHub) waitAndRead(ctx context.Context, sess *ptySession, waitMs int) string {
	if waitMs < 0 {
		waitMs = 0
	}
	if waitMs > 60000 {
		waitMs = 60000
	}
	if waitMs > 0 {
		deadline := time.NewTimer(time.Duration(waitMs) * time.Millisecond)
		idleQuiet := time.NewTimer(350 * time.Millisecond)
		defer deadline.Stop()
		defer idleQuiet.Stop()

		gotAny := false
		for {
			select {
			case <-ctx.Done():
				goto collect
			case <-deadline.C:
				goto collect
			case <-sess.notifyCh:
				gotAny = true
				if !sess.IsAlive() {
					goto collect
				}
				if !idleQuiet.Stop() {
					select {
					case <-idleQuiet.C:
					default:
					}
				}
				idleQuiet.Reset(350 * time.Millisecond)
			case <-idleQuiet.C:
				if gotAny || !sess.IsAlive() {
					goto collect
				}
				idleQuiet.Reset(250 * time.Millisecond)
			}
		}
	}

collect:
	chunk, truncated, exited, exitCode := sess.ReadDelta()
	var b bytes.Buffer
	if truncated {
		b.WriteString("[部分早期输出超出缓冲已裁剪]\n")
	}
	cleaned := strings.TrimRight(StripANSI(chunk), "\n")
	if cleaned != "" {
		b.WriteString(cleaned)
		b.WriteByte('\n')
	} else {
		b.WriteString("(暂无新输出)\n")
	}
	if exited {
		b.WriteString(fmt.Sprintf("[status: exited code=%d]", exitCode))
	} else {
		b.WriteString("[status: running]")
	}
	return b.String()
}

func (h *TerminalHub) Signal(id, sigName string) (string, error) {
	sess, err := h.get(id)
	if err != nil {
		return "", err
	}
	var sig syscall.Signal
	switch strings.ToUpper(strings.TrimSpace(sigName)) {
	case "", "SIGINT", "INT", "CTRL-C":
		sig = syscall.SIGINT
		sigName = "SIGINT"
	case "SIGTERM", "TERM":
		sig = syscall.SIGTERM
		sigName = "SIGTERM"
	case "SIGKILL", "KILL":
		sig = syscall.SIGKILL
		sigName = "SIGKILL"
	default:
		return "", fmt.Errorf("不支持的信号 %q（可用 SIGINT / SIGTERM / SIGKILL）", sigName)
	}
	if err := sess.Signal(sig); err != nil {
		return "", err
	}
	return fmt.Sprintf("已向终端 %s 进程组 (pgid=%d) 发送 %s", id, sess.pid, sigName), nil
}

func (h *TerminalHub) Close(id string) (string, error) {
	h.mu.Lock()
	sess, ok := h.sessions[id]
	if ok {
		delete(h.sessions, id)
	}
	h.mu.Unlock()
	if !ok {
		return "", fmt.Errorf("未找到终端会话 %q", id)
	}
	sess.Close()
	return fmt.Sprintf("已关闭终端会话 %s", id), nil
}

func (h *TerminalHub) List() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.sessions) == 0 {
		return "当前没有打开的额外交互终端会话。"
	}
	var lines []string
	for id, s := range h.sessions {
		st := "running"
		if !s.IsAlive() {
			st = "exited"
		}
		lines = append(lines, fmt.Sprintf("- %s [%s] name=%s pid=%d cwd=%s", id, st, s.name, s.pid, s.initialWD))
	}
	return strings.Join(lines, "\n")
}

func (h *TerminalHub) CloseAll() {
	h.mu.Lock()
	all := make([]*ptySession, 0, len(h.sessions))
	for _, s := range h.sessions {
		all = append(all, s)
	}
	h.sessions = make(map[string]*ptySession)
	h.mu.Unlock()
	for _, s := range all {
		s.Close()
	}
}

func (h *TerminalHub) get(id string) (*ptySession, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s, ok := h.sessions[strings.TrimSpace(id)]
	if !ok {
		return nil, fmt.Errorf("未找到终端会话 %q（可先用 terminal(action=\"list\") 查看或 open 新建）", id)
	}
	return s, nil
}
