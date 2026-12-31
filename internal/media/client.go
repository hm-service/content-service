// Package media is an HTTP client for the stateless media function service.
package media

import (
	"bytes"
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
	return &Client{base: u, http: &http.Client{
		Timeout: mediaRequestTimeout,
		// A redirect must never forward a signed source to another server.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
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

	return c.request(ctx, http.MethodGet, endpoint, url.Values{
		"src":     {encodeSource(source)},
		"width":   {strconv.Itoa(width)},
		"height":  {strconv.Itoa(height)},
		"quality": {strconv.Itoa(quality)},
	}, nil)
}

const SniffLength = 512

// Sniff asks the media service to classify the source by its prefix. When the
// prefix is inconclusive, fileName may be used for extension-based inference.
func (c *Client) Sniff(ctx context.Context, prefix []byte, fileName string) (string, error) {
	query := url.Values{}
	if strings.TrimSpace(fileName) != "" {
		query.Set("fileName", fileName)
	}
	body, err := c.request(ctx, http.MethodPost, "file/type", query, bytes.NewReader(prefix))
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

func (c *Client) request(ctx context.Context, method, endpoint string, query url.Values, payload io.Reader) ([]byte, error) {
	u := c.base.ResolveReference(&url.URL{Path: endpoint})
	u.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, method, u.String(), payload)
	if err != nil {
		return nil, ErrUnavailable
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/octet-stream")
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
	body, err := io.ReadAll(io.LimitReader(resp.Body, (32<<20)+1))
	if err != nil || len(body) > 32<<20 {
		return nil, ErrUnavailable
	}
	return body, nil
}

func encodeSource(source Source) string {
	return base64.RawURLEncoding.EncodeToString([]byte(source))
}
