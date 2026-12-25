package config

import (
	"os"
	"path/filepath"
	"strings"
)

type Config struct {
	DataDir                string
	SSHAddr                string
	ProxyAddr              string
	ProxyHost              string
	DockerSocket           string
	DockerNetwork          string
	AgentImage             string
	SSHAuthorizedKeys      string
	SSHAuthorizedKeysFile  string
	VaultKey               string
	SeedProviders          map[string]string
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
