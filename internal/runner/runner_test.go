package runner

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestBuildOpenCodeConfig(t *testing.T) {
	raw, err := BuildOpenCodeConfig("http://agentbox:4000", "tok_123", "opencode-anthropic/claude-sonnet-4-5")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["permission"] != "allow" {
		t.Fatalf("permission = %v", doc["permission"])
	}
	provs := doc["provider"].(map[string]any)
	ant := provs["opencode-anthropic"].(map[string]any)
	opts := ant["options"].(map[string]any)
	if opts["baseURL"] != "http://agentbox:4000/opencode/anthropic/v1" || opts["apiKey"] != "tok_123" {
		t.Fatalf("unexpected opts: %+v", opts)
	}
	models := ant["models"].(map[string]any)
	if _, ok := models["claude-sonnet-4-5"]; !ok {
		t.Fatalf("model not registered: %+v", models)
	}
}

func TestParseOpenCodeEvent(t *testing.T) {
	kind, text := ParseOpenCodeEvent(`{"type":"tool_use","part":{"tool":"bash","state":{"title":"run tests","status":"completed"}}}`)
	if kind != "tool" || text != "bash: run tests" {
		t.Fatalf("tool_use = (%q, %q)", kind, text)
	}
	kind, text = ParseOpenCodeEvent(`{"type":"text","part":{"text":"done checking"}}`)
	if kind != "text" || text != "done checking" {
		t.Fatalf("text = (%q, %q)", kind, text)
	}
	kind, text = ParseOpenCodeEvent(`{"type":"step_finish","part":{"reason":"stop"}}`)
	if kind != "system" || !strings.Contains(text, "stop") {
		t.Fatalf("step_finish = (%q, %q)", kind, text)
	}
	kind, text = ParseOpenCodeEvent(`plain output`)
	if kind != "text" || text != "plain output" {
		t.Fatalf("fallback = (%q, %q)", kind, text)
	}
}

func TestRenderGenericCmd(t *testing.T) {
	cmd, err := RenderGenericCmd(`mycli -m {{.Model}} -i {{.Iteration}} "{{.Prompt}}"`, IterConfig{
		Model:     "gpt-4o",
		Iteration: 2,
		Prompt:    "hello",
	})
	if err != nil {
		t.Fatal(err)
	}
	if cmd != `mycli -m gpt-4o -i 2 "hello"` {
		t.Fatalf("cmd = %q", cmd)
	}
}
