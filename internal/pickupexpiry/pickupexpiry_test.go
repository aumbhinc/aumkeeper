package pickupexpiry

import "testing"

func TestEnabledSwitch(t *testing.T) {
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == "PICKUP_EXPIRY_DISABLED" {
				return v
			}
			return ""
		}
	}
	if !Enabled(env("")) || !Enabled(env("false")) {
		t.Error("expiry should be on unless switched off")
	}
	if Enabled(env("true")) {
		t.Error("PICKUP_EXPIRY_DISABLED=true must switch expiry off")
	}
	if w := FromEnv(nil); w == nil {
		t.Error("worker missing when enabled")
	}
}
