package manager

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"agentbox/internal/config"
	"agentbox/internal/docker"
	"agentbox/internal/proxy"
	"agentbox/internal/runner"
	"agentbox/internal/store"
)

type Backend interface {
	EnsureNetwork(ctx context.Context, name string) error
	EnsureImage(ctx context.Context, image string) error
	CreateVolume(ctx context.Context, name string, labels map[string]string) error
	RemoveVolume(ctx context.Context, name string) error
	CreateContainer(ctx context.Context, spec docker.ContainerSpec) (string, error)
	StartContainer(ctx context.Context, id string) error
	StopContainer(ctx context.Context, id string, timeoutSec int) error
	RemoveContainer(ctx context.Context, id string, force bool) error
	ContainerRunning(ctx context.Context, id string) (bool, error)
	CopyFiles(ctx context.Context, containerID string, files map[string]docker.FileEntry) error
	WriteTmpfsFiles(ctx context.Context, containerID string, files map[string]docker.FileEntry) error
	ExecRun(ctx context.Context, containerID string, cmd []string, workdir string, env []string) (stdout, stderr string, exitCode int, err error)
	ExecPTYStart(ctx context.Context, containerID string, cmd []string, workdir string, w, h int) (string, net.Conn, *bufio.Reader, error)
	ExecResize(ctx context.Context, execID string, w, h int) error
	Prepare(ctx context.Context, runnerName, containerID string, cfg runner.PrepareConfig) error
	RunIteration(ctx context.Context, runnerName, containerID string, cfg runner.IterConfig, emit func(kind, text string)) error
}

type dockerBackend struct {
	client *docker.Client
}

func (b *dockerBackend) EnsureNetwork(ctx context.Context, name string) error {
	return b.client.EnsureNetwork(ctx, name)
}

func (b *dockerBackend) EnsureImage(ctx context.Context, image string) error {
	ok, err := b.client.ImageExists(ctx, image)
	if err != nil {
		return err
	}
	if ok {
		return nil
	}
	return b.client.PullImage(ctx, image)
}

func (b *dockerBackend) CreateVolume(ctx context.Context, name string, labels map[string]string) error {
	return b.client.CreateVolume(ctx, name, labels)
}

func (b *dockerBackend) RemoveVolume(ctx context.Context, name string) error {
	return b.client.RemoveVolume(ctx, name)
}

func (b *dockerBackend) CreateContainer(ctx context.Context, spec docker.ContainerSpec) (string, error) {
	return b.client.CreateContainer(ctx, spec)
}

func (b *dockerBackend) StartContainer(ctx context.Context, id string) error {
	return b.client.StartContainer(ctx, id)
}

func (b *dockerBackend) StopContainer(ctx context.Context, id string, timeoutSec int) error {
	return b.client.StopContainer(ctx, id, timeoutSec)
}

func (b *dockerBackend) RemoveContainer(ctx context.Context, id string, force bool) error {
	return b.client.RemoveContainer(ctx, id, force)
}

func (b *dockerBackend) ContainerRunning(ctx context.Context, id string) (bool, error) {
	return b.client.ContainerRunning(ctx, id)
}

func (b *dockerBackend) CopyFiles(ctx context.Context, containerID string, files map[string]docker.FileEntry) error {
	return b.client.CopyFiles(ctx, containerID, files)
}

func (b *dockerBackend) WriteTmpfsFiles(ctx context.Context, containerID string, files map[string]docker.FileEntry) error {
	return b.client.WriteTmpfsFiles(ctx, containerID, files)
}

func (b *dockerBackend) ExecRun(ctx context.Context, containerID string, cmd []string, workdir string, env []string) (string, string, int, error) {
	return b.client.ExecRun(ctx, containerID, cmd, workdir, env)
}

func (b *dockerBackend) ExecPTYStart(ctx context.Context, containerID string, cmd []string, workdir string, w, h int) (string, net.Conn, *bufio.Reader, error) {
	return b.client.ExecPTYStart(ctx, containerID, cmd, workdir, w, h)
}

func (b *dockerBackend) ExecResize(ctx context.Context, execID string, w, h int) error {
	return b.client.ExecResize(ctx, execID, w, h)
}

func (b *dockerBackend) Prepare(ctx context.Context, runnerName, containerID string, cfg runner.PrepareConfig) error {
	return runner.Lookup(runnerName).Prepare(ctx, b.client, containerID, cfg)
}

