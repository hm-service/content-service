package repo

import (
	"net/url"
	"strings"
	"testing"

	"hiromuraki.dev/content-service/internal/config"
)

func TestPresignEndpoints(t *testing.T) {
	r := New(config.S3{Endpoint: "https://download.example", InternalEndpoint: "http://storage:8333", Region: "us-east-1", Bucket: "blob", AccessKey: "common", SecretKey: "shared"})
	const key = "album/320x180@80.webp"

	for _, public := range []bool{false, true} {
		sign, origin := r.Source, "http://storage:8333"
		if public {
			sign, origin = r.Download, "https://download.example"
		}
		raw, err := sign(t.Context(), key)
		if err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		if u.Scheme+"://"+u.Host != origin || u.EscapedPath() != "/blob/album/320x180%4080.webp" ||
			q.Get("X-Amz-Algorithm") != "AWS4-HMAC-SHA256" || q.Get("X-Amz-SignedHeaders") != "host" ||
			q.Get("X-Amz-Expires") != "300" || len(q.Get("X-Amz-Signature")) != 64 ||
			!strings.HasPrefix(q.Get("X-Amz-Credential"), "common/") || !strings.HasSuffix(q.Get("X-Amz-Credential"), "/us-east-1/s3/aws4_request") {
			t.Fatal("unexpected presign parameters")
		}
	}
}

func TestMissingCredentialsFailPresign(t *testing.T) {
	r := New(config.S3{Region: "us-east-1", Endpoint: "http://storage", InternalEndpoint: "http://storage", Bucket: "blob"})
	if _, err := r.Download(t.Context(), "album/file"); err == nil {
		t.Fatal("expected signing error")
	}
}
