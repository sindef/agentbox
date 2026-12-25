package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"text/template"

	"agentbox/internal/docker"
)

type PrepareConfig struct {
	ProxyURL  string
	GoalToken string
	Model     string
	LoopMode  string
	RunnerCmd string
}

type IterConfig struct {
	Model     string
	Prompt    string
	Iteration int
	LoopMode  string
	RunnerCmd string
}

type Runner interface {
	Name() string
	Prepare(ctx context.Context, d *docker.Client, containerID string, cfg PrepareConfig) error
	RunIteration(ctx context.Context, d *docker.Client, containerID string, cfg IterConfig, emit func(kind, text string)) error
}

type OpenCodeRunner struct{}

func (OpenCodeRunner) Name() string { return "opencode" }

type providerSpec struct {
	npm     string
	name    string
	urlPath string
}

var opencodeProviders = map[string]providerSpec{
	"opencode-openai":    {npm: "@ai-sdk/openai-compatible", name: "OpenCode OpenAI", urlPath: "/opencode/openai/v1"},
	"opencode-anthropic": {npm: "@ai-sdk/anthropic", name: "OpenCode Anthropic", urlPath: "/opencode/anthropic/v1"},
	"opencode-google":    {npm: "@ai-sdk/google", name: "OpenCode Google", urlPath: "/opencode/google/v1beta"},
	"openai":             {npm: "@ai-sdk/openai-compatible", name: "OpenAI", urlPath: "/openai/v1"},
	"anthropic":          {npm: "@ai-sdk/anthropic", name: "Anthropic", urlPath: "/anthropic/v1"},
	"google":             {npm: "@ai-sdk/google", name: "Google", urlPath: "/google/v1beta"},
}

func BuildOpenCodeConfig(proxyURL, goalToken, model string) ([]byte, error) {
	base := strings.TrimSuffix(proxyURL, "/")
	providers := map[string]any{}
	for id, spec := range opencodeProviders {
		providers[id] = map[string]any{
			"npm":  spec.npm,
			"name": spec.name,
			"options": map[string]any{
				"baseURL": base + spec.urlPath,
				"apiKey":  goalToken,
			},
			"models": map[string]any{},
		}
	}
	provID, modelID := splitModel(model)
	if modelID != "" {
		entry, ok := providers[provID].(map[string]any)
		if !ok {
			provID = "opencode-openai"
			entry = providers[provID].(map[string]any)
		}
		models := entry["models"].(map[string]any)
		models[modelID] = map[string]any{"name": modelID}
	}
	doc := map[string]any{
		"$schema":    "https://opencode.ai/config.json",
		"permission": "allow",
		"provider":   providers,
	}
	return json.MarshalIndent(doc, "", "  ")
}

func NormalizeOpenCodeModel(model string) string {
	provID, modelID := splitModel(model)
	if _, ok := opencodeProviders[provID]; ok && modelID != "" {
		return provID + "/" + modelID
	}
	if modelID == "" {
		return "opencode-anthropic/" + strings.TrimSpace(model)
	}
	return "opencode-openai/" + strings.TrimSpace(model)
}

func splitModel(model string) (string, string) {
	m := strings.TrimSpace(model)
	if i := strings.IndexByte(m, '/'); i > 0 {
		return m[:i], m[i+1:]
	}
	return "", m
}

func (OpenCodeRunner) Prepare(ctx context.Context, d *docker.Client, containerID string, cfg PrepareConfig) error {
	ocCfg, err := BuildOpenCodeConfig(cfg.ProxyURL, cfg.GoalToken, cfg.Model)
	if err != nil {
		return err
	}
	if err := d.CopyFiles(ctx, containerID, map[string]docker.FileEntry{
		"/root/.config/opencode/opencode.json": {Content: ocCfg, Mode: 0o600},
	}); err != nil {
		return err
	}
	startCmd := `if ! (echo >/dev/tcp/127.0.0.1/4096) 2>/dev/null; then nohup opencode serve --hostname 127.0.0.1 --port 4096 >/tmp/opencode-serve.log 2>&1 </dev/null & fi; for i in $(seq 1 60); do if (echo >/dev/tcp/127.0.0.1/4096) 2>/dev/null; then exit 0; fi; sleep 0.5; done; cat /tmp/opencode-serve.log >&2; exit 1`
	_, stderr, code, err := d.ExecRun(ctx, containerID, []string{"bash", "-lc", startCmd}, "/workspace", nil)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("opencode serve failed (%d): %s", code, strings.TrimSpace(stderr))
	}
	return nil
}

