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

// 部分 SSE 供应商只执行 SYNC_FLUSH 就正常结束 HTTP 正文。与 Node 的
// finishFlush 行为一致，只容忍这种缺少尾部的 gzip 流，保留传输失败和校验错误。
type gzipSource struct {
	io.Reader
	eof bool
}

func (s *gzipSource) Read(p []byte) (int, error) {
	n, err := s.Reader.Read(p)
	s.eof = err == io.EOF
	return n, err
}

type gzipStream struct {
	*gzip.Reader
	source *gzipSource
}

func (s *gzipStream) Read(p []byte) (int, error) {
	n, err := s.Reader.Read(p)
	if err == io.ErrUnexpectedEOF && s.source.eof {
		err = io.EOF
	}
	return n, err
}

// 在直发 SSE 的首个按需读取中创建解码器。gzip.NewReader 会读取帧头，
// 不应阻塞 /forward 的响应头或绕过首字节和空闲超时。
func decodeStream(src io.Reader, coding string) (io.ReadCloser, error) {
	switch coding {
	case "gzip", "x-gzip":
		source := &gzipSource{Reader: src}
		reader, err := gzip.NewReader(source)
		if err != nil {
			return nil, err
		}
		return &gzipStream{Reader: reader, source: source}, nil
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
	var coding string
	for token := range strings.SplitSeq(strings.ToLower(strings.Join(headers.Values("Content-Encoding"), ",")), ",") {
		name := strings.TrimSpace(token)
		if name == "" || name == "identity" {
			continue
		}
		if coding != "" || (name != "gzip" && name != "x-gzip" && name != "zstd") {
			return "", false
		}
		coding = name
	}
	return coding, true
}
