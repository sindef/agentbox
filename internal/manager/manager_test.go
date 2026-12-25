package manager

import (
	"bufio"
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"agentbox/internal/config"
	"agentbox/internal/crypto"
	"agentbox/internal/docker"
	"agentbox/internal/proxy"
	"agentbox/internal/runner"
	"agentbox/internal/store"
)

func TestParseWakeSpec(t *testing.T) {
	now := time.Date(2026, 12, 25, 10, 15, 0, 0, time.UTC)
	got, err := ParseWakeSpec(now, "30m")
	if err != nil || !got.Equal(now.Add(30*time.Minute)) {
		t.Fatalf("30m = %v err=%v", got, err)
	}
	got, err = ParseWakeSpec(now, "2d")
	if err != nil || !got.Equal(now.Add(48*time.Hour)) {
		t.Fatalf("2d = %v err=%v", got, err)
	}
	got, err = ParseWakeSpec(now, "0 12 * * *")
	want := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	if err != nil || !got.Equal(want) {
		t.Fatalf("cron = %v want %v err=%v", got, want, err)
	}
	got, err = ParseWakeSpec(now, "*/20 * * * *")
	want = time.Date(2026, 12, 25, 10, 20, 0, 0, time.UTC)
	if err != nil || !got.Equal(want) {
		t.Fatalf("step cron = %v want %v err=%v", got, want, err)
	}
	if _, err := ParseWakeSpec(now, "invalid"); err == nil {
		t.Fatal("expected error for invalid spec")
	}
}

type mockBackend struct {
	mu      sync.Mutex
	onIter  func(ctx context.Context, iter int, prompt string, emit func(string, string)) error
	running bool
	iters   int
	prompts []string
}

func (m *mockBackend) EnsureNetwork(context.Context, string) error                          { return nil }
func (m *mockBackend) EnsureImage(context.Context, string) error                            { return nil }
func (m *mockBackend) CreateVolume(context.Context, string, map[string]string) error        { return nil }
func (m *mockBackend) RemoveVolume(context.Context, string) error                           { return nil }
func (m *mockBackend) CreateContainer(context.Context, docker.ContainerSpec) (string, error) { return "cid-1", nil }
func (m *mockBackend) StartContainer(context.Context, string) error                         { m.running = true; return nil }
func (m *mockBackend) StopContainer(context.Context, string, int) error                     { m.running = false; return nil }
func (m *mockBackend) RemoveContainer(context.Context, string, bool) error                  { m.running = false; return nil }
func (m *mockBackend) ContainerRunning(context.Context, string) (bool, error)               { return m.running, nil }
func (m *mockBackend) CopyFiles(context.Context, string, map[string]docker.FileEntry) error { return nil }
func (m *mockBackend) WriteTmpfsFiles(context.Context, string, map[string]docker.FileEntry) error {
	return nil
}
func (m *mockBackend) ExecRun(context.Context, string, []string, string, []string) (string, string, int, error) {
	return "", "", 1, nil
}
func (m *mockBackend) ExecPTYStart(context.Context, string, []string, string, int, int) (string, net.Conn, *bufio.Reader, error) {
	return "", nil, nil, nil
}
func (m *mockBackend) ExecResize(context.Context, string, int, int) error                     { return nil }
func (m *mockBackend) Prepare(context.Context, string, string, runner.PrepareConfig) error    { return nil }
func (m *mockBackend) RunIteration(ctx context.Context, _, _ string, cfg runner.IterConfig, emit func(string, string)) error {
	m.mu.Lock()
	m.iters++
	m.prompts = append(m.prompts, cfg.Prompt)
	fn := m.onIter
	m.mu.Unlock()
	if fn != nil {
		return fn(ctx, cfg.Iteration, cfg.Prompt, emit)
	}
	return nil
}

