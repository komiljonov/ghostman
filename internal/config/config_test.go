package config

import (
	"log/slog"
	"os"
	"strings"
	"testing"
)

const testDatabaseURL = "postgres://user:pass@localhost:5432/ghostman?sslmode=disable"

// configVars is every variable Load reads.
var configVars = []string{"DATABASE_URL", "ENV", "PORT", "LOG_LEVEL", "HOOKS_DOMAINS", "RELEASES_DIR", "RELEASE_TOKEN", "ADMIN_EMAILS", "ANALYTICS_TZ"}

// clearEnv removes the config variables for the duration of the test, so the
// results do not depend on the caller's environment. `task test` loads .env, so
// without this the tests would see the developer's local values.
func clearEnv(t *testing.T) {
	t.Helper()

	for _, key := range configVars {
		// t.Setenv registers the restore-on-cleanup; Unsetenv then makes the
		// variable genuinely absent, which t.Setenv alone cannot express.
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatalf("unsetting %s: %v", key, err)
		}
	}
}

func TestLoadDefaults(t *testing.T) {
	clearEnv(t)
	t.Setenv("DATABASE_URL", testDatabaseURL)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}

	if cfg.Env != EnvDev {
		t.Errorf("Env = %q, want %q", cfg.Env, EnvDev)
	}

	if cfg.Port != 8080 {
		t.Errorf("Port = %d, want 8080", cfg.Port)
	}

	if cfg.LogLevel != "info" {
		t.Errorf("LogLevel = %q, want %q", cfg.LogLevel, "info")
	}

	if cfg.Addr() != ":8080" {
		t.Errorf("Addr() = %q, want %q", cfg.Addr(), ":8080")
	}

	if cfg.IsProd() {
		t.Error("IsProd() = true, want false")
	}
}

func TestLoadProd(t *testing.T) {
	clearEnv(t)
	t.Setenv("DATABASE_URL", testDatabaseURL)
	t.Setenv("ENV", "PROD") // case and surrounding space are normalised
	t.Setenv("LOG_LEVEL", " warn ")
	t.Setenv("PORT", "9000")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}

	if !cfg.IsProd() {
		t.Error("IsProd() = false, want true")
	}

	if cfg.SlogLevel() != slog.LevelWarn {
		t.Errorf("SlogLevel() = %v, want %v", cfg.SlogLevel(), slog.LevelWarn)
	}

	if cfg.Addr() != ":9000" {
		t.Errorf("Addr() = %q, want %q", cfg.Addr(), ":9000")
	}
}

