package main

import (
	"compress/gzip"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/klauspost/compress/zstd"
)

type streamEncoder interface {
	io.WriteCloser
	Flush() error
}

// 只有内部控制消息能指定等级，外部 HTTP 头中只出现编码名。
func parseEncoding(value string) (string, int) {
	coding, param, _ := strings.Cut(value, ";level=")
	if coding != "zstd" {
		return coding, 0
	}
	level, _ := strconv.Atoi(param)
	if level != -1 && (level < 1 || level > 3) {
		level = 2
	}
	return coding, level
}

func newEncoder(dst io.Writer, coding string, level int) (streamEncoder, error) {
	switch coding {
	case "gzip":
		return gzip.NewWriterLevel(dst, gzip.BestSpeed)
	case "zstd":
		if lib := loadZstd(); lib != nil {
			return lib.writer(dst, level)
		}
		// 裸机未安装 libzstd 时仍可传输，纯 Go 实现只提供近似档位。
		return zstd.NewWriter(dst, zstd.WithEncoderConcurrency(1), zstd.WithEncoderLevel(zstd.EncoderLevelFromZstd(level)),
			zstd.WithWindowSize(128<<10), zstd.WithLowerEncoderMem(true), zstd.WithZeroFrames(true))
	default:
		return nil, http.ErrNotSupported
	}
}

// 只压缩已经完成字段改写的 JSON。源可能引用大请求的映射文件，最后一次读取后再释放。
func encodeUpload(req *http.Request, encoding string) error {
	coding, level := parseEncoding(encoding)
	src := req.Body
	reader, writer := io.Pipe()
	encoder, err := newEncoder(writer, coding, level)
	if err != nil {
		_ = src.Close()
		return err
	}
	go func() {
		defer src.Close()
		_, err := io.Copy(encoder, src)
		if err != nil {
			_ = writer.CloseWithError(err)
		}
		_ = writer.CloseWithError(encoder.Close())
	}()
	req.Body = reader
	req.ContentLength = -1
	req.Header.Set("Content-Encoding", coding)
	return nil
}

// 在直发 SSE 的首个按需读取中创建解码器。gzip.NewReader 会读取帧头，
// 不应阻塞 /forward 的响应头或绕过首字节和空闲超时。
func decodeStream(src io.Reader, coding string) (io.ReadCloser, error) {
	switch coding {
	case "gzip", "x-gzip":
		reader, err := gzip.NewReader(src)
		if err != nil {
			return nil, err
		}
		return reader, nil
	case "zstd":
		decoder, err := zstd.NewReader(src, zstd.WithDecoderConcurrency(1),
			zstd.WithDecoderLowmem(true), zstd.WithDecoderMaxWindow(8<<20))
		if err != nil {
			return nil, err
		}
		return decoder.IOReadCloser(), nil
	default:
		return nil, http.ErrNotSupported
	}
}

func streamCoding(headers http.Header) (string, bool) {
	coding := strings.ToLower(strings.TrimSpace(strings.Join(headers.Values("Content-Encoding"), ",")))
	switch coding {
	case "", "identity":
		return "", true
	case "gzip", "x-gzip", "zstd":
		return coding, true
	default:
		return "", false
	}
}