func (OpenCodeRunner) RunIteration(ctx context.Context, d *docker.Client, containerID string, cfg IterConfig, emit func(kind, text string)) error {
	model := NormalizeOpenCodeModel(cfg.Model)
	args := []string{"opencode", "run", "--attach", "http://127.0.0.1:4096", "--format", "json", "--auto", "-m", model}
	if cfg.LoopMode == "continuous" && cfg.Iteration > 1 {
		args = append(args, "--continue")
	}
	args = append(args, cfg.Prompt)
	code, err := d.ExecStream(ctx, containerID, args, "/workspace", nil, func(stream byte, line string) {
		line = strings.TrimSpace(line)
		if line == "" {
			return
		}
		if stream == 2 {
			emit("error", line)
			return
		}
		kind, text := ParseOpenCodeEvent(line)
		if text != "" {
			emit(kind, text)
		}
	})
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("opencode exited %d", code)
	}
	return nil
}

func ParseOpenCodeEvent(line string) (string, string) {
	var ev struct {
		Type  string `json:"type"`
		Text  string `json:"text"`
		Error any    `json:"error"`
		Part  struct {
			Type   string `json:"type"`
			Text   string `json:"text"`
			Tool   string `json:"tool"`
			Reason string `json:"reason"`
			State  struct {
				Status string `json:"status"`
				Title  string `json:"title"`
				Output string `json:"output"`
			} `json:"state"`
		} `json:"part"`
	}
	if err := json.Unmarshal([]byte(line), &ev); err != nil {
		return "text", line
	}
	switch ev.Type {
	case "text":
		if ev.Part.Text != "" {
			return "text", ev.Part.Text
		}
		if ev.Text != "" {
			return "text", ev.Text
		}
		return "", ""
	case "tool_use":
		label := ev.Part.Tool
		if ev.Part.State.Title != "" {
			label += ": " + ev.Part.State.Title
		} else if ev.Part.State.Status != "" {
			label += " [" + ev.Part.State.Status + "]"
		}
		return "tool", label
	case "step_start":
		return "system", "step started"
	case "step_finish":
		if ev.Part.Reason != "" {
			return "system", "step finished (" + ev.Part.Reason + ")"
		}
		return "system", "step finished"
	case "error":
		if ev.Error != nil {
			b, _ := json.Marshal(ev.Error)
			return "error", string(b)
		}
		return "error", line
	default:
		if ev.Part.Text != "" {
			return "text", ev.Part.Text
		}
		return "", ""
	}
}

type GenericRunner struct{}

func (GenericRunner) Name() string { return "generic" }

func (GenericRunner) Prepare(context.Context, *docker.Client, string, PrepareConfig) error {
	return nil
}

func RenderGenericCmd(tmpl string, cfg IterConfig) (string, error) {
	if strings.TrimSpace(tmpl) == "" {
		return "", fmt.Errorf("runner command template required")
	}
	t, err := template.New("cmd").Parse(tmpl)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	err = t.Execute(&buf, struct {
		Prompt    string
		Model     string
		Iteration int
		LoopMode  string
	}{
		Prompt:    cfg.Prompt,
		Model:     cfg.Model,
		Iteration: cfg.Iteration,
		LoopMode:  cfg.LoopMode,
	})
	if err != nil {
		return "", err
	}
	return buf.String(), nil
}

func (GenericRunner) RunIteration(ctx context.Context, d *docker.Client, containerID string, cfg IterConfig, emit func(kind, text string)) error {
	cmd, err := RenderGenericCmd(cfg.RunnerCmd, cfg)
	if err != nil {
		return err
	}
	code, err := d.ExecStream(ctx, containerID, []string{"sh", "-c", cmd}, "/workspace", []string{
		"GOAL_PROMPT=" + cfg.Prompt,
		"GOAL_MODEL=" + cfg.Model,
		fmt.Sprintf("GOAL_ITERATION=%d", cfg.Iteration),
	}, func(stream byte, line string) {
		if strings.TrimSpace(line) == "" {
			return
		}
		if stream == 2 {
			emit("error", line)
		} else {
			emit("text", line)
		}
	})
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("command exited %d", code)
	}
	return nil
}

func Lookup(name string) Runner {
	if name == "generic" {
		return GenericRunner{}
	}
	return OpenCodeRunner{}
}
