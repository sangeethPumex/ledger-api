package vehicles

import (
	"context"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// Signing is offline, so this needs no bucket.
func TestSignedUpload(t *testing.T) {
	s := &Store{s3.New(s3.Options{Region: "ap-southeast-2", Credentials: aws.NewCredentialsCache(credentials.NewStaticCredentialsProvider("id", "secret", ""))}), "b"}
	url, err := s.UploadURL(context.Background(), "receipts/a.pdf", "application/pdf", 5)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(url, "checksum") || !strings.Contains(url, "content-length") || !strings.Contains(url, "X-Amz-Expires=900") {
		t.Error(url)
	}
}
