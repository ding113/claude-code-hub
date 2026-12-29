import { Transform, type TransformCallback } from "node:stream";
import { createZstdDecompress, type ZstdOptions } from "node:zlib";

// 旧版 Node 在同一个输入块含多个 zstd 帧时会提前结束，丢掉剩余输入。
// 借助公开的 bytesWritten 继续解码未消费的部分，不缓存整个帧或等到 SSE 结束。
// https://github.com/nodejs/node/pull/65865
export class MultiFrameDecoder extends Transform {
  private decoder: ReturnType<typeof createZstdDecompress>;

  constructor(private readonly options: ZstdOptions) {
    super();
    this.decoder = this.nextDecoder();
  }

  private nextDecoder() {
    const decoder = createZstdDecompress(this.options);
    decoder.on("data", (data: Buffer) => {
      if (!this.push(data)) decoder.pause();
    });
    decoder.on("error", (err) => this.destroy(err));
    return decoder;
  }

  override _read(size: number) {
    super._read(size);
    this.decoder.resume();
  }

  override _transform(chunk: Buffer, encoding: BufferEncoding, done: TransformCallback) {
    const decoder = this.decoder;
    const before = decoder.bytesWritten;
    decoder.write(chunk, (err) => {
      if (err || this.destroyed) return done(err);
      const used = decoder.bytesWritten - before;
      if (used === chunk.length) return done();
      const next = () => {
        decoder.destroy();
        if (this.destroyed) return done();
        this.decoder = this.nextDecoder();
        this._transform(chunk.subarray(used), encoding, done);
      };
      if (decoder.readableEnded) next();
      else decoder.once("end", next);
    });
  }

  override _flush(done: TransformCallback) {
    this.decoder.once("end", done);
    this.decoder.end();
  }

  override _destroy(err: Error | null, done: (error: Error | null) => void) {
    this.decoder.destroy();
    done(err);
  }
}

export function zstdDecoder(options: ZstdOptions): Transform {
  return Number.parseInt(process.versions.node, 10) >= 26
    ? createZstdDecompress(options)
    : new MultiFrameDecoder(options);
}
