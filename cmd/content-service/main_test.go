package main

import (
	"os"
	"testing"
)

func TestLoadConfigRemovesSignatureKeyFromEnvironment(t *testing.T) {
	for _, name := range []string{
		"DATA_DIR", "ALLOWED_ORIGINS", "MAX_BLOB_SIZE", "MEDIA_SERVICE_URL",
		"ADDR", "ASPNETCORE_URLS", "HOST", "PORT", "TRUSTED_PROXIES",
	} {
		t.Setenv(name, "")
	}
	t.Setenv("URL_SIGNATURE_KEY", "secret-signature-key")

	cfg, err := loadConfig(nil)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if string(cfg.SignatureKey) != "secret-signature-key" {
		t.Fatalf("signature key = %q", cfg.SignatureKey)
	}
	if _, present := os.LookupEnv("URL_SIGNATURE_KEY"); present {
		t.Fatal("URL_SIGNATURE_KEY remains in the process environment")
	}
}