func (b *dockerBackend) RunIteration(ctx context.Context, runnerName, containerID string, cfg runner.IterConfig, emit func(kind, text string)) error {
	return runner.Lookup(runnerName).RunIteration(ctx, b.client, containerID, cfg, emit)
}

type LaunchSpec struct {
	Title        string
	Prompt       string
	Model        string
	Runner       string
	RunnerImage  string
	RunnerCmd    string
	LoopMode     string
	MaxIters     int
	ProfileIDs   []string
	AdhocEnv     string
	AdhocContext string
}

type Event struct {
	GoalID string
	Kind   string
	Text   string
	TS     time.Time
}

type goalLoop struct {
	mu             sync.Mutex
	goal           store.Goal
	running        bool
	paused         bool
	stopped        bool
	sleepRequested bool
	sleepUntil     time.Time
	sleepReason    string
	doneRequested  bool
	doneSummary    string
	pendingMsgs    []string
	iterCancel     context.CancelFunc
	loopCancel     context.CancelFunc
	notify         chan struct{}
	ctxFiles       []string
}

func (l *goalLoop) ping() {
	select {
	case l.notify <- struct{}{}:
	default:
	}
}

type Manager struct {
	cfg        config.Config
	store      *store.Store
	backend    Backend
	proxy      *proxy.Proxy
	backoff    time.Duration
	maxBackoff time.Duration

	mu    sync.Mutex
	loops map[string]*goalLoop
	subs  map[chan Event]struct{}
}

func New(cfg config.Config, s *store.Store, d *docker.Client, p *proxy.Proxy) *Manager {
	return NewWithBackend(cfg, s, &dockerBackend{client: d}, p)
}

func NewWithBackend(cfg config.Config, s *store.Store, b Backend, p *proxy.Proxy) *Manager {
	return &Manager{
		cfg:        cfg,
		store:      s,
		backend:    b,
		proxy:      p,
		backoff:    3 * time.Second,
		maxBackoff: 5 * time.Minute,
		loops:      make(map[string]*goalLoop),
		subs:       make(map[chan Event]struct{}),
	}
}

func (m *Manager) Subscribe() (chan Event, func()) {
	ch := make(chan Event, 128)
	m.mu.Lock()
	m.subs[ch] = struct{}{}
	m.mu.Unlock()
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			m.mu.Lock()
			delete(m.subs, ch)
			m.mu.Unlock()
			close(ch)
		})
	}
}

func (m *Manager) publish(ev Event) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for ch := range m.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

func (m *Manager) emit(goalID, kind, text string) {
	ev, err := m.store.AppendEvent(goalID, kind, text)
	if err != nil {
		m.publish(Event{GoalID: goalID, Kind: kind, Text: text, TS: time.Now()})
		return
	}
	m.publish(Event{GoalID: goalID, Kind: kind, Text: text, TS: ev.TS})
}

func (m *Manager) Reconcile(ctx context.Context) error {
	_ = m.backend.EnsureNetwork(ctx, m.cfg.DockerNetwork)
	goals, err := m.store.ListGoals()
	if err != nil {
		return err
	}
	for _, g := range goals {
		if g.Status != "running" && g.Status != "sleeping" && g.Status != "starting" {
			continue
		}
		ok, err := m.backend.ContainerRunning(ctx, g.ContainerID)
		if err != nil || !ok {
			_ = m.store.UpdateGoalState(g.ID, "stopped", "container not running after restart", time.Time{}, g.Iteration)
			continue
		}
		tok := randHex(24)
		m.proxy.Register(g.ID, tok)
		if err := m.writeRuntimeEnv(ctx, g, tok); err != nil {
			_ = m.store.UpdateGoalState(g.ID, "error", err.Error(), time.Time{}, g.Iteration)
			continue
		}
		_ = m.backend.Prepare(ctx, g.Runner, g.ContainerID, runner.PrepareConfig{
			ProxyURL:  m.proxyURL(),
			GoalToken: tok,
			Model:     g.Model,
			LoopMode:  g.LoopMode,
			RunnerCmd: g.RunnerCmd,
		})
		l := m.ensureLoop(g)
		if g.Status == "sleeping" && g.WakeAt.After(time.Now()) {
			l.mu.Lock()
			l.sleepRequested = true
			l.sleepUntil = g.WakeAt
			l.sleepReason = g.StatusDetail
			l.mu.Unlock()
		}
		m.startLoop(l)
	}
	return nil
}

