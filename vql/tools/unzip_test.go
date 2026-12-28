//go:build extras
// +build extras

package tools

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"os"
	"regexp"
	"testing"

	"www.velocidex.com/golang/vfilter"
)

func countSelfFDs(t *testing.T) int {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Skipf("cannot inspect /proc/self/fd: %v", err)
	}
	return len(entries)
}

func TestUnpackTGZClosesFilesPerEntry(t *testing.T) {
	const numFiles = 25
	var archive bytes.Buffer
	gzw := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gzw)
	for i := 0; i < numFiles; i++ {
		body := []byte("hello")
		hdr := &tar.Header{
			Name:     fmt.Sprintf("file_%02d.txt", i),
			Mode:     0600,
			Size:     int64(len(body)),
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzw.Close(); err != nil {
		t.Fatal(err)
	}

	outDir := t.TempDir()
	ch := make(chan vfilter.Row)
	errCh := make(chan error, 1)
	plugin := &UnzipPlugin{}

	before := countSelfFDs(t)
	go func() {
		errCh <- plugin.unpackTGZ(
			context.Background(),
			nil,
			bytes.NewReader(archive.Bytes()),
			int64(archive.Len()),
			regexp.MustCompile("."),
			outDir,
			ch,
		)
		close(ch)
	}()

	seen := 0
	mid := before
	for range ch {
		seen++
		if seen == numFiles-2 {
			mid = countSelfFDs(t)
		}
	}
	if err := <-errCh; err != nil {
		t.Fatalf("unpackTGZ failed: %v", err)
	}
	if seen != numFiles {
		t.Fatalf("expected %d extracted files, got %d", numFiles, seen)
	}
	if mid > before+4 {
		t.Fatalf("file descriptor leak inside unpackTGZ loop: before=%d mid=%d (seen=%d)", before, mid, numFiles-2)
	}
}
