package settings

import (
	"os"
	"reflect"
	"strconv"
	"testing"
)

// unsetenv unsets an environment variable for the duration of the test and
// restores its previous value afterwards.
func unsetenv(t *testing.T, key string) {
	t.Helper()
	val, ok := os.LookupEnv(key)
	if err := os.Unsetenv(key); err != nil {
		t.Fatalf("unset %s: %v", key, err)
	}
	t.Cleanup(func() {
		if ok {
			_ = os.Setenv(key, val)
		}
	})
}

// loadMigration loads Migration settings with no roles enabled so that
// role-gated required env vars are not enforced.
func loadMigration(t *testing.T) (*Migration, error) {
	t.Helper()
	prev := Settings.Role
	Settings.Role = Role{Roles: map[string]bool{}}
	t.Cleanup(func() { Settings.Role = prev })
	m := &Migration{}
	return m, m.Load()
}

func TestMigration_RetryLimits(t *testing.T) {
	tests := []struct {
		name     string
		env      string
		get      func(*Migration) int
		def      int
		override int
	}{
		{"importer", ImporterRetry, func(m *Migration) int { return m.ImporterRetry }, 3, 7},
		{"hook", HookRetry, func(m *Migration) int { return m.HookRetry }, 3, 9},
	}

	for _, tt := range tests {
		t.Run(tt.name+" default", func(t *testing.T) {
			unsetenv(t, tt.env)
			m, err := loadMigration(t)
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if got := tt.get(m); got != tt.def {
				t.Fatalf("%s = %d, want default %d", tt.env, got, tt.def)
			}
		})
		t.Run(tt.name+" override", func(t *testing.T) {
			t.Setenv(tt.env, strconv.Itoa(tt.override))
			m, err := loadMigration(t)
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if got := tt.get(m); got != tt.override {
				t.Fatalf("%s = %d, want %d", tt.env, got, tt.override)
			}
		})
	}
}

func TestMigration_InvalidRetryLimit(t *testing.T) {
	t.Setenv(ImporterRetry, "0")
	if _, err := loadMigration(t); err == nil {
		t.Fatal("expected error for IMPORTER_RETRY=0")
	}
}

func TestMigration_ConversionTimeouts(t *testing.T) {
	t.Run("conversion pod pending default", func(t *testing.T) {
		unsetenv(t, ConversionPodPendingTimeout)
		m, err := loadMigration(t)
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if m.ConversionPodPendingTimeout != DefaultPendingPodTimeoutMinutes {
			t.Fatalf("ConversionPodPendingTimeout = %d, want %d", m.ConversionPodPendingTimeout, DefaultPendingPodTimeoutMinutes)
		}
	})
	t.Run("conversion pod pending zero disables", func(t *testing.T) {
		t.Setenv(ConversionPodPendingTimeout, "0")
		m, err := loadMigration(t)
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if m.ConversionPodPendingTimeout != 0 {
			t.Fatalf("ConversionPodPendingTimeout = %d, want 0", m.ConversionPodPendingTimeout)
		}
	})
	t.Run("conversion pod pending negative rejected", func(t *testing.T) {
		t.Setenv(ConversionPodPendingTimeout, "-1")
		if _, err := loadMigration(t); err == nil {
			t.Fatal("expected error for negative CONVERSION_POD_PENDING_TIMEOUT")
		}
	})
	t.Run("stale conversion default", func(t *testing.T) {
		unsetenv(t, StaleConversionTimeout)
		m, err := loadMigration(t)
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if m.StaleConversionTimeout != DefaultStaleConversionTimeoutSeconds {
			t.Fatalf("StaleConversionTimeout = %d, want %d", m.StaleConversionTimeout, DefaultStaleConversionTimeoutSeconds)
		}
	})
	t.Run("stale conversion override", func(t *testing.T) {
		t.Setenv(StaleConversionTimeout, "300")
		m, err := loadMigration(t)
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if m.StaleConversionTimeout != 300 {
			t.Fatalf("StaleConversionTimeout = %d, want 300", m.StaleConversionTimeout)
		}
	})
}