func (m *Manager) proxyURL() string {
	addr := m.cfg.ProxyAddr
	port := "4000"
	if i := strings.LastIndexByte(addr, ':'); i >= 0 && i+1 < len(addr) {
		port = addr[i+1:]
	}
	return "http://" + m.cfg.ProxyHost + ":" + port
}

func (m *Manager) writeRuntimeEnv(ctx context.Context, g store.Goal, tok string) error {
	pURL := m.proxyURL()
	envFile := fmt.Sprintf("export AGENTBOX_PROXY_URL=%q\nexport AGENTBOX_TOKEN=%q\nexport OPENAI_BASE_URL=%q\nexport OPENAI_API_KEY=%q\nexport ANTHROPIC_BASE_URL=%q\nexport ANTHROPIC_API_KEY=%q\n",
		pURL, tok, pURL+"/opencode/openai/v1", tok, pURL+"/opencode/anthropic/v1", tok)
	files := map[string]docker.FileEntry{
		"/run/agentbox/env": {Content: []byte(envFile), Mode: 0o600},
	}
	for _, pid := range g.ProfileIDs {
		p, err := m.store.GetProfile(pid)
		if err != nil {
			continue
		}
		if strings.TrimSpace(p.Context) != "" {
			name := safeFilename(p.Name) + ".txt"
			files["/run/agentbox/context/"+name] = docker.FileEntry{Content: []byte(p.Context), Mode: 0o600}
		}
	}
	if strings.TrimSpace(g.AdhocContext) != "" {
		files["/run/agentbox/context/adhoc.txt"] = docker.FileEntry{Content: []byte(g.AdhocContext), Mode: 0o600}
	}
	return m.backend.WriteTmpfsFiles(ctx, g.ContainerID, files)
}

