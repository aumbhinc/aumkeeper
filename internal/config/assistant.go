package config

import (
	"fmt"
	"strings"
	"time"
)

// Aum's model provider settings (#901). Every value comes from the
// environment; docs/assistant.md lists the variables.
const (
	// DefaultAssistantModel is the Claude model Aum uses unless
	// ASSISTANT_MODEL (or PUBLIC_ASSISTANT_MODEL for the website helper)
	// names another.
	DefaultAssistantModel = "claude-opus-5-5"
	// DefaultAssistantTimeout bounds one model call unless
	// ASSISTANT_TIMEOUT sets another.
	DefaultAssistantTimeout = 20 * time.Second
	// MinAssistantTimeout and MaxAssistantTimeout bound ASSISTANT_TIMEOUT.
	MinAssistantTimeout = 2 * time.Second
	MaxAssistantTimeout = 60 * time.Second
)

// Assistant is Aum's provider configuration. APIKey is a secret: it is
// never part of String or of any warning.
type Assistant struct {
	APIKey      string
	Model       string // signed-in Aum and field drafts
	PublicModel string // the website helper on public pages
	Timeout     time.Duration
}

// Enabled reports whether Aum may call the model. Without a key (unset or
// only spaces) AI is off and the routes that need it are not registered.
func (a Assistant) Enabled() bool { return a.APIKey != "" }

// String describes the configuration without the key.
func (a Assistant) String() string {
	key := "unset"
	if a.Enabled() {
		key = "set"
	}
	return fmt.Sprintf("assistant: key %s, model %s, public model %s, timeout %s", key, a.Model, a.PublicModel, a.Timeout)
}

// AssistantFromEnv reads the provider settings through getenv (os.Getenv
// in production). Values are trimmed; an empty model means the default.
// A timeout that does not parse, or falls outside the bounds, is replaced
// by the default and reported in warnings, which never carry the key.
func AssistantFromEnv(getenv func(string) string) (Assistant, []string) {
	a := Assistant{
		APIKey:      strings.TrimSpace(getenv("ANTHROPIC_API_KEY")),
		Model:       strings.TrimSpace(getenv("ASSISTANT_MODEL")),
		PublicModel: strings.TrimSpace(getenv("PUBLIC_ASSISTANT_MODEL")),
		Timeout:     DefaultAssistantTimeout,
	}
	if a.Model == "" {
		a.Model = DefaultAssistantModel
	}
	if a.PublicModel == "" {
		a.PublicModel = DefaultAssistantModel
	}
	var warnings []string
	if raw := strings.TrimSpace(getenv("ASSISTANT_TIMEOUT")); raw != "" {
		d, err := time.ParseDuration(raw)
		switch {
		case err != nil:
			warnings = append(warnings, fmt.Sprintf("ASSISTANT_TIMEOUT %q is not a duration such as 20s; using %s", raw, DefaultAssistantTimeout))
		case d < MinAssistantTimeout || d > MaxAssistantTimeout:
			warnings = append(warnings, fmt.Sprintf("ASSISTANT_TIMEOUT %s is outside %s–%s; using %s", d, MinAssistantTimeout, MaxAssistantTimeout, DefaultAssistantTimeout))
		default:
			a.Timeout = d
		}
	}
	return a, warnings
}
