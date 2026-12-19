import { describe, expect, it, vi } from "vitest";
import { fetchUpstreamModels } from "@/actions/providers";
import { fetchWithDispatcher } from "@/lib/proxy-agent";

vi.mock("@/lib/auth", () => ({ getSession: async () => ({ user: { role: "admin" } }) }));
vi.mock("@/lib/proxy-agent", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/lib/proxy-agent")>()),
  createProxyAgentForProvider: () => null,
  fetchWithDispatcher: vi.fn(),
}));

describe("provider picker MiniMax discovery", () => {
  it.each(["https://api.minimax.io", "https://api.minimaxi.com", "https://api.minimax.cn"])(
    "fetches M4 from the versioned OpenAI base at %s",
    async (origin) => {
      vi.mocked(fetchWithDispatcher).mockResolvedValue(
        Response.json({ data: [{ id: "MiniMax-M4" }] })
      );
      const result = await fetchUpstreamModels({
        providerUrl: `${origin}/v1`,
        providerType: "openai-compatible",
        apiKey: "fixture-key",
      });
      expect(fetchWithDispatcher).toHaveBeenCalledWith(
        `${origin}/v1/models`,
        expect.objectContaining({
          method: "GET",
          headers: { Authorization: "Bearer fixture-key" },
        })
      );
      expect(result).toEqual({ ok: true, data: { models: ["MiniMax-M4"], source: "upstream" } });
    }
  );
});