func (m *Manager) Launch(ctx context.Context, spec LaunchSpec) (store.Goal, error) {
	if strings.TrimSpace(spec.Prompt) == "" {
		return store.Goal{}, fmt.Errorf("goal prompt required")
	}
	if spec.Runner == "" {
		spec.Runner = "opencode"
	}
	if spec.LoopMode == "" {
		spec.LoopMode = "fresh"
	}
	if spec.Model == "" {
		spec.Model = "opencode-anthropic/claude-sonnet-4-5"
	}
	if spec.Runner == "generic" && strings.TrimSpace(spec.RunnerCmd) == "" {
		return store.Goal{}, fmt.Errorf("runner command template required for generic runner")
	}
	title := strings.TrimSpace(spec.Title)
	if title == "" {
		title = strings.Split(strings.TrimSpace(spec.Prompt), "\n")[0]
		if len(title) > 64 {
			title = title[:64]
		}
	}
	image := strings.TrimSpace(spec.RunnerImage)
	if image == "" {
		image = m.cfg.AgentImage
	}

	id := "g-" + randHex(4)
	volName := "agentbox-ws-" + id
	tok := randHex(24)

	var envList []string
	var ctxFiles []string
	for _, pid := range spec.ProfileIDs {
		p, err := m.store.GetProfile(pid)
		if err != nil {
			continue
		}
		envList = append(envList, ParseEnvLines(p.Env)...)
		if strings.TrimSpace(p.Context) != "" {
			ctxFiles = append(ctxFiles, "/run/agentbox/context/"+safeFilename(p.Name)+".txt")
		}
	}
	envList = append(envList, ParseEnvLines(spec.AdhocEnv)...)
	if strings.TrimSpace(spec.AdhocContext) != "" {
		ctxFiles = append(ctxFiles, "/run/agentbox/context/adhoc.txt")
	}

	pURL := m.proxyURL()
	envList = append(envList,
		"TZ=UTC",
		"AGENTBOX_PROXY_URL="+pURL,
		"AGENTBOX_TOKEN="+tok,
		"OPENAI_BASE_URL="+pURL+"/opencode/openai/v1",
		"OPENAI_API_KEY="+tok,
		"ANTHROPIC_BASE_URL="+pURL+"/opencode/anthropic/v1",
		"ANTHROPIC_API_KEY="+tok,
		"GEMINI_API_KEY="+tok,
	)

	g := store.Goal{
		ID:           id,
		Title:        title,
		Prompt:       spec.Prompt,
		Model:        spec.Model,
		Runner:       spec.Runner,
		RunnerImage:  image,
		RunnerCmd:    spec.RunnerCmd,
		LoopMode:     spec.LoopMode,
		MaxIters:     spec.MaxIters,
		Status:       "starting",
		VolumeName:   volName,
		ProfileIDs:   spec.ProfileIDs,
		AdhocEnv:     spec.AdhocEnv,
		AdhocContext: spec.AdhocContext,
		CreatedAt:    time.Now(),
		UpdatedAt:    time.Now(),
	}
	if err := m.store.CreateGoal(g); err != nil {
		return store.Goal{}, err
	}

	if err := m.backend.EnsureNetwork(ctx, m.cfg.DockerNetwork); err != nil {
		m.failLaunch(g.ID, err)
		return store.Goal{}, err
	}
	if err := m.backend.EnsureImage(ctx, image); err != nil {
		m.failLaunch(g.ID, err)
		return store.Goal{}, err
	}
	labels := map[string]string{"agentbox.goal": id}
	if err := m.backend.CreateVolume(ctx, volName, labels); err != nil {
		m.failLaunch(g.ID, err)
		return store.Goal{}, err
	}
	cspec := docker.ContainerSpec{
		Name:       "agentbox-" + id,
		Hostname:   "box-" + strings.TrimPrefix(id, "g-"),
		Image:      image,
		Env:        envList,
		WorkDir:    "/workspace",
		Network:    m.cfg.DockerNetwork,
		VolumeName: volName,
		Labels:     labels,
		ShmSize:    int64(m.cfg.AgentShmMB) * 1024 * 1024,
		Memory:     int64(m.cfg.AgentMemMB) * 1024 * 1024,
		PidsLimit:  m.cfg.AgentPidsLimit,
	}
	if spec.Runner == "generic" && strings.TrimSpace(spec.RunnerImage) != "" {
		cspec.Entrypoint = []string{"/bin/sh", "-c"}
		cspec.Cmd = []string{"while :; do sleep 3600; done"}
	}
	cid, err := m.backend.CreateContainer(ctx, cspec)
	if err != nil {
		_ = m.backend.RemoveVolume(ctx, volName)
		m.failLaunch(g.ID, err)
		return store.Goal{}, err
	}
	g.ContainerID = cid
	_ = m.store.UpdateGoalContainer(id, cid, volName)
	if err := m.backend.StartContainer(ctx, cid); err != nil {
		_ = m.backend.RemoveContainer(ctx, cid, true)
		_ = m.backend.RemoveVolume(ctx, volName)
		m.failLaunch(g.ID, err)
		return store.Goal{}, err
	}
	m.proxy.Register(id, tok)
	if err := m.writeRuntimeEnv(ctx, g, tok); err != nil {
		m.proxy.Revoke(id)
		_ = m.backend.RemoveContainer(ctx, cid, true)
		_ = m.backend.RemoveVolume(ctx, volName)
		m.failLaunch(g.ID, err)
		return store.Goal{}, err
	}
	if err := m.backend.Prepare(ctx, spec.Runner, cid, runner.PrepareConfig{
		ProxyURL:  pURL,
		GoalToken: tok,
		Model:     g.Model,
		LoopMode:  g.LoopMode,
		RunnerCmd: g.RunnerCmd,
	}); err != nil {
		m.proxy.Revoke(id)
		_ = m.backend.RemoveContainer(ctx, cid, true)
		_ = m.backend.RemoveVolume(ctx, volName)
		m.failLaunch(g.ID, err)
		return store.Goal{}, err
	}

	g.Status = "running"
	_ = m.store.UpdateGoalState(id, "running", "", time.Time{}, 0)
	m.emit(id, "system", fmt.Sprintf("launched %s (%s / %s / %s)", id, g.Runner, g.Model, g.LoopMode))

	l := m.ensureLoop(g)
	l.mu.Lock()
	l.ctxFiles = ctxFiles
	l.mu.Unlock()
	m.startLoop(l)
	return g, nil
}

