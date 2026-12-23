package httpapi

import (
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// byteRange is a closed byte interval.
type byteRange struct {
	start int64
	end   int64
}

func (r byteRange) length() int64 { return r.end - r.start + 1 }

// serveRangeableContent serves an already-authorized GET response body. It
// mirrors the .NET FileResultHelper path used by the content and thumbnail
// endpoints: at most one Range is honored, invalid or multiple ranges are
// ignored, and an unsatisfiable range is a bodiless 416 that keeps the
// endpoint's ETag/cache headers. The caller has already handled If-None-Match
// and set Content-Type and Cache-Control.
func serveRangeableContent(w http.ResponseWriter, r *http.Request, content io.ReadSeeker, size int64, etag string) {
	if !ifMatchAllows(r, etag) {
		w.WriteHeader(http.StatusPreconditionFailed)
		return
	}

	// FileResultHelper sets these as soon as range processing is enabled, even
	// when there is no Range header or the header is invalid/too complex.
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))

	rng, isRange := parseRangeRequest(r.Header.Values("Range"), size)
	if !isRange || !ifRangeAllows(r, etag) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.CopyN(w, content, size)
		return
	}

	if rng == nil {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", size))
		w.Header().Set("Content-Length", "0")
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return
	}

	if _, err := content.Seek(rng.start, io.SeekStart); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", rng.start, rng.end, size))
	w.Header().Set("Content-Length", strconv.FormatInt(rng.length(), 10))
	w.WriteHeader(http.StatusPartialContent)
	_, _ = io.CopyN(w, content, rng.length())
}

// parseRangeRequest implements the relevant behavior of ASP.NET Core's
// RangeHelper.ParseRange. A syntactically invalid, missing or multi-valued
// Range header is ignored. A syntactically valid but unsatisfiable range
// returns (nil, true), which the caller maps to 416.
func parseRangeRequest(values []string, size int64) (*byteRange, bool) {
	if len(values) != 1 || strings.Contains(values[0], ",") {
		return nil, false
	}
	raw := strings.TrimSpace(values[0])
	if raw == "" {
		return nil, false
	}
	from, to, ok := parseRangeValue(raw)
	if !ok {
		return nil, false
	}
	if size == 0 {
		return nil, true
	}
	if from != nil {
		if *from >= size {
			return nil, true
		}
		end := size - 1
		if to != nil && *to < end {
			end = *to
		}
		return &byteRange{start: *from, end: end}, true
	}
	if *to == 0 {
		return nil, true
	}
	length := *to
	if length > size {
		length = size
	}
	return &byteRange{start: size - length, end: size - 1}, true
}

// parseRangeValue accepts <unit>=<from>-<to> using the same permissive form as
// Microsoft.Net.Http.Headers' RangeHeaderValue parser. The .NET RangeHelper
// does not validate that the unit is "bytes".
func parseRangeValue(raw string) (from, to *int64, ok bool) {
	index := skipOptionalWhitespace(raw, 0)
	unitStart := index
	for index < len(raw) && isTokenByte(raw[index]) {
		index++
	}
	if index == unitStart {
		return nil, nil, false
	}
	index = skipOptionalWhitespace(raw, index)
	if index >= len(raw) || raw[index] != '=' {
		return nil, nil, false
	}
	index = skipOptionalWhitespace(raw, index+1)

	from, index, hasFrom, valid := parseRangeNumber(raw, index)
	if !valid {
		return nil, nil, false
	}
	index = skipOptionalWhitespace(raw, index)
	if index >= len(raw) || raw[index] != '-' {
		return nil, nil, false
	}
	index++
	index = skipOptionalWhitespace(raw, index)
	to, index, hasTo, valid := parseRangeNumber(raw, index)
	if !valid {
		return nil, nil, false
	}
	index = skipOptionalWhitespace(raw, index)
	if index != len(raw) || (!hasFrom && !hasTo) {
		return nil, nil, false
	}
	if hasFrom && hasTo && *from > *to {
		return nil, nil, false
	}
	return from, to, true
}

// parseRangeNumber returns a non-negative decimal number at index. It leaves
// the index unchanged and reports no number when the next byte is not a digit.
func parseRangeNumber(raw string, index int) (value *int64, next int, ok, valid bool) {
	start := index
	for index < len(raw) && raw[index] >= '0' && raw[index] <= '9' {
		index++
	}
	if index == start {
		return nil, index, false, true
	}
	parsed, err := strconv.ParseInt(raw[start:index], 10, 64)
	if err != nil {
		return nil, index, true, false
	}
	return &parsed, index, true, true
}

func skipOptionalWhitespace(raw string, index int) int {
	for index < len(raw) && (raw[index] == ' ' || raw[index] == '\t') {
		index++
	}
	return index
}

func isTokenByte(c byte) bool {
	if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
		return true
	}
	return strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0
}

// ifMatchAllows implements If-Match's strong comparison. FileResultHelper
// evaluates this before processing a range. A missing/invalid weak tag never
// matches; "*" matches the existing resource.
func ifMatchAllows(r *http.Request, etag string) bool {
	values := r.Header.Values("If-Match")
	if len(values) == 0 {
		return true
	}
	for _, header := range values {
		for _, candidate := range splitETagList(header) {
			candidate = strings.TrimSpace(candidate)
			if candidate == "*" {
				return true
			}
			if strings.HasPrefix(candidate, "W/") {
				continue
			}
			if candidate == etag {
				return true
			}
		}
	}
	return false
}

// ifRangeAllows mirrors FileResultHelper.IfRangeValid for endpoints that have
// no Last-Modified value. A matching strong ETag allows the Range; a weak or
// different ETag ignores it. Date and invalid values have no effect because
// this implementation never supplies Last-Modified.
func ifRangeAllows(r *http.Request, etag string) bool {
	value := strings.TrimSpace(r.Header.Get("If-Range"))
	if value == "" {
		return true
	}
	if strings.HasPrefix(value, "W/") || strings.HasPrefix(value, `"`) || value == "*" {
		return value == etag
	}
	return true
}
