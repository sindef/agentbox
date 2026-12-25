package tui

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"agentbox/internal/config"
	"agentbox/internal/manager"
	"agentbox/internal/store"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/ssh"
	"github.com/charmbracelet/wish"
	"github.com/charmbracelet/wish/activeterm"
)

type sessionMux struct {
	mu      sync.Mutex
	target  io.Writer
	execID  string
	width   int
	height  int
	teaOut  io.Writer
	mgr     *manager.Manager
	closed  bool
}

func newSessionMux(teaIn io.Writer, teaOut io.Writer, mgr *manager.Manager, w, h int) *sessionMux {
	return &sessionMux{
		target: teaIn,
		teaOut: teaOut,
		mgr:    mgr,
		width:  w,
		height: h,
	}
}

func (m *sessionMux) setTarget(w io.Writer, execID string) {
	m.mu.Lock()
	m.target = w
	m.execID = execID
	m.mu.Unlock()
}

func (m *sessionMux) setSize(w, h int) {
	m.mu.Lock()
	m.width = w
	m.height = h
	execID := m.execID
	m.mu.Unlock()
	if execID != "" {
		_ = m.mgr.ResizeExec(context.Background(), execID, w, h)
	}
}

func (m *sessionMux) size() (int, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.width, m.height
}

func (m *sessionMux) pump(src io.Reader) {
	buf := make([]byte, 4096)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			m.mu.Lock()
			t := m.target
			m.mu.Unlock()
			if t != nil {
				_, _ = t.Write(buf[:n])
			}
		}
		if err != nil {
			return
		}
	}
}

type shellExec struct {
	mux    *sessionMux
	teaIn  io.Writer
	goalID string
	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer
}

func (e *shellExec) SetStdin(r io.Reader)  { e.stdin = r }
func (e *shellExec) SetStdout(w io.Writer) { e.stdout = w }
func (e *shellExec) SetStderr(w io.Writer) { e.stderr = w }

func (e *shellExec) Run() error {
	w, h := e.mux.size()
	execID, conn, br, err := e.mux.mgr.ExecShell(context.Background(), e.goalID, w, h)
	if err != nil {
		return err
	}
	e.mux.setTarget(conn, execID)
	defer func() {
		e.mux.setTarget(e.teaIn, "")
		_ = conn.Close()
	}()
	out := e.stdout
	if out == nil {
		out = e.mux.teaOut
	}
	_, _ = io.Copy(out, br)
	return nil
}

func NewSSHServer(cfg config.Config, s *store.Store, mgr *manager.Manager) (*ssh.Server, error) {
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, err
	}
	hostKey := filepath.Join(cfg.DataDir, "ssh_host_ed25519")
	if len(loadAuthorizedKeys(cfg)) == 0 {
		log.Printf("warning: no SSH authorized keys configured; all SSH logins will be rejected")
	}

	return wish.NewServer(
		wish.WithAddress(cfg.SSHAddr),
		wish.WithHostKeyPath(hostKey),
		wish.WithPublicKeyAuth(func(ctx ssh.Context, key ssh.PublicKey) bool {
			for _, allowed := range loadAuthorizedKeys(cfg) {
				if ssh.KeysEqual(key, allowed) {
					return true
				}
			}
			return false
		}),
		wish.WithMiddleware(
			func(next ssh.Handler) ssh.Handler {
				return func(sess ssh.Session) {
					ptyReq, winCh, ok := sess.Pty()
					if !ok {
						_, _ = fmt.Fprintln(sess, "PTY required")
						_ = sess.Exit(1)
						return
					}
					pr, pw := io.Pipe()
					mux := newSessionMux(pw, sess, mgr, ptyReq.Window.Width, ptyReq.Window.Height)
					go func() {
						mux.pump(sess)
						_ = pw.Close()
					}()
					model := NewApp(s, mgr, mux, pw, ptyReq.Window.Width, ptyReq.Window.Height)
					defer model.Close()
					prog := tea.NewProgram(
						model,
						tea.WithInput(pr),
						tea.WithOutput(sess),
						tea.WithAltScreen(),
					)
					done := make(chan struct{})
					go func() {
						defer close(done)
						for {
							select {
							case win, ok := <-winCh:
								if !ok {
									return
								}
								mux.setSize(win.Width, win.Height)
								prog.Send(tea.WindowSizeMsg{Width: win.Width, Height: win.Height})
							case <-sess.Context().Done():
								prog.Quit()
								return
							}
						}
					}()
					if _, err := prog.Run(); err != nil {
						log.Printf("tui session error: %v", err)
					}
					_ = pr.Close()
					_ = next
				}
			},
			activeterm.Middleware(),
		),
	)
}

func loadAuthorizedKeys(cfg config.Config) []ssh.PublicKey {
	var raw strings.Builder
	if strings.TrimSpace(cfg.SSHAuthorizedKeys) != "" {
		raw.WriteString(cfg.SSHAuthorizedKeys)
		raw.WriteByte('\n')
	}
	if cfg.SSHAuthorizedKeysFile != "" {
		if b, err := os.ReadFile(cfg.SSHAuthorizedKeysFile); err == nil {
			raw.Write(b)
			raw.WriteByte('\n')
		}
	}
	var keys []ssh.PublicKey
	data := []byte(raw.String())
	for len(data) > 0 {
		k, _, _, rest, err := ssh.ParseAuthorizedKey(data)
		if err != nil {
			idx := strings.IndexByte(string(data), '\n')
			if idx < 0 {
				break
			}
			data = data[idx+1:]
			continue
		}
		keys = append(keys, k)
		data = rest
	}
	return keys
}