func (m *Manager) failLaunch(id string, err error) {
	_ = m.store.UpdateGoalState(id, "error", err.Error(), time.Time{}, 0)
	m.emit(id, "error", err.Error())
}

func (m *Manager) ensureLoop(g store.Goal) *goalLoop {
	m.mu.Lock()
	defer m.mu.Unlock()
	if l, ok := m.loops[g.ID]; ok {
		l.mu.Lock()
		l.goal = g
		l.mu.Unlock()
		return l
	}
	l := &goalLoop{
		goal:   g,
		notify: make(chan struct{}, 1),
	}
	m.loops[g.ID] = l
	return l
}

func (m *Manager) startLoop(l *goalLoop) {
	l.mu.Lock()
	if l.running {
		l.mu.Unlock()
		l.ping()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	l.loopCancel = cancel
	l.running = true
	l.stopped = false
	l.mu.Unlock()
	go m.runLoop(ctx, l)
}

func (m *Manager) runLoop(ctx context.Context, l *goalLoop) {
	defer func() {
		l.mu.Lock()
		l.running = false
		l.iterCancel = nil
		l.mu.Unlock()
	}()

	consecErrs := 0
	for {
		if ctx.Err() != nil {
			return
		}
		l.mu.Lock()
		if l.stopped {
			l.mu.Unlock()
			return
		}
		if l.paused {
			l.mu.Unlock()
			select {
			case <-l.notify:
			case <-ctx.Done():
				return
			}
			continue
		}
		if l.doneRequested {
			summary := l.doneSummary
			gID := l.goal.ID
			iter := l.goal.Iteration
			l.mu.Unlock()
			_ = m.store.UpdateGoalState(gID, "done", summary, time.Time{}, iter)
			m.publish(Event{GoalID: gID, Kind: "status", Text: "done", TS: time.Now()})
			select {
			case <-l.notify:
			case <-ctx.Done():
				return
			}
			continue
		}
		if l.sleepRequested {
			wakeAt := l.sleepUntil
			reason := l.sleepReason
			gID := l.goal.ID
			iter := l.goal.Iteration
			l.mu.Unlock()
			wait := time.Until(wakeAt)
			if wait > 0 {
				_ = m.store.UpdateGoalState(gID, "sleeping", reason, wakeAt, iter)
				m.emit(gID, "system", fmt.Sprintf("sleeping until %s (%s)", wakeAt.UTC().Format(time.RFC3339), reason))
				timer := time.NewTimer(wait)
				select {
				case <-timer.C:
					l.mu.Lock()
					l.sleepRequested = false
					l.mu.Unlock()
					m.emit(gID, "system", "wake timer fired")
				case <-l.notify:
					timer.Stop()
				case <-ctx.Done():
					timer.Stop()
					return
				}
				continue
			}
			l.mu.Lock()
			l.sleepRequested = false
			l.mu.Unlock()
		}

		if l.goal.MaxIters > 0 && l.goal.Iteration >= l.goal.MaxIters {
			gID := l.goal.ID
			iter := l.goal.Iteration
			l.paused = true
			l.mu.Unlock()
			m.proxy.SetActive(gID, false)
			_ = m.store.UpdateGoalState(gID, "paused", fmt.Sprintf("max iterations (%d) reached", iter), time.Time{}, iter)
			m.emit(gID, "system", fmt.Sprintf("max iterations (%d) reached; paused", iter))
			continue
		}

		l.goal.Iteration++
		iter := l.goal.Iteration
		g := l.goal
		msgs := l.pendingMsgs
		l.pendingMsgs = nil
		ctxFiles := append([]string(nil), l.ctxFiles...)
		var iterCtx context.Context
		var iterCancel context.CancelFunc
		if m.cfg.IterTimeout > 0 {
			iterCtx, iterCancel = context.WithTimeout(ctx, m.cfg.IterTimeout)
		} else {
			iterCtx, iterCancel = context.WithCancel(ctx)
		}
		l.iterCancel = iterCancel
		l.mu.Unlock()

		_ = m.store.UpdateGoalState(g.ID, "running", "", time.Time{}, iter)
		m.emit(g.ID, "system", fmt.Sprintf("iteration %d started", iter))

		prompt := buildPrompt(g.Prompt, iter, msgs, ctxFiles)
		err := m.backend.RunIteration(iterCtx, g.Runner, g.ContainerID, runner.IterConfig{
			Model:     g.Model,
			Prompt:    prompt,
			Iteration: iter,
			LoopMode:  g.LoopMode,
			RunnerCmd: g.RunnerCmd,
		}, func(kind, text string) {
			m.emit(g.ID, kind, text)
		})
		timedOut := errors.Is(iterCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
		iterCancel()
		l.mu.Lock()
		l.iterCancel = nil
		pausedNow := l.paused
		stoppedNow := l.stopped
		doneNow := l.doneRequested
		sleepNow := l.sleepRequested
		l.mu.Unlock()

		if timedOut && !pausedNow && !stoppedNow {
			consecErrs = 0
			m.emit(g.ID, "system", fmt.Sprintf("iteration %d timed out after %s; continuing", iter, m.cfg.IterTimeout))
		} else if err != nil && !pausedNow && !stoppedNow {
			consecErrs++
			m.emit(g.ID, "error", fmt.Sprintf("iteration %d: %v", iter, err))
		} else if err == nil {
			consecErrs = 0
		}
		if pausedNow || stoppedNow {
			continue
		}
		if !doneNow {
			if _, _, code, ferr := m.backend.ExecRun(ctx, g.ContainerID, []string{"test", "-f", "/workspace/.goal-done"}, "/workspace", nil); ferr == nil && code == 0 {
				l.mu.Lock()
				l.doneRequested = true
				l.doneSummary = ".goal-done present"
				l.mu.Unlock()
				m.emit(g.ID, "system", "goal marked done via /workspace/.goal-done")
				continue
			}
		}
		if doneNow || sleepNow {
			continue
		}
		wait := m.backoff
		if consecErrs > 1 {
			shift := consecErrs - 1
			if shift > 7 {
				shift = 7
			}
			wait = m.backoff << shift
			if m.maxBackoff > 0 && wait > m.maxBackoff {
				wait = m.maxBackoff
			}
		}
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-l.notify:
			timer.Stop()
		case <-ctx.Done():
			timer.Stop()
			return
		}
	}
}

func buildPrompt(goal string, iter int, msgs, ctxFiles []string) string {
	var b strings.Builder
	b.WriteString("Goal:\n")
	b.WriteString(strings.TrimSpace(goal))
	b.WriteString("\n\n")
	if len(ctxFiles) > 0 {
		b.WriteString("Context files (available on disk):\n")
		for _, f := range ctxFiles {
			b.WriteString("- ")
			b.WriteString(f)
			b.WriteByte('\n')
		}
		b.WriteByte('\n')
	}
	if len(msgs) > 0 {
		b.WriteString("New messages / wake triggers:\n")
		for _, m := range msgs {
			b.WriteString("- ")
			b.WriteString(m)
			b.WriteByte('\n')
		}
		b.WriteByte('\n')
	}
	fmt.Fprintf(&b, "Iteration %d instructions:\n", iter)
	b.WriteString("- Read /workspace/.goal-state.md if present and keep it updated with progress and next steps.\n")
	b.WriteString("- To sleep until a duration or cron expression while keeping background crons/watchers running: `goalctl sleep <duration|cron> [reason]`.\n")
	b.WriteString("- A cron or watcher can wake you early via: `goalctl wake [message]`.\n")
	b.WriteString("- When every requirement is verified, run `goalctl done [summary]` or create /workspace/.goal-done.\n")
	return b.String()
}

func (m *Manager) HandleSleep(goalID, spec, reason string) (string, error) {
	wakeAt, err := ParseWakeSpec(time.Now(), spec)
	if err != nil {
		return "", err
	}
	l, err := m.getLoop(goalID)
	if err != nil {
		return "", err
	}
	l.mu.Lock()
	l.sleepRequested = true
	l.sleepUntil = wakeAt
	l.sleepReason = reason
	l.doneRequested = false
	iter := l.goal.Iteration
	l.mu.Unlock()
	_ = m.store.UpdateGoalState(goalID, "sleeping", reason, wakeAt, iter)
	m.emit(goalID, "system", fmt.Sprintf("sleep requested until %s (%s)", wakeAt.UTC().Format(time.RFC3339), reason))
	l.ping()
	return wakeAt.UTC().Format(time.RFC3339), nil
}

func (m *Manager) HandleWake(goalID, message string) error {
	l, err := m.getLoop(goalID)
	if err != nil {
		return err
	}
	l.mu.Lock()
	if strings.TrimSpace(message) != "" {
		l.pendingMsgs = append(l.pendingMsgs, message)
	}
	l.sleepRequested = false
	l.doneRequested = false
	paused := l.paused
	iter := l.goal.Iteration
	l.mu.Unlock()
	if message != "" {
		m.emit(goalID, "system", "wake: "+message)
	} else {
		m.emit(goalID, "system", "wake triggered")
	}
	if !paused {
		_ = m.store.UpdateGoalState(goalID, "running", "", time.Time{}, iter)
	}
	m.startLoop(l)
	return nil
}

func (m *Manager) HandleDone(goalID, summary string) error {
	l, err := m.getLoop(goalID)
	if err != nil {
		return err
	}
	l.mu.Lock()
	l.doneRequested = true
	l.doneSummary = summary
	l.sleepRequested = false
	iter := l.goal.Iteration
	l.mu.Unlock()
	_ = m.store.UpdateGoalState(goalID, "done", summary, time.Time{}, iter)
	if summary != "" {
		m.emit(goalID, "system", "done: "+summary)
	} else {
		m.emit(goalID, "system", "done")
	}
	l.ping()
	return nil
}

func (m *Manager) HandleStatus(goalID string) (map[string]any, error) {
	g, err := m.store.GetGoal(goalID)
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"id":            g.ID,
		"status":        g.Status,
		"status_detail": g.StatusDetail,
		"iteration":     g.Iteration,
		"req_count":     g.ReqCount,
		"input_tokens":  g.InputTokens,
		"output_tokens": g.OutputTokens,
	}
	if !g.WakeAt.IsZero() {
		out["wake_at"] = g.WakeAt.UTC().Format(time.RFC3339)
	}
	return out, nil
}

