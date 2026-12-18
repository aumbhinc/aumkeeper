package config

import (
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestAssistantDefaultsAndMissingKey(t *testing.T) {
	for _, key := range []string{"", "   "} {
		a, warn := AssistantFromEnv(env(map[string]string{"ANTHROPIC_API_KEY": key}))
		if a.Enabled() || len(warn) != 0 {
			t.Fatalf("key %q: enabled=%v warnings=%v; a missing key must turn AI off quietly", key, a.Enabled(), warn)
		}
		if a.Model != DefaultAssistantModel || a.PublicModel != DefaultAssistantModel || a.Timeout != DefaultAssistantTimeout {
			t.Fatalf("defaults: %+v", a)
		}
	}
}

func TestAssistantFromEnvReadsEachVariable(t *testing.T) {
	a, warn := AssistantFromEnv(env(map[string]string{
		"ANTHROPIC_API_KEY":      " sk-test-secret ",
		"ASSISTANT_MODEL":        " claude-sonnet-5-5 ",
		"PUBLIC_ASSISTANT_MODEL": "claude-haiku-5-5",
		"ASSISTANT_TIMEOUT":      "15s",
	}))
	want := Assistant{APIKey: "sk-test-secret", Model: "claude-sonnet-5-5", PublicModel: "claude-haiku-5-5", Timeout: 15 * time.Second}
	if a != want || len(warn) != 0 || !a.Enabled() {
		t.Fatalf("got %+v %v, want %+v", a, warn, want)
	}
	// The website helper keeps its own default when only ASSISTANT_MODEL is set.
	a, _ = AssistantFromEnv(env(map[string]string{"ASSISTANT_MODEL": "claude-sonnet-5-5"}))
	if a.PublicModel != DefaultAssistantModel {
		t.Fatalf("public model = %q", a.PublicModel)
	}
}

func TestAssistantBadTimeoutFallsBackWithWarning(t *testing.T) {
	for _, raw := range []string{"soon", "20", "500ms", "5m", "-3s"} {
		a, warn := AssistantFromEnv(env(map[string]string{"ANTHROPIC_API_KEY": "sk-test-secret", "ASSISTANT_TIMEOUT": raw}))
		if a.Timeout != DefaultAssistantTimeout || len(warn) != 1 || !strings.Contains(warn[0], "ASSISTANT_TIMEOUT") {
			t.Fatalf("%q: timeout %s, warnings %v", raw, a.Timeout, warn)
		}
		if strings.Contains(warn[0], "sk-test-secret") {
			t.Fatalf("warning leaks the key: %q", warn[0])
		}
	}
	for _, raw := range []string{"2s", "60s", "1m"} {
		if a, warn := AssistantFromEnv(env(map[string]string{"ASSISTANT_TIMEOUT": raw})); len(warn) != 0 || a.Timeout == DefaultAssistantTimeout {
			t.Fatalf("%q at the bounds must be accepted: %s %v", raw, a.Timeout, warn)
		}
	}
}

func TestAssistantStringHidesKey(t *testing.T) {
	a, _ := AssistantFromEnv(env(map[string]string{"ANTHROPIC_API_KEY": "sk-test-secret"}))
	if s := a.String(); strings.Contains(s, "sk-test-secret") || !strings.Contains(s, "key set") {
		t.Fatalf("String() = %q", s)
	}
	if s := (Assistant{}).String(); !strings.Contains(s, "key unset") {
		t.Fatalf("String() = %q", s)
	}
}
