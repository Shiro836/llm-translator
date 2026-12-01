package s3client

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"sync"

	minio "github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

const maxDownloadSize = 10 << 20 // 10MB

const (
	AvatarBucket = "llm-translator-avatars"
	CoverBucket  = "llm-translator-covers"
)

type Config struct {
	Endpoint       string `yaml:"endpoint"`
	AccessKeyID    string `yaml:"access_key_id"`
	SecretAccessKey string `yaml:"secret_access_key"`
	UseSSL         bool   `yaml:"use_ssl"`
}

type Client struct {
	minio          *minio.Client
	ensuredBuckets sync.Map
}

func New(ctx context.Context, cfg *Config) (*Client, error) {
	mc, err := minio.New(cfg.Endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(cfg.AccessKeyID, cfg.SecretAccessKey, ""),
		Secure: cfg.UseSSL,
	})
	if err != nil {
		return nil, err
	}

	c := &Client{minio: mc}
	for _, b := range []string{AvatarBucket, CoverBucket} {
		if err := c.EnsureBucket(ctx, b); err != nil {
			return nil, err
		}
	}

	return c, nil
}

func (c *Client) EnsureBucket(ctx context.Context, bucket string) error {
	if _, ok := c.ensuredBuckets.Load(bucket); ok {
		return nil
	}

	exists, err := c.minio.BucketExists(ctx, bucket)
	if err != nil {
		return err
	}
	if !exists {
		if err := c.minio.MakeBucket(ctx, bucket, minio.MakeBucketOptions{}); err != nil {
			return err
		}
	}
	c.ensuredBuckets.Store(bucket, struct{}{})
	return nil
}

func (c *Client) PutObject(ctx context.Context, bucket, key string, reader io.Reader, size int64, contentType string) error {
	_, err := c.minio.PutObject(ctx, bucket, key, reader, size, minio.PutObjectOptions{ContentType: contentType})
	return err
}

type ObjectInfo struct {
	Body        io.ReadCloser
	ContentType string
	ETag        string
}

// DownloadToS3 fetches an image from an external URL, stores it in the given
// bucket/key, and returns the local serving path (/uploads/bucket/key).
func (c *Client) DownloadToS3(ctx context.Context, url, bucket, key string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", fmt.Errorf("build request: %w", err)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("download %s: %w", url, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download %s: status %d", url, resp.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxDownloadSize))
	if err != nil {
		return "", fmt.Errorf("read body: %w", err)
	}

	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = http.DetectContentType(data)
	}

	if err := c.PutObject(ctx, bucket, key, bytes.NewReader(data), int64(len(data)), ct); err != nil {
		return "", fmt.Errorf("put object: %w", err)
	}

	return fmt.Sprintf("/uploads/%s/%s", bucket, key), nil
}

func (c *Client) GetObject(ctx context.Context, bucket, key string) (*ObjectInfo, error) {
	obj, err := c.minio.GetObject(ctx, bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, err
	}
	info, err := obj.Stat()
	if err != nil {
		obj.Close()
		return nil, err
	}
	return &ObjectInfo{
		Body:        obj,
		ContentType: info.ContentType,
		ETag:        info.ETag,
	}, nil
}
