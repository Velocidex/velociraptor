//go:build !aws
// +build !aws

package tools

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"www.velocidex.com/golang/vfilter"
)

type bytesCloser struct {
	*bytes.Reader
}

func (self bytesCloser) Close() error { return nil }

// A fake S3 endpoint that accepts a PUT and answers with an ETag but
// no Location, like some S3 compatible services do. The upload
// succeeds so the response must carry a non empty Path, otherwise
// callers (e.g. Server.Utils.CreateCollector) report a failure.
func TestUploadS3ReportsPathWithoutLocation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			if r.Method == http.MethodGet {
				// Bucket location lookup.
				_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?>`+
					`<LocationConstraint xmlns="http://s3.amazonaws.com/doc/2006-03-01/">us-east-1</LocationConstraint>`)
				return
			}
			w.Header().Set("ETag", `"d41d8cd98f00b204e9800998ecf8427e"`)
			w.WriteHeader(http.StatusOK)
		}))
	defer server.Close()

	data := []byte("hello")
	scope := vfilter.NewScope()
	defer scope.Close()

	response, err := upload_S3(context.Background(), scope,
		bytesCloser{bytes.NewReader(data)}, &S3UploadArgs{
			Name:              "collection.zip",
			Bucket:            "bucket",
			Endpoint:          server.URL,
			CredentialsKey:    "key",
			CredentialsSecret: "secret",
			UsePathStyle:      true,
		}, uint64(len(data)))
	if err != nil {
		t.Fatalf("upload failed: %v", err)
	}

	if response.Path != "s3://bucket/collection.zip" {
		t.Fatalf("unexpected Path %q", response.Path)
	}
}
