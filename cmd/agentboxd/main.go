package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"agentbox/internal/config"
	"agentbox/internal/crypto"
	"agentbox/internal/docker"
	"agentbox/internal/manager"
	"agentbox/internal/proxy"
	"agentbox/internal/store"
	"agentbox/internal/tui"

	"github.com/charmbracelet/ssh"
)

type controlRef struct {
	mgr *manager.Manager
}

func (c *controlRef) HandleSleep(goalID, spec, reason string) (string, error) {
	return c.mgr.HandleSleep(goalID, spec, reason)
}
func (c *controlRef) HandleWake(goalID, message string) error {
	return c.mgr.HandleWake(goalID, message)
}
func (c *controlRef) HandleDone(goalID, summary string) error {
	return c.mgr.HandleDone(goalID, summary)
}
func (c *controlRef) HandleStatus(goalID string) (map[string]any, error) {
	return c.mgr.HandleStatus(goalID)
}

func main() {
	cfg := config.Load()

	vault, err := crypto.Open(cfg.DataDir, cfg.VaultKey)
	if err != nil {
		log.Fatalf("vault: %v", err)
	}
	st, err := store.Open(cfg.DataDir, vault)
	if err != nil {
		log.Fatalf("store: %v", err)
	}
	defer st.Close()

	if err := st.SeedProviders(cfg.SeedProviders); err != nil {
		log.Fatalf("seed providers: %v", err)
	}

	dc := docker.New(cfg.DockerSocket)

	ctrl := &controlRef{}
	px := proxy.New(
		func(provider string) (string, bool) {
			k, err := st.GetProviderKey(provider)
			if err != nil || k == "" {
				return "", false
			}
			return k, true
		},
		ctrl,
		func(goalID string, reqs, inTok, outTok int64) {
			_ = st.AddGoalUsage(goalID, reqs, inTok, outTok)
		},
	)
	mgr := manager.New(cfg, st, dc, px)
	ctrl.mgr = mgr

	if err := mgr.Reconcile(context.Background()); err != nil {
		log.Printf("reconcile warning: %v", err)
	}

	proxySrv := &http.Server{
		Addr:    cfg.ProxyAddr,
		Handler: px,
	}
	go func() {
		log.Printf("proxy listening on %s", cfg.ProxyAddr)
		if err := proxySrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("proxy: %v", err)
		}
	}()

	sshSrv, err := tui.NewSSHServer(cfg, st, mgr)
	if err != nil {
		log.Fatalf("ssh server: %v", err)
	}
	go func() {
		log.Printf("ssh tui listening on %s", cfg.SSHAddr)
		if err := sshSrv.ListenAndServe(); err != nil && !errors.Is(err, ssh.ErrServerClosed) {
			log.Fatalf("ssh: %v", err)
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	<-sigCh

	log.Printf("shutting down")
	mgr.Shutdown()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = sshSrv.Shutdown(ctx)
	_ = proxySrv.Shutdown(ctx)
}
