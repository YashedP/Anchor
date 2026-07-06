package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	cfg "github.com/YashedP/go-boilerplate/internal/config"
)

const (
	ensureBucketTimeout = 30 * time.Second
	ensureBucketRetries = 15
	ensureBucketBackoff = 2 * time.Second
	saveObjectTimeout   = 30 * time.Second
	objectActionTimeout = 10 * time.Second
)

// S3Storage implements FileStorage for S3-compatible storage
// Works with AWS S3, Cloudflare R2, DigitalOcean Spaces, Backblaze B2, etc.
type S3Storage struct {
	client              s3Client
	bucket              string
	region              string
	endpoint            string // Optional: for custom endpoints (R2, SeaweedFS, DO Spaces, etc.)
	ensureBucketTimeout time.Duration
	ensureBucketBackoff time.Duration
	ensureBucketRetries int
}

type s3Client interface {
	PutObject(ctx context.Context, params *s3.PutObjectInput, optFns ...func(*s3.Options)) (*s3.PutObjectOutput, error)
	GetObject(ctx context.Context, params *s3.GetObjectInput, optFns ...func(*s3.Options)) (*s3.GetObjectOutput, error)
	DeleteObject(ctx context.Context, params *s3.DeleteObjectInput, optFns ...func(*s3.Options)) (*s3.DeleteObjectOutput, error)
	HeadBucket(ctx context.Context, params *s3.HeadBucketInput, optFns ...func(*s3.Options)) (*s3.HeadBucketOutput, error)
	CreateBucket(ctx context.Context, params *s3.CreateBucketInput, optFns ...func(*s3.Options)) (*s3.CreateBucketOutput, error)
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
	slog.Info("initializing S3 storage",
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
	var client s3Client
	if cfg.Endpoint != "" {
		client = s3.NewFromConfig(awsCfg, func(o *s3.Options) {
			o.BaseEndpoint = aws.String(cfg.Endpoint)
			o.UsePathStyle = cfg.ForcePathStyle
		})
	} else {
		client = s3.NewFromConfig(awsCfg)
	}

	storage := &S3Storage{
		client:              client,
		bucket:              cfg.Bucket,
		region:              cfg.Region,
		endpoint:            cfg.Endpoint,
		ensureBucketTimeout: ensureBucketTimeout,
		ensureBucketBackoff: ensureBucketBackoff,
		ensureBucketRetries: ensureBucketRetries,
	}

	// Auto-create bucket if it doesn't exist
	if err := storage.ensureBucket(ctx); err != nil {
		return nil, fmt.Errorf("failed to ensure bucket exists: %w", err)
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

	_, err := s.client.PutObject(ctx, input)
	if err != nil {
		return fmt.Errorf("failed to upload to S3: %w", err)
	}

	return nil
}

func (s *S3Storage) GetObject(ctx context.Context, key string) (*Object, error) {
	output, err := s.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	})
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

	_, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return fmt.Errorf("failed to delete from S3: %w", err)
	}

	return nil
}

// ensureBucket checks if bucket exists, creates it if not
// Retries connection for up to 30s to handle slow container startup
func (s *S3Storage) ensureBucket(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, s.ensureBucketTimeout)
	defer cancel()

	var lastErr error

	for attempt := 1; attempt <= s.ensureBucketRetries; attempt++ {
		// Check if bucket exists
		_, err := s.client.HeadBucket(ctx, &s3.HeadBucketInput{
			Bucket: aws.String(s.bucket),
		})
		if err == nil {
			return nil // Bucket exists
		}

		// Try to create bucket (maybe it just doesn't exist yet)
		_, createErr := s.client.CreateBucket(ctx, &s3.CreateBucketInput{
			Bucket: aws.String(s.bucket),
		})
		if createErr == nil {
			slog.Info("created S3 bucket", "bucket", s.bucket)

			return nil
		}

		lastErr = createErr

		slog.Debug("waiting for S3 storage", "attempt", attempt, "bucket", s.bucket)

		select {
		case <-time.After(s.ensureBucketBackoff):
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.Canceled) {
				return fmt.Errorf("S3 storage initialization canceled: %w", ctx.Err())
			}

			return fmt.Errorf("S3 storage not available after %s: %w", s.ensureBucketTimeout, lastErr)
		}
	}

	return fmt.Errorf("S3 storage not available after %s: %w", s.ensureBucketTimeout, lastErr)
}
