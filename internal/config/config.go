package config

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	DataDir               string
	SSHAddr               string
	ProxyAddr             string
	ProxyHost             string
	DockerSocket          string
	DockerNetwork         string
	AgentImage            string
	AgentShmMB            int
	AgentMemMB            int
	AgentPidsLimit        int64
	IterTimeout           time.Duration
	SSHAuthorizedKeys     string
	SSHAuthorizedKeysFile string
	VaultKey              string
	SeedProviders         map[string]string
}

func Load() Config {
	dataDir := env("DATA_DIR", "/data")
	seeds := map[string]string{}
	for provider, key := range map[string]string{
		"opencode":  os.Getenv("OPENCODE_API_KEY"),
		"openai":    os.Getenv("OPENAI_API_KEY"),
		"anthropic": os.Getenv("ANTHROPIC_API_KEY"),
		"google":    os.Getenv("GEMINI_API_KEY"),
	} {
		if v := strings.TrimSpace(key); v != "" {
			seeds[provider] = v
		}
	}
	return Config{
		DataDir:               dataDir,
		SSHAddr:               env("SSH_ADDR", ":2222"),
		ProxyAddr:             env("PROXY_ADDR", ":4000"),
		ProxyHost:             env("PROXY_HOST", "agentbox"),
		DockerSocket:          env("DOCKER_SOCKET", "/var/run/docker.sock"),
		DockerNetwork:         env("DOCKER_NETWORK", "agentbox-net"),
		AgentImage:            env("AGENT_IMAGE", "ghcr.io/sindef/agentbox-agent:latest"),
		AgentShmMB:            envInt("AGENT_SHM_MB", 512),
		AgentMemMB:            envInt("AGENT_MEM_MB", 6144),
		AgentPidsLimit:        int64(envInt("AGENT_PIDS_LIMIT", 512)),
		IterTimeout:           envDur("ITER_TIMEOUT", 45*time.Minute),
		SSHAuthorizedKeys:     os.Getenv("SSH_AUTHORIZED_KEYS"),
		SSHAuthorizedKeysFile: env("SSH_AUTHORIZED_KEYS_FILE", filepath.Join(dataDir, "authorized_keys")),
		VaultKey:              os.Getenv("VAULT_KEY"),
		SeedProviders:         seeds,
	}
}

func env(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func envInt(k string, def int) int {
	v := strings.TrimSpace(os.Getenv(k))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return def
	}
	return n
}

func envDur(k string, def time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(k))
	if v == "" {
		return def
	}
	if v == "0" {
		return 0
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		return def
	}
	return d
}
