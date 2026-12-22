// Package media is an HTTP client for the stateless media function service.
package media

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// DefaultContentType is used when the media service cannot classify a source.
const DefaultContentType = "application/octet-stream"

// mediaRequestTimeout leaves a small margin beyond the media service's default
// request timeout so that a stuck media call cannot pin a content request forever.
const mediaRequestTimeout = 150 * time.Second

var (
	// ErrNotFound means the media service could not fetch the source (404).
	ErrNotFound = errors.New("media: source not found")
	// ErrUnprocessable means the source is deterministically unusable (422).
	ErrUnprocessable = errors.New("media: source cannot be processed")
	// ErrUnavailable covers transport failures, timeouts, and other non-2xx responses.
	ErrUnavailable = errors.New("media: service unavailable")
)

// Source is an absolute URL the media service may download.
type Source string

// SourceFunc signs a fresh source URL for the given blob. It is resolved just
// before each media-service request so queued work never receives an expired URL.
type SourceFunc func(sha string) Source

// Client calls the media service over HTTP. It holds no content caches; they
// remain in the content service.
type Client struct {
	base *url.URL
	http *http.Client
}

// NewClient returns a client rooted at a base URL such as http://127.0.0.1:18200.
func NewClient(baseURL string) (*Client, error) {
	u, err := url.Parse(baseURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("media service URL must be an absolute http(s) URL, got %q", baseURL)
	}
	if u.Path == "" {
		u.Path = "/"
	} else if !strings.HasSuffix(u.Path, "/") {
		u.Path += "/"
	}
	return &Client{base: u, http: &http.Client{Timeout: mediaRequestTimeout}}, nil
}

// Thumbnail returns a WebP thumbnail rendered by the endpoint implied by the
// stored source content type. Non-image/video content is deterministically
// unprocessable.
func (c *Client) Thumbnail(ctx context.Context, source Source, sourceContentType string, width, height, quality int) ([]byte, error) {
	var endpoint string
	contentType := strings.ToLower(sourceContentType)
	switch {
	case strings.HasPrefix(contentType, "image/"):
		endpoint = "image/thumbnail"
	case strings.HasPrefix(contentType, "video/"):
		endpoint = "video/thumbnail"
	default:
		return nil, ErrUnprocessable
	}

	return c.get(ctx, endpoint, url.Values{
		"src":     {encodeSource(source)},
		"width":   {strconv.Itoa(width)},
		"height":  {strconv.Itoa(height)},
		"quality": {strconv.Itoa(quality)},
	})
}

// Sniff asks the media service to classify the source by its prefix. When the
// prefix is inconclusive, fileName may be used for extension-based inference.
func (c *Client) Sniff(ctx context.Context, source Source, fileName string) (string, error) {
	query := url.Values{"src": {encodeSource(source)}}
	if strings.TrimSpace(fileName) != "" {
		query.Set("fileName", fileName)
	}
	body, err := c.get(ctx, "file/type", query)
	if err != nil {
		return "", err
	}
	var result struct {
		ContentType string `json:"contentType"`
	}
	if err := json.Unmarshal(body, &result); err != nil || strings.TrimSpace(result.ContentType) == "" {
		return "", ErrUnavailable
	}
	return result.ContentType, nil
}

// PerceptualHash returns the 16-character lowercase hexadecimal pHash.
func (c *Client) PerceptualHash(ctx context.Context, source Source) (string, error) {
	return c.imageHash(ctx, source, "image/perceptual-hash", "perceptualHash")
}

// AverageHash returns the 16-character lowercase hexadecimal aHash.
func (c *Client) AverageHash(ctx context.Context, source Source) (string, error) {
	return c.imageHash(ctx, source, "image/average-hash", "averageHash")
}

func (c *Client) imageHash(ctx context.Context, source Source, endpoint, field string) (string, error) {
	body, err := c.get(ctx, endpoint, url.Values{"src": {encodeSource(source)}})
	if err != nil {
		return "", err
	}
	var result map[string]json.RawMessage
	if err := json.Unmarshal(body, &result); err != nil {
		return "", ErrUnavailable
	}
	var value string
	if err := json.Unmarshal(result[field], &value); err != nil || !isLowerHex16(value) {
		return "", ErrUnavailable
	}
	return value, nil
}

func (c *Client) get(ctx context.Context, endpoint string, query url.Values) ([]byte, error) {
	u := c.base.ResolveReference(&url.URL{Path: endpoint})
	u.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, ErrUnavailable
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer func() { _ = resp.Body.Close() }()

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, ErrNotFound
	case http.StatusUnprocessableEntity:
		return nil, ErrUnprocessable
	default:
		return nil, ErrUnavailable
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, ErrUnavailable
	}
	return body, nil
}

func encodeSource(source Source) string {
	return base64.RawURLEncoding.EncodeToString([]byte(source))
}

func isLowerHex16(value string) bool {
	if len(value) != 16 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