func (m *Manager) Pause(goalID string) error {
	l, err := m.getLoop(goalID)
	if err != nil {
		return err
	}
	m.proxy.SetActive(goalID, false)
	l.mu.Lock()
	l.paused = true
	cancel := l.iterCancel
	iter := l.goal.Iteration
	l.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	_ = m.store.UpdateGoalState(goalID, "paused", "paused by operator", time.Time{}, iter)
	m.emit(goalID, "system", "paused")
	l.ping()
	return nil
}

func (m *Manager) Resume(goalID string) error {
	l, err := m.getLoop(goalID)
	if err != nil {
		return err
	}
	m.proxy.SetActive(goalID, true)
	l.mu.Lock()
	l.paused = false
	l.doneRequested = false
	iter := l.goal.Iteration
	l.mu.Unlock()
	_ = m.store.UpdateGoalState(goalID, "running", "", time.Time{}, iter)
	m.emit(goalID, "system", "resumed")
	m.startLoop(l)
	return nil
}

func (m *Manager) Nudge(goalID, msg string) error {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return nil
	}
	l, err := m.getLoop(goalID)
	if err != nil {
		return err
	}
	g, err := m.store.GetGoal(goalID)
	if err != nil {
		return err
	}
	if m.proxy.Token(goalID) == "" && g.ContainerID != "" {
		ok, _ := m.backend.ContainerRunning(context.Background(), g.ContainerID)
		if !ok {
			if err := m.backend.StartContainer(context.Background(), g.ContainerID); err != nil {
				return err
			}
		}
		tok := randHex(24)
		m.proxy.Register(goalID, tok)
		_ = m.writeRuntimeEnv(context.Background(), g, tok)
		_ = m.backend.Prepare(context.Background(), g.Runner, g.ContainerID, runner.PrepareConfig{
			ProxyURL:  m.proxyURL(),
			GoalToken: tok,
			Model:     g.Model,
			LoopMode:  g.LoopMode,
			RunnerCmd: g.RunnerCmd,
		})
	}
	m.proxy.SetActive(goalID, true)
	l.mu.Lock()
	l.pendingMsgs = append(l.pendingMsgs, msg)
	l.paused = false
	l.sleepRequested = false
	l.doneRequested = false
	l.stopped = false
	cancel := l.iterCancel
	iter := l.goal.Iteration
	l.mu.Unlock()
	_ = m.store.UpdateGoalState(goalID, "running", "", time.Time{}, iter)
	m.emit(goalID, "nudge", msg)
	if cancel != nil {
		l.ping()
	}
	m.startLoop(l)
	return nil
}

