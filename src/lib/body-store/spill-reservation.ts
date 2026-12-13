import { type ClientRequest, request } from "node:http";
import { LocalCapacityError } from "@/lib/memory/governor";

// One duplex request per unlinked file. The response is a stream of byte
// grants. A process exiting closes its file and returns its grant to Go.
export class SpillReservation {
  private readonly stream: ClientRequest;
  private held = 0;
  private failed = false;
  private pending?: PromiseWithResolvers<number>;

  constructor(socketPath: string, timeoutMs = 20_000) {
    this.stream = request(
      { socketPath, method: "POST", path: "/spill", agent: false },
      (response) => {
        if (response.statusCode !== 200) {
          response.resume();
          this.close();
          return;
        }
        let line = "";
        response.setEncoding("ascii");
        response.on("data", (chunk: string) => {
          line += chunk;
          if (!line.endsWith("\n")) return;
          this.pending?.resolve(Number(line));
          line = "";
        });
        response.once("error", () => this.close());
        response.once("end", () => this.close());
      }
    );
    this.stream.once("error", () => this.close());
    this.stream.once("close", () => this.close());
    this.timeoutMs = timeoutMs;
  }

  private readonly timeoutMs: number;

  // ByteStore serializes writes. Only one grant can be outstanding.
  async reserve(total: number): Promise<void> {
    if (this.failed) throw new LocalCapacityError();
    if (total <= this.held) return;
    const grant = Promise.withResolvers<number>();
    this.pending = grant;
    const timer = setTimeout(() => grant.reject(new LocalCapacityError()), this.timeoutMs);
    try {
      this.stream.write(`${total}\n`);
      this.held = await grant.promise;
      if (!Number.isSafeInteger(this.held) || this.held < total) throw new LocalCapacityError();
    } finally {
      clearTimeout(timer);
      this.pending = undefined;
    }
  }

  close() {
    if (this.failed) return;
    this.failed = true;
    this.pending?.reject(new LocalCapacityError());
    this.stream.destroy();
  }
}