func TestMigration_HyperVWarmCopyScratchFactor(t *testing.T) {
	t.Run("default", func(t *testing.T) {
		unsetenv(t, HyperVWarmCopyScratchFactor)
		m, err := loadMigration(t)
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if m.HyperVWarmCopyScratchFactor != DefaultHyperVWarmCopyScratchFactor {
			t.Fatalf("factor = %v, want %v", m.HyperVWarmCopyScratchFactor, DefaultHyperVWarmCopyScratchFactor)
		}
	})
	t.Run("override", func(t *testing.T) {
		t.Setenv(HyperVWarmCopyScratchFactor, "0.5")
		m, err := loadMigration(t)
		if err != nil {
			t.Fatalf("Load() error = %v", err)
		}
		if m.HyperVWarmCopyScratchFactor != 0.5 {
			t.Fatalf("factor = %v, want 0.5", m.HyperVWarmCopyScratchFactor)
		}
	})
	for _, val := range []string{"0", "-0.1", "not-a-number"} {
		t.Run("invalid "+val, func(t *testing.T) {
			t.Setenv(HyperVWarmCopyScratchFactor, val)
			if _, err := loadMigration(t); err == nil {
				t.Fatalf("expected error for HYPERV_WARM_COPY_SCRATCH_FACTOR=%q", val)
			}
		})
	}
}

func TestMigration_NetAppShiftDiskPermsInitResources(t *testing.T) {
	unsetenv(t, NetAppShiftDiskPermsInitRequestsCpu)
	unsetenv(t, NetAppShiftDiskPermsInitRequestsMemory)
	unsetenv(t, NetAppShiftDiskPermsInitLimitsCpu)
	unsetenv(t, NetAppShiftDiskPermsInitLimitsMemory)

	m, err := loadMigration(t)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	defaults := map[string]string{
		"requests cpu":    "10m",
		"requests memory": "32Mi",
		"limits cpu":      "200m",
		"limits memory":   "64Mi",
	}
	got := map[string]string{
		"requests cpu":    m.NetAppShiftDiskPermsInitRequestsCpu,
		"requests memory": m.NetAppShiftDiskPermsInitRequestsMemory,
		"limits cpu":      m.NetAppShiftDiskPermsInitLimitsCpu,
		"limits memory":   m.NetAppShiftDiskPermsInitLimitsMemory,
	}
	if !reflect.DeepEqual(got, defaults) {
		t.Fatalf("NetApp defaults = %#v, want %#v", got, defaults)
	}

	t.Setenv(NetAppShiftDiskPermsInitRequestsCpu, "25m")
	t.Setenv(NetAppShiftDiskPermsInitRequestsMemory, "48Mi")
	t.Setenv(NetAppShiftDiskPermsInitLimitsCpu, "300m")
	t.Setenv(NetAppShiftDiskPermsInitLimitsMemory, "96Mi")
	m, err = loadMigration(t)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if m.NetAppShiftDiskPermsInitRequestsCpu != "25m" ||
		m.NetAppShiftDiskPermsInitRequestsMemory != "48Mi" ||
		m.NetAppShiftDiskPermsInitLimitsCpu != "300m" ||
		m.NetAppShiftDiskPermsInitLimitsMemory != "96Mi" {
		t.Fatalf("NetApp overrides not applied: %#v", m)
	}
}

