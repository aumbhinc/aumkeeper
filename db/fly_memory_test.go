package db

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
)

// TestFlyMemoryLimitMatchesMachine guards #1425: each Fly config tells Go
// how much memory it may use (GOMEMLIMIT), and that figure must follow the
// machine's size. Too high and the machine is killed before the collector
// works harder; too low and memory is wasted on collecting.
func TestFlyMemoryLimitMatchesMachine(t *testing.T) {
	limit := regexp.MustCompile(`(?m)^\[env\]\n(?:(?:[ \t]+.*)?\n)*?[ \t]+GOMEMLIMIT = "([0-9]+)MiB"`)
	memory := regexp.MustCompile(`(?m)^\[\[vm\]\]\n(?:[ \t]+.*\n)*?[ \t]+memory = "([0-9]+)(gb|mb)"`)
	for _, name := range []string{"fly.toml", "fly.staging.toml"} {
		raw, err := os.ReadFile(filepath.Join("..", name))
		if err != nil {
			t.Fatal(err)
		}
		l := limit.FindSubmatch(raw)
		m := memory.FindSubmatch(raw)
		if l == nil || m == nil {
			t.Errorf(`%s: want GOMEMLIMIT = "<n>MiB" under [env] and memory = "<n>gb" or "<n>mb" under [[vm]]`, name)
			continue
		}
		limitMiB, err := strconv.Atoi(string(l[1]))
		if err != nil {
			t.Fatal(err)
		}
		machineMiB, err := strconv.Atoi(string(m[1]))
		if err != nil {
			t.Fatal(err)
		}
		if string(m[2]) == "gb" {
			machineMiB *= 1024
		}
		if limitMiB*100 < machineMiB*70 || limitMiB*100 > machineMiB*85 {
			t.Errorf("%s: GOMEMLIMIT %d MiB is not 70-85%% of the machine's %d MiB", name, limitMiB, machineMiB)
		}
	}
}