func (m *Manager) Stop(ctx context.Context, goalID string) error {
	g, err := m.store.GetGoal(goalID)
	if err != nil {
		return err
	}
	m.proxy.Revoke(goalID)
	m.mu.Lock()
	l, ok := m.loops[goalID]
	m.mu.Unlock()
	if ok {
		l.mu.Lock()
		l.stopped = true
		if l.iterCancel != nil {
			l.iterCancel()
		}
		if l.loopCancel != nil {
			l.loopCancel()
		}
		l.mu.Unlock()
	}
	if g.ContainerID != "" {
		_ = m.backend.StopContainer(ctx, g.ContainerID, 5)
	}
	_ = m.store.UpdateGoalState(goalID, "stopped", "stopped by operator", time.Time{}, g.Iteration)
	m.emit(goalID, "system", "stopped")
	return nil
}

func (m *Manager) Delete(ctx context.Context, goalID string) error {
	g, err := m.store.GetGoal(goalID)
	if err != nil {
		return err
	}
	m.proxy.Revoke(goalID)
	m.mu.Lock()
	l, ok := m.loops[goalID]
	delete(m.loops, goalID)
	m.mu.Unlock()
	if ok {
		l.mu.Lock()
		l.stopped = true
		if l.iterCancel != nil {
			l.iterCancel()
		}
		if l.loopCancel != nil {
			l.loopCancel()
		}
		l.mu.Unlock()
	}
	if g.ContainerID != "" {
		_ = m.backend.RemoveContainer(ctx, g.ContainerID, true)
	}
	if g.VolumeName != "" {
		_ = m.backend.RemoveVolume(ctx, g.VolumeName)
	}
	return m.store.DeleteGoal(goalID)
}

