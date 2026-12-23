package storage

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"go.opentelemetry.io/otel/attribute"

	cfg "github.com/YashedP/go-boilerplate/internal/config"
)

const (
	saveObjectTimeout   = 30 * time.Second
	objectActionTimeout = 10 * time.Second
)

// S3Storage implements Storage for S3-compatible storage.
// Works with AWS S3, Cloudflare R2, DigitalOcean Spaces, Backblaze B2, etc.
type S3Storage struct {
	client s3ObjectClient
	bucket string
	host   string // Named on spans.
}

type s3ObjectClient interface {
	PutObject(ctx context.Context, params *s3.PutObjectInput, optFns ...func(*s3.Options)) (*s3.PutObjectOutput, error)
	GetObject(ctx context.Context, params *s3.GetObjectInput, optFns ...func(*s3.Options)) (*s3.GetObjectOutput, error)
	DeleteObject(ctx context.Context, params *s3.DeleteObjectInput, optFns ...func(*s3.Options)) (*s3.DeleteObjectOutput, error)
}

// S3Config holds configuration for S3 storage
type S3Config struct {
	Region         string
	Bucket         string
	AccessKey      string
	SecretKey      string
	Endpoint       string // Optional: for S3-compatible services
	ForcePathStyle bool
}

var _ Storage = (*S3Storage)(nil)

// NewS3Storage creates an S3-compatible storage instance from app config
// Supports: Cloudflare R2 (recommended), AWS S3, DigitalOcean Spaces, Backblaze B2, etc.
// Use separate buckets for dev and prod.
//
//nolint:ireturn // The app owns storage through this interface so local/dev backends can swap cleanly.
func NewS3Storage(ctx context.Context, c *cfg.Config) (Storage, error) {
	slog.InfoContext(ctx, "initializing S3 storage",
		"bucket", c.S3Bucket,
		"region", c.S3Region,
		"endpoint", c.S3Endpoint,
	)

	return newS3Storage(ctx, S3Config{
		Region:         c.S3Region,
		Bucket:         c.S3Bucket,
		AccessKey:      c.S3AccessKey,
		SecretKey:      c.S3SecretKey,
		Endpoint:       c.S3Endpoint,
		ForcePathStyle: c.S3ForcePathStyle,
	})
}

// NewS3Storage creates a new S3 storage instance
func newS3Storage(ctx context.Context, cfg S3Config) (*S3Storage, error) {
	var opts []func(*config.LoadOptions) error

	opts = append(opts, config.WithRegion(cfg.Region))

	// Add static credentials if provided
	if cfg.AccessKey != "" && cfg.SecretKey != "" {
		opts = append(opts, config.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(cfg.AccessKey, cfg.SecretKey, ""),
		))
	}

	awsCfg, err := config.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("failed to load AWS config: %w", err)
	}

	// Create S3 client with optional custom endpoint
	var client s3ObjectClient
	if cfg.Endpoint != "" {
		client = s3.NewFromConfig(awsCfg, func(o *s3.Options) {
			o.BaseEndpoint = aws.String(cfg.Endpoint)
			o.UsePathStyle = cfg.ForcePathStyle
		})
	} else {
		client = s3.NewFromConfig(awsCfg)
	}

	storage := &S3Storage{
		client: client,
		bucket: cfg.Bucket,
		host:   storageHost(cfg),
	}

	return storage, nil
}

func (s *S3Storage) PutObject(ctx context.Context, key string, body io.Reader, opts PutObjectOptions) error {
	ctx, cancel := context.WithTimeout(ctx, saveObjectTimeout)
	defer cancel()

	input := &s3.PutObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
		Body:   body,
	}
	if opts.ContentType != "" {
		input.ContentType = aws.String(opts.ContentType)
	}

	if opts.CacheControl != "" {
		input.CacheControl = aws.String(opts.CacheControl)
	}

	call := s.startCall(ctx, "storage.put", http.MethodPut, key)
	output, err := s.client.PutObject(ctx, input)

	if output != nil {
		call.answered(output.ResultMetadata)
	}

	call.done(err)

	if err != nil {
		return fmt.Errorf("failed to upload to S3: %w", err)
	}

	return nil
}

// GetObject opens an object. Its span ends when the store has answered; reading
// the body goes at the speed of whoever receives it.
func (s *S3Storage) GetObject(ctx context.Context, key string) (*Object, error) {
	call := s.startCall(ctx, "storage.get", http.MethodGet, key)

	output, err := s.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	})
	if output != nil && output.ContentLength != nil {
		call.SetAttributes(attribute.Int64("storage.bytes", *output.ContentLength))
	}

	if output != nil {
		call.answered(output.ResultMetadata)
	}

	call.done(err)

	if err != nil {
		return nil, fmt.Errorf("failed to get S3 object: %w", err)
	}

	object := &Object{
		Body:          output.Body,
		ContentLength: -1,
	}
	if output.ContentLength != nil {
		object.ContentLength = *output.ContentLength
	}

	if output.ContentType != nil {
		object.ContentType = *output.ContentType
	}

	if output.ETag != nil {
		object.ETag = *output.ETag
	}

	if output.LastModified != nil {
		object.LastModified = *output.LastModified
	}

	return object, nil
}

func (s *S3Storage) DeleteObject(ctx context.Context, key string) error {
	ctx, cancel := context.WithTimeout(ctx, objectActionTimeout)
	defer cancel()

	call := s.startCall(ctx, "storage.delete", http.MethodDelete, key)
	output, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	})

	if output != nil {
		call.answered(output.ResultMetadata)
	}

	call.done(err)

	if err != nil {
		return fmt.Errorf("failed to delete from S3: %w", err)
	}

	return nil
}
