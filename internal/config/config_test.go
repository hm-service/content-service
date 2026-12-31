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
		"S3_SECRET_KEY", "S3_INTERNAL_ENDPOINT", "S3_REGION", "S3_BUCKET", "DATA_DIR", "ALLOWED_ORIGINS", "MAX_BLOB_SIZE",
		"MEDIA_SERVICE_URL", "HOST", "PORT", "TRUSTED_PROXIES",
	} {
		t.Setenv(name, "")
	}
	t.Setenv("S3_ENDPOINT", "http://s3:8333/")
	t.Setenv("S3_ACCESS_KEY", "access")
	t.Setenv("S3_SECRET_KEY", "secret")
}

func TestS3Config(t *testing.T) {
	setCleanEnv(t)
	c, e := Load()
	if e != nil || c.S3.Bucket != "content-blob" || c.S3.InternalEndpoint != "http://s3:8333" {
		t.Fatal(c, e)
	}
	for _, arg := range []string{"--s3-endpoint=https://secret@host", "--s3-endpoint=http://host/path", "--s3-internal-endpoint=file:///x", "--s3-bucket=../x", "--s3-bucket=ab"} {
		if _, e := Load(arg); e == nil {
			t.Error(arg)
		}
	}
	t.Setenv("S3_SECRET_KEY", "")
	if _, e := Load(); e == nil {
		t.Error("missing secret accepted")
	}
}

func TestLoadValidatesMediaServiceURL(t *testing.T) {
	setCleanEnv(t)
	t.Setenv("S3_SECRET_KEY", "test-key")
	cases := []struct {
		raw string
		ok  bool
	}{
		{"http://127.0.0.1:18020", true},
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
	t.Setenv("S3_SECRET_KEY", "env-key")
	t.Setenv("DATA_DIR", "/env/data")
	t.Setenv("ALLOWED_ORIGINS", "http://env.test")
	t.Setenv("MAX_BLOB_SIZE", "12345")
	t.Setenv("MEDIA_SERVICE_URL", "http://env-media:18020")
	t.Setenv("HOST", "127.0.0.1")
	t.Setenv("PORT", "9000")
	t.Setenv("TRUSTED_PROXIES", "192.0.2.1")

	cfg, err := Load(
		"--s3-secret-key", "cli-key",
		"--data-dir", "/cli/data",
		"--allowed-origins", "https://cli.test, http://cli2.test",
		"--max-blob-size", "54321",
		"--media-service-url", "https://cli-media.test/base",
		"--host", "0.0.0.0",
		"--port", "9091",
		"--trusted-proxies", "198.51.100.0/24, 2001:db8::1",
	)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if string(cfg.S3.SecretKey) != "cli-key" || cfg.DataDir != "/cli/data" {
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
	t.Setenv("S3_SECRET_KEY", "key")
	cfg, err := Load("--host", "127.0.0.1", "--port", "9090")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Addr != "127.0.0.1:9090" {
		t.Fatalf("Addr = %q, want 127.0.0.1:9090", cfg.Addr)
	}
}

func TestLoadIgnoresRemovedListenSettings(t *testing.T) {
	setCleanEnv(t)
	t.Setenv("S3_SECRET_KEY", "key")
	t.Setenv("ADDR", "127.0.0.1:9000")
	t.Setenv("ASPNETCORE_URLS", "http://127.0.0.1:7000")
	t.Setenv("HOST", "127.0.0.1")
	t.Setenv("PORT", "9001")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Addr != "127.0.0.1:9001" {
		t.Fatalf("Addr = %q, want 127.0.0.1:9001 from HOST/PORT", cfg.Addr)
	}
	for _, arg := range []string{"addr", "aspnetcore-urls"} {
		if _, err := Load("--"+arg, "127.0.0.1:9002"); err == nil {
			t.Fatalf("Load accepted removed flag --%s", arg)
		}
	}
}

func TestLoadTrustedProxiesValidation(t *testing.T) {
	setCleanEnv(t)
	t.Setenv("S3_SECRET_KEY", "key")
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
		t.Setenv("S3_SECRET_KEY", "key")
		if _, err := Load(args...); err == nil {
			t.Errorf("Load(%q) succeeded", args)
		}
	}
}

func TestLoadCLIOverridesInvalidEnv(t *testing.T) {
	setCleanEnv(t)
	t.Setenv("S3_SECRET_KEY", "key")
	t.Setenv("MAX_BLOB_SIZE", "bad")
	cfg, err := Load("--max-blob-size", "42")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.MaxBlobSize != 42 {
		t.Fatalf("MaxBlobSize = %d, want 42", cfg.MaxBlobSize)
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
			t.Setenv("S3_SECRET_KEY", "key")
			t.Setenv(tc.key, tc.value)
			if _, err := Load(); err == nil {
				t.Fatalf("Load accepted %s=%q", tc.key, tc.value)
			}
		})
	}

	setCleanEnv(t)
	t.Setenv("S3_SECRET_KEY", "key")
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

func TestBucketSelection(t *testing.T) {
	setCleanEnv(t)
	t.Setenv("S3_BUCKET", "temp")
	cfg, err := Load()
	if err != nil || cfg.S3.Bucket != "temp" {
		t.Fatal("bucket from environment", err)
	}
	cfg, err = Load("--s3-bucket", "override")
	if err != nil || cfg.S3.Bucket != "override" {
		t.Fatal("bucket from flag", err)
	}
}

func TestS3EndpointSelection(t *testing.T) {
	setCleanEnv(t)
	t.Setenv("S3_ENDPOINT", "https://download.example/")
	t.Setenv("S3_INTERNAL_ENDPOINT", "http://storage:8333/")
	cfg, err := Load()
	if err != nil || cfg.S3.Endpoint != "https://download.example" || cfg.S3.InternalEndpoint != "http://storage:8333" {
		t.Fatal("unexpected public or internal endpoint", err)
	}
	cfg, err = Load("--s3-endpoint=https://cdn.example", "--s3-internal-endpoint=http://s3")
	if err != nil || cfg.S3.Endpoint != "https://cdn.example" || cfg.S3.InternalEndpoint != "http://s3" {
		t.Fatal("unexpected endpoint flag precedence", err)
	}
	t.Setenv("S3_ENDPOINT", "")
	if _, err := Load(); err == nil {
		t.Fatal("accepted internal endpoint alone")
	}
}
