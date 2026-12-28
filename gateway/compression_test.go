package main

import (
	"bytes"
	"encoding/json"
	"io"
	"math/rand/v2"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestCompressedUpload(t *testing.T) {
	g := &gateway{upstream: newTransportPool()}
	const plain = `{"model":"old","messages":[1]}`
	entry := storeFixture(t, g, plain)
	for _, encoding := range []string{"gzip", "zstd;level=-1", "zstd;level=1", "zstd;level=2", "zstd;level=3"} {
		t.Run(encoding, func(t *testing.T) {
			for _, mapped := range []bool{false, true} {
				a := attempt{URL: "https://example.invalid/", Method: "POST", UploadEncoding: encoding}
				want, body := plain, plain
				if mapped {
					a.Body = &bodyReference{ID: entry.id, Replace: map[string]json.RawMessage{"model": json.RawMessage(`"new"`)}}
					want, body = strings.Replace(plain, "old", "new", 1), ""
				}
				req, _, err := g.prepare(wireRequest(t, a, body), &attempt{})
				if err != nil {
					t.Fatal(err)
				}
				defer req.Body.Close()
				coding, _, _ := strings.Cut(encoding, ";")
				if req.Header.Get("Content-Encoding") != coding || req.ContentLength != -1 {
					t.Fatal(req.Header, req.ContentLength)
				}
				reader, err := decodeStream(req.Body, coding)
				if err != nil {
					t.Fatal(err)
				}
				got, err := io.ReadAll(reader)
				reader.Close()
				if err != nil || string(got) != want {
					t.Fatalf("body=%s err=%v", got, err)
				}
			}
		})
	}
}

func TestCompressedUploadEarlyClose(t *testing.T) {
	done := make(chan struct{})
	req := &http.Request{Header: http.Header{}, Body: &upload{
		reader:  strings.NewReader(strings.Repeat("x", 1024*1024)),
		release: func() { close(done) },
	}}
	if err := encodeUpload(req, "zstd;level=2"); err != nil {
		t.Fatal(err)
	}
	req.Body.Close()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("取消上传后仍持有原始请求体")
	}
}

func TestZstdWriter(t *testing.T) {
	lib := loadZstd()
	if lib == nil {
		t.Skip("未安装 libzstd")
	}
	data := make([]byte, 512<<10)
	rng := rand.New(rand.NewPCG(1, 2))
	for i := range data {
		data[i] = byte(rng.Uint32())
	}
	var dst bytes.Buffer
	writer, err := lib.writer(&dst, 2)
	if err != nil {
		t.Fatal(err)
	}
	_, err = writer.Write(data)
	if err != nil || writer.Close() != nil {
		t.Fatalf("压缩失败 %v", err)
	}
	decoder, err := decodeStream(&dst, "zstd")
	if err != nil {
		t.Fatal(err)
	}
	defer decoder.Close()
	got, err := io.ReadAll(decoder)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("不完整的 zstd 帧 %d: %v", len(got), err)
	}
}
