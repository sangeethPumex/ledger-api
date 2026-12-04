package vehicles

import (
	"bytes"
	"context"
	"errors"
	"io"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// Store keeps vehicle files in one private S3 bucket; the browser never sees the bucket, files go through the API.
type Store struct {
	c      *s3.Client
	bucket string
}

// NewStore uses the usual AWS credential chain (env vars, then ~/.aws). No bucket means no store: file endpoints answer 503.
func NewStore(ctx context.Context, bucket string) (*Store, error) {
	if bucket == "" {
		return nil, nil
	}
	cfg, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, err
	}
	return &Store{s3.NewFromConfig(cfg), bucket}, nil
}

func (s *Store) Put(ctx context.Context, key, ctype string, data []byte) error {
	_, err := s.c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key), Body: bytes.NewReader(data),
		ContentType: aws.String(ctype), ServerSideEncryption: types.ServerSideEncryptionAes256})
	return err
}

func (s *Store) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	o, err := s.c.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key)})
	if err != nil {
		return nil, err
	}
	return o.Body, nil
}

func (s *Store) Delete(ctx context.Context, keys ...string) error {
	for _, k := range keys {
		if _, err := s.c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(k)}); err != nil {
			return err
		}
	}
	return nil
}

// The wedding receipts are the other kind of file: the browser moves those directly, through short-lived signed URLs.
const urlLife = 15 * time.Minute

// UploadURL signs a PUT of exactly this type and size.
func (s *Store) UploadURL(ctx context.Context, key, ctype string, size int64) (string, error) {
	req, err := s3.NewPresignClient(s.c, s3.WithPresignExpires(urlLife), s3.WithPresignClientFromClientOptions(func(o *s3.Options) {
		// The default signs a checksum of an empty body, which a real upload then fails.
		o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
	})).PresignPutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key), ContentType: aws.String(ctype), ContentLength: aws.Int64(size)})
	if err != nil {
		return "", err
	}
	return req.URL, nil
}

func (s *Store) ViewURL(ctx context.Context, key string) (string, error) {
	req, err := s3.NewPresignClient(s.c, s3.WithPresignExpires(urlLife)).PresignGetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key)})
	if err != nil {
		return "", err
	}
	return req.URL, nil
}

// Head reports an uploaded object; found is false when there is none.
func (s *Store) Head(ctx context.Context, key string) (int64, string, bool, error) {
	o, err := s.c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key)})
	var missing *types.NotFound
	if errors.As(err, &missing) {
		return 0, "", false, nil
	}
	if err != nil {
		return 0, "", false, err
	}
	return aws.ToInt64(o.ContentLength), aws.ToString(o.ContentType), true, nil
}
