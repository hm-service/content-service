package config

import (
	"errors"
	"flag"
	"net/netip"
	"slices"
	"testing"
)

func setCleanEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		"URL_SIGNATURE_KEY", "DATA_DIR", "ALLOWED_ORIGINS", "MAX_BLOB_SIZE",
		"MEDIA_SERVICE_URL", "ADDR", "ASPNETCORE_URLS", "HOST", "PORT", "TRUSTED_PROXIES",
	} {
		t.Setenv(name, "")
	}
}

func TestLoadUsesURLSignatureKeyVerbatimASCII(t *testing.T) {
	setCleanEnv(t)
	t.Setenv("URL_SIGNATURE_KEY", "content-service-webapi-test-key!")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if string(cfg.SignatureKey) != "content-service-webapi-test-key!" {
		t.Fatalf("signature key = %q, want the env text verbatim", cfg.SignatureKey)
	}
	if cfg.MediaServiceURL != "http://127.0.0.1:18200" {
		t.Fatalf("MediaServiceURL = %q, want the default", cfg.MediaServiceURL)
	}
	if cfg.Addr != ":8080" {
		t.Fatalf("Addr = %q, want :8080", cfg.Addr)
	}
	wantProxies := []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32"), netip.MustParsePrefix("::1/128")}
	if !slices.Equal(cfg.TrustedProxies, wantProxies) {
		t.Fatalf("TrustedProxies = %v, want %v", cfg.TrustedProxies, wantProxies)
	}

	// A base64-looking value is a key in its own right, never decoded.
	t.Setenv("URL_SIGNATURE_KEY", "Y29udGVudC1zZXJ2aWNlLXdlYmFwaS10ZXN0LWtleSE=")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if string(cfg.SignatureKey) != "Y29udGVudC1zZXJ2aWNlLXdlYmFwaS10ZXN0LWtleSE=" {
		t.Fatalf("signature key was transformed: %q", cfg.SignatureKey)
	}
}

func TestLoadRejectsEmptySignatureKey(t *testing.T) {
	setCleanEnv(t)
	if _, err := Load(); err == nil {
		t.Fatal("Load accepted an empty URL_SIGNATURE_KEY")
	}
}

func TestLoadValidatesMediaServiceURL(t *testing.T) {
	setCleanEnv(t)
	t.Setenv("URL_SIGNATURE_KEY", "test-key")
	cases := []struct {
		raw string
		ok  bool
	}{
		{"http://127.0.0.1:18200", true},
		{"https://media.example/api", true},
		{"media:8080", false},
		{"/media", false},
		{"ftp://media.example", false},
		{"http://", false},
		{"://bad", false},
	}
	for _, tc := range cases {
		t.Setenv("MEDIA_SERVICE_URL", tc.raw)
		cfg, err := Load()
		if tc.ok && (err != nil || cfg.MediaServiceURL != tc.raw) {
			t.Errorf("Load with MEDIA_SERVICE_URL=%q = (%q, %v), want success", tc.raw, cfg.MediaServiceURL, err)
		}
		if !tc.ok && err == nil {
			t.Errorf("Load accepted MEDIA_SERVICE_URL=%q", tc.raw)
		}
	}
}

func TestLoadCLIOverridesEnv(t *testing.T) {
	setCleanEnv(t)
	t.Setenv("URL_SIGNATURE_KEY", "env-key")
	t.Setenv("DATA_DIR", "/env/data")
	t.Setenv("ALLOWED_ORIGINS", "http://env.test")
	t.Setenv("MAX_BLOB_SIZE", "12345")
	t.Setenv("MEDIA_SERVICE_URL", "http://env-media:18200")
	t.Setenv("ADDR", "127.0.0.1:9000")
	t.Setenv("TRUSTED_PROXIES", "192.0.2.1")

	cfg, err := Load(
		"--url-signature-key", "cli-key",
		"--data-dir", "/cli/data",
		"--allowed-origins", "https://cli.test, http://cli2.test",
		"--max-blob-size", "54321",
		"--media-service-url", "https://cli-media.test/base",
		"--addr", "0.0.0.0:9091",
		"--trusted-proxies", "198.51.100.0/24, 2001:db8::1",
	)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if string(cfg.SignatureKey) != "cli-key" || cfg.DataDir != "/cli/data" {
		t.Fatalf("signature/data flags did not override env: %+v", cfg)
	}
	if !slices.Equal(cfg.AllowedOrigins, []string{"https://cli.test", "http://cli2.test"}) {
		t.Fatalf("AllowedOrigins = %#v", cfg.AllowedOrigins)
	}
	if cfg.MaxBlobSize != 54321 || cfg.MediaServiceURL != "https://cli-media.test/base" || cfg.Addr != "0.0.0.0:9091" {
		t.Fatalf("unexpected config: %+v", cfg)
	}
	wantProxies := []netip.Prefix{netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("2001:db8::1/128")}
	if !slices.Equal(cfg.TrustedProxies, wantProxies) {
		t.Fatalf("TrustedProxies = %v, want %v", cfg.TrustedProxies, wantProxies)
	}
}