func TestLoadInvalid(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		wantErr string
	}{
		{
			name:    "missing database url",
			env:     map[string]string{},
			wantErr: "DATABASE_URL",
		},
		{
			name:    "unknown env",
			env:     map[string]string{"DATABASE_URL": testDatabaseURL, "ENV": "staging"},
			wantErr: "invalid ENV",
		},
		{
			name:    "port out of range",
			env:     map[string]string{"DATABASE_URL": testDatabaseURL, "PORT": "70000"},
			wantErr: "invalid PORT",
		},
		{
			name:    "unknown log level",
			env:     map[string]string{"DATABASE_URL": testDatabaseURL, "LOG_LEVEL": "verbose"},
			wantErr: "invalid LOG_LEVEL",
		},
		{
			name:    "unknown analytics time zone",
			env:     map[string]string{"DATABASE_URL": testDatabaseURL, "ANALYTICS_TZ": "Mars/Olympus"},
			wantErr: "invalid ANALYTICS_TZ",
		},
		{
			name:    "local analytics time zone",
			env:     map[string]string{"DATABASE_URL": testDatabaseURL, "ANALYTICS_TZ": "Local"},
			wantErr: "invalid ANALYTICS_TZ",
		},
		{
			name:    "admin email without a domain",
			env:     map[string]string{"DATABASE_URL": testDatabaseURL, "ADMIN_EMAILS": "me@"},
			wantErr: "invalid ADMIN_EMAILS entry",
		},
		{
			name:    "short release token",
			env:     map[string]string{"DATABASE_URL": testDatabaseURL, "RELEASE_TOKEN": "short"},
			wantErr: "RELEASE_TOKEN is too short",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearEnv(t)
			for k, v := range tt.env {
				t.Setenv(k, v)
			}

			_, err := Load()
			if err == nil {
				t.Fatalf("Load() = nil, want error containing %q", tt.wantErr)
			}

			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Load() error = %q, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestLoadHooksDomains(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    []string
		wantErr string
	}{
		{name: "unset is off", raw: "", want: []string{}},
		{name: "order kept, first is the default", raw: "ear.ghostman.uz,hook.ghostman.uz", want: []string{"ear.ghostman.uz", "hook.ghostman.uz"}},
		{name: "trimmed and lowercased", raw: "  Ear.Ghostman.UZ , HOOK.ghostman.uz ", want: []string{"ear.ghostman.uz", "hook.ghostman.uz"}},
		{name: "empty entries and repeats dropped", raw: "a.test,,a.test, ,b.test", want: []string{"a.test", "b.test"}},
		{name: "scheme or path refused", raw: "https://hook.test", wantErr: "invalid HOOKS_DOMAINS entry"},
		{name: "inner whitespace refused", raw: "hook .test", wantErr: "invalid HOOKS_DOMAINS entry"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearEnv(t)
			t.Setenv("DATABASE_URL", testDatabaseURL)
			if tt.raw != "" {
				t.Setenv("HOOKS_DOMAINS", tt.raw)
			}

			cfg, err := Load()
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Load() error = %v, want it to contain %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() error: %v", err)
			}
			if strings.Join(cfg.HooksDomains, ",") != strings.Join(tt.want, ",") {
				t.Errorf("HooksDomains = %q, want %q", cfg.HooksDomains, tt.want)
			}
		})
	}
}

func TestLoadReleases(t *testing.T) {
	clearEnv(t)
	t.Setenv("DATABASE_URL", testDatabaseURL)

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ReleasesEnabled() {
		t.Error("releases enabled with nothing configured")
	}

	token := strings.Repeat("k", 32)
	t.Setenv("RELEASES_DIR", " /srv/releases ")
	t.Setenv("RELEASE_TOKEN", token)
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.ReleasesEnabled() || cfg.ReleasesDir != "/srv/releases" || cfg.ReleaseToken != token {
		t.Errorf("cfg = %q / token set %v, want enabled with the trimmed dir", cfg.ReleasesDir, cfg.ReleaseToken == token)
	}
	// The secret does not linger in the environment.
	if _, set := os.LookupEnv("RELEASE_TOKEN"); set {
		t.Error("RELEASE_TOKEN is still in the environment after Load")
	}
}

func TestLoadAdmin(t *testing.T) {
	clearEnv(t)
	t.Setenv("DATABASE_URL", testDatabaseURL)

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.AdminEmails) != 0 || cfg.AnalyticsTZ != "UTC" {
		t.Errorf("defaults: AdminEmails = %q, AnalyticsTZ = %q; want none and UTC", cfg.AdminEmails, cfg.AnalyticsTZ)
	}

	t.Setenv("ADMIN_EMAILS", " Me@Example.com ,, me@example.com, ops@example.com ")
	t.Setenv("ANALYTICS_TZ", " Asia/Tashkent ")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(cfg.AdminEmails, ",") != "me@example.com,ops@example.com" {
		t.Errorf("AdminEmails = %q, want lowercased, trimmed, deduplicated", cfg.AdminEmails)
	}
	if cfg.AnalyticsTZ != "Asia/Tashkent" {
		t.Errorf("AnalyticsTZ = %q", cfg.AnalyticsTZ)
	}
}