func TestProviders_AdvancedSettings(t *testing.T) {
	unsetenv(t, ProviderPendingTimeout)
	unsetenv(t, VsphereTagFetchConcurrencyEv)

	var p Providers
	if err := p.Load(); err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if p.ProviderPendingTimeoutSeconds != DefaultProviderPendingTimeoutSeconds {
		t.Fatalf("ProviderPendingTimeoutSeconds = %d, want %d", p.ProviderPendingTimeoutSeconds, DefaultProviderPendingTimeoutSeconds)
	}
	if p.VsphereTagFetchConcurrency != DefaultVsphereTagFetchConcurrency {
		t.Fatalf("VsphereTagFetchConcurrency = %d, want %d", p.VsphereTagFetchConcurrency, DefaultVsphereTagFetchConcurrency)
	}

	t.Setenv(ProviderPendingTimeout, "45")
	t.Setenv(VsphereTagFetchConcurrencyEv, "4")
	var p2 Providers
	if err := p2.Load(); err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if p2.ProviderPendingTimeoutSeconds != 45 {
		t.Fatalf("ProviderPendingTimeoutSeconds = %d, want 45", p2.ProviderPendingTimeoutSeconds)
	}
	if p2.VsphereTagFetchConcurrency != 4 {
		t.Fatalf("VsphereTagFetchConcurrency = %d, want 4", p2.VsphereTagFetchConcurrency)
	}
}

func TestPolicyAgent_WorkerLimit(t *testing.T) {
	unsetenv(t, PolicyAgentWorkerLimit)

	var p PolicyAgent
	if err := p.Load(); err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if p.Limit.Worker != 10 {
		t.Fatalf("Worker = %d, want default 10", p.Limit.Worker)
	}

	t.Setenv(PolicyAgentWorkerLimit, "3")
	var p2 PolicyAgent
	if err := p2.Load(); err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if p2.Limit.Worker != 3 {
		t.Fatalf("Worker = %d, want 3", p2.Limit.Worker)
	}
}

func TestInventory_CORSAllowedOrigins(t *testing.T) {
	unsetenv(t, AllowedOrigins)

	var inv Inventory
	if err := inv.Load(); err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if len(inv.CORS.AllowedOrigins) != 0 {
		t.Fatalf("AllowedOrigins = %#v, want empty", inv.CORS.AllowedOrigins)
	}

	t.Setenv(AllowedOrigins, "https://a.example  https://b.example")
	var inv2 Inventory
	if err := inv2.Load(); err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	want := []string{"https://a.example", "https://b.example"}
	if !reflect.DeepEqual(inv2.CORS.AllowedOrigins, want) {
		t.Fatalf("AllowedOrigins = %#v, want %#v", inv2.CORS.AllowedOrigins, want)
	}
}

func TestInventory_ServiceSchemeOverride(t *testing.T) {
	t.Setenv(Scheme, "http")
	var inv Inventory
	if err := inv.Load(); err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if inv.Scheme != "http" {
		t.Fatalf("Scheme = %q, want http", inv.Scheme)
	}
}

// TestMigration_SnapshotRemovalSettings pins the env names of the
// snapshot removal knobs.
func TestMigration_SnapshotRemovalSettings(t *testing.T) {
	tests := []struct {
		name string
		env  string
		get  func(*Migration) int
		def  int
		over int
	}{
		{"removal timeout", "SNAPSHOT_REMOVAL_TIMEOUT_MINUTES", func(m *Migration) int { return m.SnapshotRemovalTimeout }, 120, 45},
		{"status check rate", "SNAPSHOT_STATUS_CHECK_RATE_SECONDS", func(m *Migration) int { return m.SnapshotStatusCheckRate }, 10, 15},
	}

	for _, tt := range tests {
		t.Run(tt.name+" default", func(t *testing.T) {
			unsetenv(t, tt.env)
			m, err := loadMigration(t)
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if got := tt.get(m); got != tt.def {
				t.Fatalf("%s = %d, want default %d", tt.env, got, tt.def)
			}
		})
		t.Run(tt.name+" override", func(t *testing.T) {
			t.Setenv(tt.env, strconv.Itoa(tt.over))
			m, err := loadMigration(t)
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if got := tt.get(m); got != tt.over {
				t.Fatalf("%s = %d, want %d", tt.env, got, tt.over)
			}
		})
	}
}
