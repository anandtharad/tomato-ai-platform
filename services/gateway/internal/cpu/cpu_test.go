package cpu

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAllowed(t *testing.T) {
	for _, c := range []struct {
		files map[string]string
		want  float64
	}{
		{nil, 8},
		{map[string]string{"cpu.max": "max 100000\n"}, 8},
		{map[string]string{"cpu.max": "150000 100000\n"}, 1.5},
		{map[string]string{"cpu.max": "3200000 100000\n"}, 8},
		{map[string]string{"cpu/cpu.cfs_quota_us": "100000\n", "cpu/cpu.cfs_period_us": "100000\n"}, 1},
		{map[string]string{"cpu/cpu.cfs_quota_us": "-1\n", "cpu/cpu.cfs_period_us": "100000\n"}, 8},
	} {
		dir := t.TempDir()
		for name, text := range c.files {
			_ = os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755)
			_ = os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644)
		}
		if got := allowed(dir, 8); got != c.want {
			t.Errorf("%v: %v, want %v", c.files, got, c.want)
		}
	}
}
