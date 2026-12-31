// Package config loads the content service's runtime configuration from flags and the environment.
package config

import (
	"flag"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
)

const (
	defaultDataDir        = "/data"
	defaultMaxBlobSize    = 256 << 20
	defaultMediaURL       = "http://127.0.0.1:18200"
	defaultTrustedProxies = "127.0.0.1/32,::1/128"
)

type S3 struct {
	Endpoint, InternalEndpoint, Region string
	Bucket                             string
	AccessKey, SecretKey               string
}

var bucketName = regexp.MustCompile("^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$")

func origin(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", fmt.Errorf("S3 endpoint must be an http(s) origin without credentials, path, query or fragment")
	}
	return u.Scheme + "://" + strings.ToLower(u.Host), nil
}

// Config is the service configuration. It is loaded once at startup and is read-only afterwards.
type Config struct {
	Addr            string
	DataDir         string
	AllowedOrigins  []string
	S3              S3
	MaxBlobSize     int64
	MediaServiceURL string
	TrustedProxies  []netip.Prefix
}

// Load reads configuration from flags and the process environment. Flags override
// their corresponding environment variables, which override defaults.
func Load(args ...string) (Config, error) {
	fs := flag.NewFlagSet("content-service", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)

	var cfg Config
	s3 := &cfg.S3
	fs.StringVar(&s3.Endpoint, "s3-endpoint", os.Getenv("S3_ENDPOINT"), "public download origin (env S3_ENDPOINT)")
	fs.StringVar(&s3.InternalEndpoint, "s3-internal-endpoint", os.Getenv("S3_INTERNAL_ENDPOINT"), "storage and MS source origin, defaults to S3_ENDPOINT (env S3_INTERNAL_ENDPOINT)")
	fs.StringVar(&s3.Region, "s3-region", envOr("S3_REGION", "us-east-1"), "signing region (env S3_REGION)")
	fs.StringVar(&s3.Bucket, "s3-bucket", envOr("S3_BUCKET", "content-blob"), "content bucket (env S3_BUCKET)")
	fs.StringVar(&s3.AccessKey, "s3-access-key", "", "S3 access key (env S3_ACCESS_KEY)")
	fs.StringVar(&s3.SecretKey, "s3-secret-key", "", "S3 secret key (env S3_SECRET_KEY)")
	dataDir := fs.String("data-dir", envOr("DATA_DIR", defaultDataDir), "directory containing config.json (env DATA_DIR)")
	allowedOrigins := fs.String("allowed-origins", os.Getenv("ALLOWED_ORIGINS"), "comma-separated browser CORS origins; empty means same-origin (env ALLOWED_ORIGINS)")
	maxBlobSize := fs.String("max-blob-size", envOr("MAX_BLOB_SIZE", strconv.FormatInt(defaultMaxBlobSize, 10)), "maximum request body size in bytes (env MAX_BLOB_SIZE)")
	mediaServiceURL := fs.String("media-service-url", envOr("MEDIA_SERVICE_URL", defaultMediaURL), "absolute http(s) base URL of the media service (env MEDIA_SERVICE_URL)")
	host := fs.String("host", os.Getenv("HOST"), "listen host (env HOST)")
	port := fs.String("port", envOr("PORT", "8080"), "listen port (env PORT)")
	trustedProxies := fs.String("trusted-proxies", envOr("TRUSTED_PROXIES", defaultTrustedProxies), "comma-separated trusted proxy IPs or CIDRs (env TRUSTED_PROXIES)")
	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	if fs.NArg() != 0 {
		return Config{}, fmt.Errorf("unexpected positional arguments: %q", fs.Args())
	}

	if s3.AccessKey == "" {
		s3.AccessKey = os.Getenv("S3_ACCESS_KEY")
	}
	if s3.SecretKey == "" {
		s3.SecretKey = os.Getenv("S3_SECRET_KEY")
	}
	if s3.AccessKey == "" || s3.SecretKey == "" || s3.Region == "" {
		return Config{}, fmt.Errorf("S3_ACCESS_KEY, S3_SECRET_KEY and S3_REGION are required")
	}
	if !bucketName.MatchString(s3.Bucket) {
		return Config{}, fmt.Errorf("invalid S3 bucket name (3-63 lowercase letters, digits or hyphens)")
	}
	var err error
	if s3.Endpoint, err = origin(s3.Endpoint); err != nil {
		return Config{}, fmt.Errorf("S3_ENDPOINT: %w", err)
	}
	if s3.InternalEndpoint == "" {
		s3.InternalEndpoint = s3.Endpoint
	} else if s3.InternalEndpoint, err = origin(s3.InternalEndpoint); err != nil {
		return Config{}, fmt.Errorf("S3_INTERNAL_ENDPOINT: %w", err)
	}

	cfg.DataDir = *dataDir
	if cfg.DataDir == "" {
		cfg.DataDir = defaultDataDir
	}

	for _, origin := range strings.Split(*allowedOrigins, ",") {
		if origin = strings.TrimSpace(origin); origin != "" {
			cfg.AllowedOrigins = append(cfg.AllowedOrigins, origin)
		}
	}

	cfg.MaxBlobSize = defaultMaxBlobSize
	if raw := strings.TrimSpace(*maxBlobSize); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n <= 0 {
			return cfg, fmt.Errorf("--max-blob-size / MAX_BLOB_SIZE must be a positive integer, got %q", raw)
		}
		cfg.MaxBlobSize = n
	}

	cfg.MediaServiceURL = strings.TrimSpace(*mediaServiceURL)
	if err := validateMediaServiceURL(cfg.MediaServiceURL); err != nil {
		return cfg, err
	}

	listenAddress, err := validateHostPort(strings.TrimSpace(*host), strings.TrimSpace(*port))
	if err != nil {
		return cfg, err
	}
	cfg.Addr = listenAddress

	proxies, err := parseTrustedProxies(*trustedProxies)
	if err != nil {
		return cfg, err
	}
	cfg.TrustedProxies = proxies

	return cfg, nil
}

func validateHostPort(host, port string) (string, error) {
	if host != "" && net.ParseIP(host) == nil {
		return "", fmt.Errorf("HOST / --host must be a valid IP address, got %q", host)
	}
	if port == "" {
		port = "8080"
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "", fmt.Errorf("PORT / --port must be an integer in 1..65535, got %q", port)
	}
	return net.JoinHostPort(host, strconv.Itoa(n)), nil
}

func envOr(name, fallback string) string {
	if value, ok := os.LookupEnv(name); ok && value != "" {
		return value
	}
	return fallback
}

func validateMediaServiceURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("MEDIA_SERVICE_URL must be an absolute http(s) URL, got %q", raw)
	}
	return nil
}

func parseTrustedProxies(raw string) ([]netip.Prefix, error) {
	var proxies []netip.Prefix
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if strings.Contains(entry, "/") {
			prefix, err := netip.ParsePrefix(entry)
			if err != nil {
				return nil, fmt.Errorf("TRUSTED_PROXIES / --trusted-proxies: invalid prefix %q", entry)
			}
			proxies = append(proxies, prefix.Masked())
			continue
		}
		addr, err := netip.ParseAddr(entry)
		if err != nil {
			return nil, fmt.Errorf("TRUSTED_PROXIES / --trusted-proxies: invalid address %q", entry)
		}
		addr = addr.Unmap()
		proxies = append(proxies, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return proxies, nil
}
