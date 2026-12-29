package main

import (
	"errors"
	"io"
	"runtime"
	"sync"

	"github.com/ebitengine/purego"
)

// klauspost 把 -1、1、2 都映射为 SpeedFastest。通过 libzstd 的稳定流式 API
// 与 Node 使用同样的等级；保留 CGO_ENABLED=0 的跨架构构建。
type zstdAPI struct {
	create    func() uintptr
	free      func(uintptr) uintptr
	set       func(uintptr, int32, int32) uintptr
	compress  func(uintptr, *zstdBuffer, *zstdBuffer, int32) uintptr
	isError   func(uintptr) uint32
	errorName func(uintptr) string
}

var loadZstd = sync.OnceValue(func() *zstdAPI {
	name := "libzstd.so.1"
	if runtime.GOOS == "darwin" {
		name = "libzstd.1.dylib"
	}
	handle, err := purego.Dlopen(name, purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return nil
	}
	lib := &zstdAPI{}
	for symbol, target := range map[string]any{
		"ZSTD_createCCtx":        &lib.create,
		"ZSTD_freeCCtx":          &lib.free,
		"ZSTD_CCtx_setParameter": &lib.set,
		"ZSTD_compressStream2":   &lib.compress,
		"ZSTD_isError":           &lib.isError,
		"ZSTD_getErrorName":      &lib.errorName,
	} {
		address, err := purego.Dlsym(handle, symbol)
		if err != nil {
			_ = purego.Dlclose(handle)
			return nil
		}
		purego.RegisterFunc(target, address)
	}
	return lib
})

// 对应 zstd.h 的 ZSTD_inBuffer / ZSTD_outBuffer。默认缓冲模式下
// ZSTD_compressStream2 返回后不持有输入、输出指针。
type zstdBuffer struct {
	data      *byte
	size, pos uintptr
}

type zstdWriter struct {
	*zstdAPI
	ctx uintptr
	dst io.Writer
	buf [32 << 10]byte
}

func (lib *zstdAPI) writer(dst io.Writer, level int) (*zstdWriter, error) {
	const compressionLevel, windowLog = 100, 101
	ctx := lib.create()
	if ctx == 0 {
		return nil, errors.New("zstd: cannot allocate context")
	}
	for _, opt := range [][2]int32{{compressionLevel, int32(level)}, {windowLog, 17}} {
		if code := lib.set(ctx, opt[0], opt[1]); lib.isError(code) != 0 {
			lib.free(ctx)
			return nil, errors.New(lib.errorName(code))
		}
	}
	return &zstdWriter{zstdAPI: lib, ctx: ctx, dst: dst}, nil
}

const (
	zstdContinue = iota
	zstdFlush
	zstdEnd
)

func (w *zstdWriter) push(p []byte, mode int32) (int, error) {
	input := zstdBuffer{size: uintptr(len(p))}
	if len(p) != 0 {
		input.data = &p[0]
	}
	output := zstdBuffer{data: &w.buf[0], size: uintptr(len(w.buf))}
	for {
		output.pos = 0
		left := w.compress(w.ctx, &output, &input, mode)
		if w.isError(left) != 0 {
			return int(input.pos), errors.New(w.errorName(left))
		}
		if output.pos > 0 {
			if _, err := w.dst.Write(w.buf[:output.pos]); err != nil {
				return int(input.pos), err
			}
		}
		if input.pos == input.size && (mode == zstdContinue || left == 0) {
			return len(p), nil
		}
	}
}

func (w *zstdWriter) Write(p []byte) (int, error) {
	return w.push(p, zstdContinue)
}

func (w *zstdWriter) Flush() error {
	_, err := w.push(nil, zstdFlush)
	return err
}

func (w *zstdWriter) Close() error {
	defer w.free(w.ctx)
	_, err := w.push(nil, zstdEnd)
	return err
}
