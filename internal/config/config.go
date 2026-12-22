// Package config loads the content service's runtime configuration from flags and the environment.
package config

import (
	"flag"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
)

const (
	defaultDataDir        = "/data"
	defaultMaxBlobSize    = 256 << 20
	defaultMediaURL       = "http://127.0.0.1:18200"
	defaultTrustedProxies = "127.0.0.1/32,::1/128"
)

// Config is the service configuration. It is loaded once at startup and is read-only afterwards.
type Config struct {
	Addr            string
	DataDir         string
	AllowedOrigins  []string
	SignatureKey    []byte
	MaxBlobSize     int64
	MediaServiceURL string
	TrustedProxies  []netip.Prefix
}

// Load reads configuration from flags and the process environment. Flags override
// their corresponding environment variables, which override defaults.
func Load(args ...string) (Config, error) {
	fs := flag.NewFlagSet("content-service", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)

	urlSignatureKey := fs.String("url-signature-key", os.Getenv("URL_SIGNATURE_KEY"), "URL signature key, used verbatim as ASCII bytes (env URL_SIGNATURE_KEY)")
	dataDir := fs.String("data-dir", envOr("DATA_DIR", defaultDataDir), "data directory for blobs, temp files, and the cache database (env DATA_DIR)")
	allowedOrigins := fs.String("allowed-origins", os.Getenv("ALLOWED_ORIGINS"), "comma-separated browser CORS origins; empty means same-origin (env ALLOWED_ORIGINS)")
	maxBlobSize := fs.String("max-blob-size", envOr("MAX_BLOB_SIZE", strconv.FormatInt(defaultMaxBlobSize, 10)), "maximum request body size in bytes (env MAX_BLOB_SIZE)")
	mediaServiceURL := fs.String("media-service-url", envOr("MEDIA_SERVICE_URL", defaultMediaURL), "absolute http(s) base URL of the media service (env MEDIA_SERVICE_URL)")
	addr := fs.String("addr", strings.TrimSpace(os.Getenv("ADDR")), "listen address in host:port form (env ADDR)")
	aspnetcoreURLs := fs.String("aspnetcore-urls", os.Getenv("ASPNETCORE_URLS"), "semicolon-separated listen URLs used when addr is empty (env ASPNETCORE_URLS)")
	host := fs.String("host", os.Getenv("HOST"), "listen host used when addr is empty (env HOST)")
	port := fs.String("port", envOr("PORT", "8080"), "listen port used when addr is empty (env PORT)")
	trustedProxies := fs.String("trusted-proxies", envOr("TRUSTED_PROXIES", defaultTrustedProxies), "comma-separated trusted proxy IPs or CIDRs (env TRUSTED_PROXIES)")
	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	if fs.NArg() != 0 {
		return Config{}, fmt.Errorf("unexpected positional arguments: %q", fs.Args())
	}

	var cfg Config
	if *urlSignatureKey == "" {
		return cfg, fmt.Errorf("URL_SIGNATURE_KEY / --url-signature-key must be set")
	}
	cfg.SignatureKey = asciiBytes(*urlSignatureKey)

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

	listenAddress, err := listenAddr(*addr, *aspnetcoreURLs, *host, *port)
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

// listenAddr resolves the TCP address from addr, the ASP.NET Core compatible
// ASPNETCORE_URLS value, or host/port.
func listenAddr(addr, aspnetcoreURLs, host, port string) (string, error) {
	if addr := strings.TrimSpace(addr); addr != "" {
		return addr, nil
	}
	if urls := strings.TrimSpace(aspnetcoreURLs); urls != "" {
		for _, entry := range strings.Split(urls, ";") {
			u, err := url.Parse(strings.TrimSpace(entry))
			if err == nil && u.Host != "" {
				return u.Host, nil
			}
		}
	}
	return validateHostPort(strings.TrimSpace(host), strings.TrimSpace(port))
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

// asciiBytes mirrors .NET Encoding.ASCII.GetBytes: characters outside ASCII are
// replaced with '?'. The environment variable text is the key itself; it is
// never base64-decoded.
func asciiBytes(s string) []byte {
	out := make([]byte, 0, len(s))
	for _, r := range s {
		if r <= 0x7F {
			out = append(out, byte(r))
		} else {
			out = append(out, '?')
		}
	}
	return out
}