func (m *Manager) ReadState(ctx context.Context, goalID string) (string, error) {
	g, err := m.store.GetGoal(goalID)
	if err != nil {
		return "", err
	}
	if g.ContainerID == "" {
		return "", nil
	}
	out, _, code, err := m.backend.ExecRun(ctx, g.ContainerID, []string{"cat", "/workspace/.goal-state.md"}, "/workspace", nil)
	if err != nil || code != 0 {
		return "", nil
	}
	return out, nil
}

func (m *Manager) ExecShell(ctx context.Context, goalID string, w, h int) (string, net.Conn, *bufio.Reader, error) {
	g, err := m.store.GetGoal(goalID)
	if err != nil {
		return "", nil, nil, err
	}
	if g.ContainerID == "" {
		return "", nil, nil, fmt.Errorf("no container")
	}
	return m.backend.ExecPTYStart(ctx, g.ContainerID, []string{"sh", "-c", "if command -v bash >/dev/null 2>&1; then exec bash -l; else exec sh; fi"}, "/workspace", w, h)
}

func (m *Manager) ResizeExec(ctx context.Context, execID string, w, h int) error {
	return m.backend.ExecResize(ctx, execID, w, h)
}

func (m *Manager) getLoop(goalID string) (*goalLoop, error) {
	m.mu.Lock()
	l, ok := m.loops[goalID]
	m.mu.Unlock()
	if ok {
		return l, nil
	}
	g, err := m.store.GetGoal(goalID)
	if err != nil {
		return nil, err
	}
	return m.ensureLoop(g), nil
}

func (m *Manager) Shutdown() {
	m.mu.Lock()
	loops := make([]*goalLoop, 0, len(m.loops))
	for _, l := range m.loops {
		loops = append(loops, l)
	}
	m.mu.Unlock()
	for _, l := range loops {
		l.mu.Lock()
		if l.iterCancel != nil {
			l.iterCancel()
		}
		if l.loopCancel != nil {
			l.loopCancel()
		}
		l.mu.Unlock()
	}
}

func ParseEnvLines(raw string) []string {
	var out []string
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || !strings.Contains(line, "=") {
			continue
		}
		out = append(out, line)
	}
	return out
}

var reUnsafe = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

func safeFilename(name string) string {
	s := reUnsafe.ReplaceAllString(strings.TrimSpace(filepath.Base(name)), "-")
	s = strings.Trim(s, "-.")
	if s == "" {
		return "profile"
	}
	return s
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
