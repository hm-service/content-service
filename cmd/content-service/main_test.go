package main

import (
	"os"
	"testing"
)

func TestLoadConfigRemovesS3SecretFromEnvironment(t *testing.T) {
	for _, name := range []string{
		"S3_INTERNAL_ENDPOINT", "S3_BUCKET", "DATA_DIR", "ALLOWED_ORIGINS", "MAX_BLOB_SIZE", "MEDIA_SERVICE_URL",
		"HOST", "PORT", "TRUSTED_PROXIES",
	} {
		t.Setenv(name, "")
	}
	t.Setenv("S3_SECRET_KEY", "secret-signature-key")

	t.Setenv("S3_ENDPOINT", "http://s3")
	t.Setenv("S3_ACCESS_KEY", "test")
	cfg, err := loadConfig(nil)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.S3.SecretKey != "secret-signature-key" {
		t.Fatal("credentials not loaded")
	}
	if _, present := os.LookupEnv("S3_SECRET_KEY"); present {
		t.Error("S3_SECRET_KEY remains in the process environment")
	}
}
