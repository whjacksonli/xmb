package sys

import (
	"os"
	"path/filepath"
	"runtime/debug"
	"testing"
)

func TestCgroupMemoryLimitAt(t *testing.T) {
	const service = "/system.slice/xmb.service"
	for _, tc := range []struct {
		name, self string
		files      map[string]string
		want       int64
	}{
		{
			name: "systemd service inside a larger container",
			self: "0::" + service + "\n",
			files: map[string]string{
				"root/memory.max":                "2147483648\n",
				"root/system.slice/memory.max":   "max\n",
				"root" + service + "/memory.max": "681574400\n",
			},
			want: 681574400,
		},
		{
			name: "bare host with no root memory controller file",
			self: "0::" + service + "\n",
			files: map[string]string{
				"root" + service + "/memory.max": "681574400\n",
			},
			want: 681574400,
		},
		{
			name: "slice is tighter than service and container",
			self: "0::" + service + "\n",
			files: map[string]string{
				"root/memory.max":                "2147483648\n",
				"root/system.slice/memory.max":   "536870912\n",
				"root" + service + "/memory.max": "681574400\n",
			},
			want: 536870912,
		},
		{
			name:  "Docker private cgroup namespace retains root limit",
			self:  "0::/\n",
			files: map[string]string{"root/memory.max": "268435456\n"},
			want:  268435456,
		},
		{
			name: "v1 memory controller among several controllers",
			self: "12:cpu,cpuacct:/other\n7:memory,hugetlb:" + service + "\n",
			files: map[string]string{
				"root/memory/memory.limit_in_bytes":                "9223372036854771712\n",
				"root/memory" + service + "/memory.limit_in_bytes": "681574400\n",
			},
			want: 681574400,
		},
		{
			name: "v1 parent limit is tighter",
			self: "7:memory:" + service + "\n",
			files: map[string]string{
				"root/memory/memory.limit_in_bytes":                "268435456\n",
				"root/memory" + service + "/memory.limit_in_bytes": "681574400\n",
			},
			want: 268435456,
		},
		{
			name: "malformed or unlimited files do not invent a budget",
			self: "0::" + service + "\n",
			files: map[string]string{
				"root/memory.max":                "max\n",
				"root/system.slice/memory.max":   "-1\n",
				"root" + service + "/memory.max": "not-a-number\n",
			},
		},
		{
			name: "namespace traversal never reads above visible root",
			self: "0::/../../elsewhere\n",
			files: map[string]string{
				"memory.max":      "1048576\n",
				"root/memory.max": "2147483648\n",
			},
			want: 2147483648,
		},
		{
			name:  "missing proc entry preserves legacy root fallback",
			files: map[string]string{"root/memory.max": "268435456\n"},
			want:  268435456,
		},
		{name: "non Linux or no cgroup files"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, contents := range tc.files {
				path := filepath.Join(dir, name)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			got, ok := cgroupMemoryLimitAt(tc.self, filepath.Join(dir, "root"))
			if got != tc.want || ok != (tc.want > 0) {
				t.Fatalf("limit = %d, %v; want %d, %v", got, ok, tc.want, tc.want > 0)
			}
		})
	}
}

func TestApplyMemoryLimitHonorsExplicitBudgets(t *testing.T) {
	previous := debug.SetMemoryLimit(-1)
	t.Cleanup(func() { debug.SetMemoryLimit(previous) })
	unsetSysEnv(t, "GOMEMLIMIT", "XMB_MEMORY_LIMIT", "XUI_MEMORY_LIMIT")
	t.Setenv("GOMEMLIMIT", "256MiB")
	t.Setenv("XUI_MEMORY_LIMIT", "128")
	if limit, source := applyMemoryLimit(); limit != 0 || source != "GOMEMLIMIT env (handled by the Go runtime)" {
		t.Fatalf("GOMEMLIMIT must retain precedence: %d, %q", limit, source)
	}
	if got := debug.SetMemoryLimit(-1); got != previous {
		t.Fatalf("explicit GOMEMLIMIT handling changed the running limit: got %d, want %d", got, previous)
	}
	t.Setenv("GOMEMLIMIT", "")
	if limit, source := applyMemoryLimit(); limit != 128<<20 || source != "XUI_MEMORY_LIMIT=128MiB" {
		t.Fatalf("XUI_MEMORY_LIMIT was not applied: %d, %q", limit, source)
	}
	if got := debug.SetMemoryLimit(-1); got != 128<<20 {
		t.Fatalf("runtime limit = %d, want %d", got, int64(128<<20))
	}

	t.Setenv("XMB_MEMORY_LIMIT", "192")
	if limit, source := applyMemoryLimit(); limit != 192<<20 || source != "XMB_MEMORY_LIMIT=192MiB" {
		t.Fatalf("XMB_MEMORY_LIMIT must override XUI_MEMORY_LIMIT: %d, %q", limit, source)
	}

	t.Setenv("XMB_MEMORY_LIMIT", "")
	if _, source := applyMemoryLimit(); source == "XUI_MEMORY_LIMIT=128MiB" {
		t.Fatalf("empty XMB_MEMORY_LIMIT must not fall back to XUI_MEMORY_LIMIT: %q", source)
	}

	t.Setenv("XMB_MEMORY_LIMIT", "invalid")
	if _, source := applyMemoryLimit(); source == "XUI_MEMORY_LIMIT=128MiB" {
		t.Fatalf("invalid XMB_MEMORY_LIMIT must not fall back to XUI_MEMORY_LIMIT: %q", source)
	}
}

