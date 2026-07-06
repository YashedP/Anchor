//nolint:testpackage,paralleltest,goconst,wrapcheck,wsl_v5
package storage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

var (
	errS3Head   = errors.New("s3 head failed")
	errS3Create = errors.New("s3 create failed")
	errS3Put    = errors.New("s3 put failed")
	errS3Get    = errors.New("s3 get failed")
	errS3Delete = errors.New("s3 delete failed")
)

type fakeS3Client struct {
	putInput  *s3.PutObjectInput
	putBody   []byte
	putErr    error
	getInput  *s3.GetObjectInput
	getOutput *s3.GetObjectOutput
	getErr    error

	deleteInput *s3.DeleteObjectInput
	deleteErr   error

	headInputs  []*s3.HeadBucketInput
	headErr     error
	createCalls int
	createErrs  []error
}

func (c *fakeS3Client) PutObject(_ context.Context, params *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	c.putInput = params
	if params.Body != nil {
		body, err := io.ReadAll(params.Body)
		if err != nil {
			return nil, err
		}
		c.putBody = body
	}
	if c.putErr != nil {
		return nil, c.putErr
	}

	return &s3.PutObjectOutput{}, nil
}

func (c *fakeS3Client) GetObject(_ context.Context, params *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	c.getInput = params
	if c.getErr != nil {
		return nil, c.getErr
	}
	if c.getOutput == nil {
		return &s3.GetObjectOutput{}, nil
	}

	return c.getOutput, nil
}

func (c *fakeS3Client) DeleteObject(_ context.Context, params *s3.DeleteObjectInput, _ ...func(*s3.Options)) (*s3.DeleteObjectOutput, error) {
	c.deleteInput = params
	if c.deleteErr != nil {
		return nil, c.deleteErr
	}

	return &s3.DeleteObjectOutput{}, nil
}

func (c *fakeS3Client) HeadBucket(_ context.Context, params *s3.HeadBucketInput, _ ...func(*s3.Options)) (*s3.HeadBucketOutput, error) {
	c.headInputs = append(c.headInputs, params)
	if c.headErr != nil {
		return nil, c.headErr
	}

	return &s3.HeadBucketOutput{}, nil
}

func (c *fakeS3Client) CreateBucket(_ context.Context, _ *s3.CreateBucketInput, _ ...func(*s3.Options)) (*s3.CreateBucketOutput, error) {
	c.createCalls++
	if len(c.createErrs) >= c.createCalls {
		err := c.createErrs[c.createCalls-1]
		if err != nil {
			return nil, err
		}
	}

	return &s3.CreateBucketOutput{}, nil
}

func TestS3StoragePutObject(t *testing.T) {
	client := &fakeS3Client{}
	store := &S3Storage{client: client, bucket: "bucket"}

	err := store.PutObject(context.Background(), "users/user-1/avatar.jpg", strings.NewReader("image"), PutObjectOptions{
		ContentType:  "image/jpeg",
		CacheControl: "public, max-age=60",
	})
	if err != nil {
		t.Fatalf("PutObject() error = %v", err)
	}
	if aws.ToString(client.putInput.Bucket) != "bucket" ||
		aws.ToString(client.putInput.Key) != "users/user-1/avatar.jpg" ||
		string(client.putBody) != "image" ||
		aws.ToString(client.putInput.ContentType) != "image/jpeg" ||
		aws.ToString(client.putInput.CacheControl) != "public, max-age=60" {
		t.Fatalf("PutObject() input = %#v body=%q", client.putInput, client.putBody)
	}
}

func TestS3StoragePutObjectWrapsProviderError(t *testing.T) {
	store := &S3Storage{client: &fakeS3Client{putErr: errS3Put}, bucket: "bucket"}

	err := store.PutObject(context.Background(), "key", strings.NewReader("body"), PutObjectOptions{})
	if !errors.Is(err, errS3Put) {
		t.Fatalf("PutObject() error = %v, want provider error", err)
	}
}

func TestS3StorageGetObject(t *testing.T) {
	lastModified := time.Date(2026, 7, 5, 12, 0, 0, 0, time.UTC)
	client := &fakeS3Client{
		getOutput: &s3.GetObjectOutput{
			Body:          io.NopCloser(bytes.NewReader([]byte("body"))),
			ContentLength: aws.Int64(4),
			ContentType:   aws.String("text/plain"),
			ETag:          aws.String(`"etag"`),
			LastModified:  aws.Time(lastModified),
		},
	}
	store := &S3Storage{client: client, bucket: "bucket"}

	object, err := store.GetObject(context.Background(), "docs/readme.txt")
	if err != nil {
		t.Fatalf("GetObject() error = %v", err)
	}
	if aws.ToString(client.getInput.Bucket) != "bucket" || aws.ToString(client.getInput.Key) != "docs/readme.txt" {
		t.Fatalf("GetObject() input = %#v", client.getInput)
	}
	if object.ContentLength != 4 || object.ContentType != "text/plain" || object.ETag != `"etag"` || !object.LastModified.Equal(lastModified) {
		t.Fatalf("GetObject() object = %#v", object)
	}
	body, err := io.ReadAll(object.Body)
	if err != nil {
		t.Fatalf("read object body: %v", err)
	}
	if string(body) != "body" {
		t.Fatalf("object body = %q, want body", body)
	}
}

