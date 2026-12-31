// Package repo provides the path-style S3 operations used by the gateway.
package repo

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"hiromuraki.dev/content-service/internal/config"
)

type Repository struct {
	name             string
	client           *s3.Client
	source, download *s3.PresignClient
}

type Metadata struct {
	Size int64
	Type string
}

var (
	ErrMissing = errors.New("object missing")
	ErrExists  = errors.New("conditional create failed")
)

func New(cfg config.S3) *Repository {
	httpClient := &http.Client{Timeout: 5 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	opts := s3.Options{
		Region:       cfg.Region,
		BaseEndpoint: aws.String(cfg.InternalEndpoint),
		UsePathStyle: true,
		Credentials:  credentials.NewStaticCredentialsProvider(cfg.AccessKey, cfg.SecretKey, ""),
		HTTPClient:   httpClient,
		// CS has already hashed the payload. Avoid optional streaming CRC trailers.
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
	}
	client := s3.New(opts)
	source := s3.NewPresignClient(client, s3.WithPresignExpires(5*time.Minute))
	download := source
	if cfg.Endpoint != cfg.InternalEndpoint {
		opts.BaseEndpoint = aws.String(cfg.Endpoint)
		download = s3.NewPresignClient(s3.New(opts), s3.WithPresignExpires(5*time.Minute))
	}
	return &Repository{name: cfg.Bucket, client: client, source: source, download: download}
}

func (b *Repository) Ready(ctx context.Context) error {
	if _, err := b.client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: &b.name}); err != nil {
		return fmt.Errorf("head bucket %s: %w", b.name, err)
	}
	return nil
}

func (b *Repository) presign(ctx context.Context, client *s3.PresignClient, key string) (string, error) {
	req, err := client.PresignGetObject(ctx, &s3.GetObjectInput{Bucket: &b.name, Key: &key})
	if err != nil {
		return "", err
	}
	return req.URL, nil
}

func (b *Repository) Download(ctx context.Context, key string) (string, error) {
	return b.presign(ctx, b.download, key)
}

func (b *Repository) Source(ctx context.Context, key string) (string, error) {
	return b.presign(ctx, b.source, key)
}

func status(err error) int {
	var resp interface{ HTTPStatusCode() int }
	if errors.As(err, &resp) {
		return resp.HTTPStatusCode()
	}
	return 0
}

func (b *Repository) Head(ctx context.Context, key string) (Metadata, error) {
	out, err := b.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &b.name, Key: &key})
	if err != nil {
		if status(err) == http.StatusNotFound {
			return Metadata{}, ErrMissing
		}
		return Metadata{}, err
	}
	return Metadata{Size: aws.ToInt64(out.ContentLength), Type: aws.ToString(out.ContentType)}, nil
}

func (b *Repository) Create(ctx context.Context, key string, body io.ReadSeeker, size int64, contentType, sha string) error {
	_, err := b.client.PutObject(v4.SetPayloadHash(ctx, sha), &s3.PutObjectInput{
		Bucket: &b.name, Key: &key, Body: body,
		ContentLength: &size, ContentType: &contentType, IfNoneMatch: aws.String("*"),
	})
	if status(err) == http.StatusPreconditionFailed {
		return ErrExists
	}
	return err
}
