package main

import (
	"compress/gzip"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/andybalholm/brotli"
	"github.com/ding113/claude-code-hub/gateway/internal/ingress"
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
	case "br":
		return brotli.NewWriterOptions(dst, brotli.WriterOptions{Quality: 2, LGWin: 17}), nil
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
	eof  bool
	tail uint32
}

func (s *gzipSource) Read(p []byte) (int, error) {
	n, err := s.Reader.Read(p)
	// 只保留最后四字节，兼容刷新标记跨 HTTP 分块。
	for _, b := range p[max(0, n-4):n] {
		s.tail = s.tail<<8 | uint32(b)
	}
	s.eof = err == io.EOF
	return n, err
}

type gzipStream struct {
	*gzip.Reader
	source *gzipSource
}

func (s *gzipStream) Read(p []byte) (int, error) {
	n, err := s.Reader.Read(p)
	// SYNC_FLUSH 的空 DEFLATE 块以 LEN=0、NLEN=0xffff 结尾。
	if err == io.ErrUnexpectedEOF && s.source.eof && s.source.tail == 0x0000ffff {
		err = io.EOF
	}
	return n, err
}

// 在直发 SSE 的首个按需读取中创建解码器。gzip.NewReader 会读取帧头，
// 不应阻塞 /forward 的响应头或绕过首字节和空闲超时。
func decodeStream(src io.Reader, coding string) (io.ReadCloser, error) {
	switch coding {
	case "br":
		return io.NopCloser(brotli.NewReader(src)), nil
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

func supportedCoding(coding string) bool {
	return coding == "zstd" || coding == "br" || coding == "gzip"
}

func streamCoding(headers http.Header) (string, bool) {
	var coding string
	for token := range strings.SplitSeq(strings.ToLower(strings.Join(headers.Values("Content-Encoding"), ",")), ",") {
		name := strings.TrimSpace(token)
		if name == "" || name == "identity" {
			continue
		}
		if coding != "" || (name != "x-gzip" && !supportedCoding(name)) {
			return "", false
		}
		coding = name
	}
	return coding, true
}

func noTransform(headers http.Header) bool {
	for _, value := range headers.Values("Cache-Control") {
		for directive := range strings.SplitSeq(value, ",") {
			if strings.EqualFold(strings.TrimSpace(directive), "no-transform") {
				return true
			}
		}
	}
	return false
}

// 禁止转换的压缩 SSE 仅在门控期间缓存原始字节。交接后直接写到客户端。
type encodedStream struct {
	io.Reader
	pending   *ingress.Prefix
	chunkSize int
	send      func([]byte)
}

func (s *encodedStream) Read(p []byte) (int, error) {
	if s.send != nil {
		n, err := s.Reader.Read(p)
		if n > 0 {
			s.send(p[:n])
		}
		return n, err
	}
	n, err := s.Reader.Read(p[:min(len(p), s.chunkSize)])
	if n > 0 {
		if _, saveErr := s.pending.Append(p[:n]); saveErr != nil {
			return 0, saveErr
		}
	}
	return n, err
}