func TestS3StorageGetObjectDefaultsMissingMetadata(t *testing.T) {
	store := &S3Storage{
		client: &fakeS3Client{getOutput: &s3.GetObjectOutput{Body: io.NopCloser(strings.NewReader("body"))}},
		bucket: "bucket",
	}

	object, err := store.GetObject(context.Background(), "key")
	if err != nil {
		t.Fatalf("GetObject() error = %v", err)
	}
	if object.ContentLength != -1 || object.ContentType != "" || object.ETag != "" || !object.LastModified.IsZero() {
		t.Fatalf("GetObject() missing metadata object = %#v", object)
	}
}

func TestS3StorageGetObjectWrapsProviderError(t *testing.T) {
	store := &S3Storage{client: &fakeS3Client{getErr: errS3Get}, bucket: "bucket"}

	_, err := store.GetObject(context.Background(), "key")
	if !errors.Is(err, errS3Get) {
		t.Fatalf("GetObject() error = %v, want provider error", err)
	}
}

func TestS3StorageDeleteObject(t *testing.T) {
	client := &fakeS3Client{}
	store := &S3Storage{client: client, bucket: "bucket"}

	if err := store.DeleteObject(context.Background(), "users/user-1/avatar.jpg"); err != nil {
		t.Fatalf("DeleteObject() error = %v", err)
	}
	if aws.ToString(client.deleteInput.Bucket) != "bucket" || aws.ToString(client.deleteInput.Key) != "users/user-1/avatar.jpg" {
		t.Fatalf("DeleteObject() input = %#v", client.deleteInput)
	}
}

func TestS3StorageDeleteObjectWrapsProviderError(t *testing.T) {
	store := &S3Storage{client: &fakeS3Client{deleteErr: errS3Delete}, bucket: "bucket"}

	err := store.DeleteObject(context.Background(), "key")
	if !errors.Is(err, errS3Delete) {
		t.Fatalf("DeleteObject() error = %v, want provider error", err)
	}
}

func TestS3StorageEnsureBucket(t *testing.T) {
	t.Run("head success returns without create", func(t *testing.T) {
		client := &fakeS3Client{}
		store := newTestS3Storage(client)

		if err := store.ensureBucket(context.Background()); err != nil {
			t.Fatalf("ensureBucket() error = %v", err)
		}
		if len(client.headInputs) != 1 || client.createCalls != 0 {
			t.Fatalf("ensureBucket() head/create calls = %d/%d", len(client.headInputs), client.createCalls)
		}
	})

	t.Run("creates missing bucket", func(t *testing.T) {
		client := &fakeS3Client{headErr: errS3Head}
		store := newTestS3Storage(client)

		if err := store.ensureBucket(context.Background()); err != nil {
			t.Fatalf("ensureBucket() error = %v", err)
		}
		if len(client.headInputs) != 1 || client.createCalls != 1 {
			t.Fatalf("ensureBucket() head/create calls = %d/%d", len(client.headInputs), client.createCalls)
		}
	})

	t.Run("retries create failures", func(t *testing.T) {
		client := &fakeS3Client{
			headErr:    errS3Head,
			createErrs: []error{errS3Create, nil},
		}
		store := newTestS3Storage(client)

		if err := store.ensureBucket(context.Background()); err != nil {
			t.Fatalf("ensureBucket() error = %v", err)
		}
		if client.createCalls != 2 {
			t.Fatalf("ensureBucket() create calls = %d, want 2", client.createCalls)
		}
	})

	t.Run("reports last provider error after exhausted retries", func(t *testing.T) {
		client := &fakeS3Client{
			headErr:    errS3Head,
			createErrs: []error{errS3Create, errS3Create},
		}
		store := newTestS3Storage(client)
		store.ensureBucketRetries = 2

		err := store.ensureBucket(context.Background())
		if !errors.Is(err, errS3Create) {
			t.Fatalf("ensureBucket() error = %v, want last create provider error", err)
		}
	})

	t.Run("respects context cancellation", func(t *testing.T) {
		client := &fakeS3Client{headErr: errS3Head, createErrs: []error{errS3Create}}
		store := newTestS3Storage(client)
		store.ensureBucketBackoff = time.Hour
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		err := store.ensureBucket(ctx)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("ensureBucket() error = %v, want context.Canceled", err)
		}
	})
}

func newTestS3Storage(client *fakeS3Client) *S3Storage {
	return &S3Storage{
		client:              client,
		bucket:              "bucket",
		ensureBucketTimeout: time.Second,
		ensureBucketBackoff: 0,
		ensureBucketRetries: 3,
	}
}