func TestMemoryTuningEnvPrecedence(t *testing.T) {
	t.Run("GOGC precedence", func(t *testing.T) {
		previous := debug.SetGCPercent(-1)
		debug.SetGCPercent(previous)
		t.Cleanup(func() { debug.SetGCPercent(previous) })

		unsetSysEnv(t, "GOGC", "XMB_GOGC", "XUI_GOGC")
		if got := applyGCPercent(); got != "GC percent set to 75" {
			t.Fatalf("default applyGCPercent = %q", got)
		}

		t.Setenv("XUI_GOGC", "50")
		if got := applyGCPercent(); got != "GC percent set to 50" {
			t.Fatalf("legacy XUI_GOGC = %q", got)
		}

		t.Setenv("XMB_GOGC", "60")
		if got := applyGCPercent(); got != "GC percent set to 60" {
			t.Fatalf("XMB_GOGC override = %q", got)
		}

		t.Setenv("XMB_GOGC", "")
		if got := applyGCPercent(); got != "GC percent set to 75" {
			t.Fatalf("empty XMB_GOGC must use default not legacy: %q", got)
		}

		t.Setenv("XMB_GOGC", "bad")
		if got := applyGCPercent(); got != "GC percent set to 75" {
			t.Fatalf("invalid XMB_GOGC must use default not legacy: %q", got)
		}

		t.Setenv("GOGC", "100")
		if got := applyGCPercent(); got != "GC percent: GOGC env (handled by the Go runtime)" {
			t.Fatalf("Go native GOGC must retain precedence: %q", got)
		}
	})

	t.Run("release interval precedence", func(t *testing.T) {
		unsetSysEnv(t, "XMB_MEMORY_RELEASE_INTERVAL", "XUI_MEMORY_RELEASE_INTERVAL")
		if got := MemoryReleaseIntervalMinutes(); got != defaultReleaseMinutes {
			t.Fatalf("default = %d, want %d", got, defaultReleaseMinutes)
		}

		t.Setenv("XUI_MEMORY_RELEASE_INTERVAL", "5")
		if got := MemoryReleaseIntervalMinutes(); got != 5 {
			t.Fatalf("legacy = %d, want 5", got)
		}

		t.Setenv("XMB_MEMORY_RELEASE_INTERVAL", "0")
		if got := MemoryReleaseIntervalMinutes(); got != 0 {
			t.Fatalf("primary zero = %d, want 0", got)
		}

		t.Setenv("XMB_MEMORY_RELEASE_INTERVAL", "")
		if got := MemoryReleaseIntervalMinutes(); got != defaultReleaseMinutes {
			t.Fatalf("empty primary = %d, want %d", got, defaultReleaseMinutes)
		}

		t.Setenv("XMB_MEMORY_RELEASE_INTERVAL", "invalid")
		if got := MemoryReleaseIntervalMinutes(); got != defaultReleaseMinutes {
			t.Fatalf("invalid primary = %d, want %d", got, defaultReleaseMinutes)
		}
	})
}

func unsetSysEnv(t *testing.T, keys ...string) {
	t.Helper()
	for _, key := range keys {
		orig, existed := os.LookupEnv(key)
		if err := os.Unsetenv(key); err != nil {
			t.Fatalf("unset %s: %v", key, err)
		}
		t.Cleanup(func() {
			if existed {
				_ = os.Setenv(key, orig)
			} else {
				_ = os.Unsetenv(key)
			}
		})
	}
}