func TestLoadAddressFlags(t *testing.T) {
	setCleanEnv(t)
	t.Setenv("URL_SIGNATURE_KEY", "key")
	cfg, err := Load("--host", "127.0.0.1", "--port", "9090")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Addr != "127.0.0.1:9090" {
		t.Fatalf("Addr = %q, want 127.0.0.1:9090", cfg.Addr)
	}

	cfg, err = Load("--aspnetcore-urls", "http://127.0.0.1:7000;https://ignored.test")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Addr != "127.0.0.1:7000" {
		t.Fatalf("Addr = %q, want the first ASP.NET Core URL host", cfg.Addr)
	}
}

func TestLoadTrustedProxiesValidation(t *testing.T) {
	setCleanEnv(t)
	t.Setenv("URL_SIGNATURE_KEY", "key")
	for _, raw := range []string{"not-an-ip", "127.0.0.1/99"} {
		t.Setenv("TRUSTED_PROXIES", raw)
		if _, err := Load(); err == nil {
			t.Errorf("Load accepted TRUSTED_PROXIES=%q", raw)
		}
	}
	cfg, err := Load("--trusted-proxies", "")
	if err != nil {
		t.Fatalf("Load with explicitly empty trusted proxies: %v", err)
	}
	if len(cfg.TrustedProxies) != 0 {
		t.Fatalf("TrustedProxies = %v, want empty", cfg.TrustedProxies)
	}
}

func TestLoadHelpAndBadFlags(t *testing.T) {
	setCleanEnv(t)
	if _, err := Load("--help"); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("Load(--help) error = %v, want flag.ErrHelp", err)
	}
	for _, args := range [][]string{
		{"--max-blob-size", "0"},
		{"--max-blob-size", "lots"},
		{"positional"},
	} {
		t.Setenv("URL_SIGNATURE_KEY", "key")
		if _, err := Load(args...); err == nil {
			t.Errorf("Load(%q) succeeded", args)
		}
	}
}

func TestLoadCLIOverridesInvalidEnv(t *testing.T) {
	setCleanEnv(t)
	t.Setenv("URL_SIGNATURE_KEY", "key")
	t.Setenv("MAX_BLOB_SIZE", "bad")
	cfg, err := Load("--max-blob-size", "42")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.MaxBlobSize != 42 {
		t.Fatalf("MaxBlobSize = %d, want 42", cfg.MaxBlobSize)
	}
}

func TestASCIIKeyReplacesNonASCII(t *testing.T) {
	if got := string(asciiBytes("clé!")); got != "cl?!" {
		t.Fatalf("asciiBytes = %q, want %q", got, "cl?!")
	}
}

func TestLoadValidatesHostAndPort(t *testing.T) {
	cases := []struct {
		name, key, value string
	}{
		{"host name", "HOST", "localhost"},
		{"host malformed", "HOST", "999.0.0.1"},
		{"host multiple", "HOST", "127.0.0.1,::1"},
		{"port zero", "PORT", "0"},
		{"port high", "PORT", "65536"},
		{"port text", "PORT", "http"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setCleanEnv(t)
			t.Setenv("URL_SIGNATURE_KEY", "key")
			t.Setenv(tc.key, tc.value)
			if _, err := Load(); err == nil {
				t.Fatalf("Load accepted %s=%q", tc.key, tc.value)
			}
		})
	}

	setCleanEnv(t)
	t.Setenv("URL_SIGNATURE_KEY", "key")
	cfg, err := Load("--host", "::1", "--port", "9090")
	if err != nil {
		t.Fatalf("Load with IPv6 host: %v", err)
	}
	if cfg.Addr != "[::1]:9090" {
		t.Fatalf("Addr = %q, want [::1]:9090", cfg.Addr)
	}

	t.Setenv("HOST", "localhost")
	t.Setenv("PORT", "0")
	cfg, err = Load("--host", "127.0.0.1", "--port", "9091")
	if err != nil {
		t.Fatalf("Load with CLI host/port override: %v", err)
	}
	if cfg.Addr != "127.0.0.1:9091" {
		t.Fatalf("Addr = %q, want 127.0.0.1:9091", cfg.Addr)
	}
}