func waitForStatus(t *testing.T, s *store.Store, id, want string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		g, err := s.GetGoal(id)
		if err == nil && g.Status == want {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	g, _ := s.GetGoal(id)
	t.Fatalf("goal %s status = %q, want %q", id, g.Status, want)
}

func TestManagerSleepWakeNudgeDone(t *testing.T) {
	dir := t.TempDir()
	v, err := crypto.Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(dir, v)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	cfg := config.Config{DataDir: dir, ProxyAddr: ":4000", ProxyHost: "agentbox", DockerNetwork: "net", AgentImage: "img"}
	mb := &mockBackend{}
	var mgr *Manager
	p := proxy.New(func(string) (string, bool) { return "", false }, nil, nil)
	mgr = NewWithBackend(cfg, s, mb, p)
	mgr.backoff = 20 * time.Millisecond
	defer mgr.Shutdown()

	mb.onIter = func(_ context.Context, iter int, prompt string, emit func(string, string)) error {
		switch iter {
		case 1:
			_, err := mgr.HandleSleep(currentGoalID(s), "1h", "waiting for webhook")
			return err
		case 2:
			if !strings.Contains(prompt, "webhook arrived") {
				t.Errorf("iter 2 missing wake message: %s", prompt)
			}
			return mgr.HandleDone(currentGoalID(s), "verified")
		case 3:
			if !strings.Contains(prompt, "follow up") {
				t.Errorf("iter 3 missing nudge message: %s", prompt)
			}
			return mgr.HandleDone(currentGoalID(s), "all done")
		}
		return nil
	}

	g, err := mgr.Launch(context.Background(), LaunchSpec{Prompt: "do thing"})
	if err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, s, g.ID, "sleeping")

	if err := mgr.HandleWake(g.ID, "webhook arrived"); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, s, g.ID, "done")

	if err := mgr.Nudge(g.ID, "follow up"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mb.mu.Lock()
		n := mb.iters
		mb.mu.Unlock()
		if n >= 3 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	waitForStatus(t, s, g.ID, "done")

	mb.mu.Lock()
	if mb.iters != 3 {
		t.Fatalf("iters = %d, want 3", mb.iters)
	}
	mb.mu.Unlock()
}

func currentGoalID(s *store.Store) string {
	gs, _ := s.ListGoals()
	if len(gs) == 0 {
		return ""
	}
	return gs[0].ID
}

func TestManagerTimeoutAndErrorBackoff(t *testing.T) {
	dir := t.TempDir()
	v, err := crypto.Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(dir, v)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	cfg := config.Config{
		DataDir:       dir,
		ProxyAddr:     ":4000",
		ProxyHost:     "agentbox",
		DockerNetwork: "net",
		AgentImage:    "img",
		IterTimeout:   60 * time.Millisecond,
	}
	mb := &mockBackend{}
	p := proxy.New(func(string) (string, bool) { return "", false }, nil, nil)
	mgr := NewWithBackend(cfg, s, mb, p)
	mgr.backoff = 25 * time.Millisecond
	mgr.maxBackoff = 120 * time.Millisecond
	defer mgr.Shutdown()

	var timestamps []time.Time
	var tmu sync.Mutex
	mb.onIter = func(ctx context.Context, iter int, _ string, _ func(string, string)) error {
		tmu.Lock()
		timestamps = append(timestamps, time.Now())
		tmu.Unlock()
		switch iter {
		case 1:
			<-ctx.Done()
			return ctx.Err()
		case 2, 3:
			return errors.New("boom")
		case 4:
			return mgr.HandleDone(currentGoalID(s), "recovered")
		}
		return nil
	}

	g, err := mgr.Launch(context.Background(), LaunchSpec{Prompt: "recover"})
	if err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, s, g.ID, "done")

	tmu.Lock()
	defer tmu.Unlock()
	if len(timestamps) != 4 {
		t.Fatalf("got %d iterations, want 4", len(timestamps))
	}
	gap23 := timestamps[2].Sub(timestamps[1])
	gap34 := timestamps[3].Sub(timestamps[2])
	if gap34 <= gap23 {
		t.Fatalf("expected exponential backoff: gap23=%v gap34=%v", gap23, gap34)
	}
}
