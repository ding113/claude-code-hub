import { logger } from "@/lib/logger";
import { requestFilterEngine } from "@/lib/request-filter-engine";
import { expandBody } from "./routing-core";
import type { ProxySession } from "./session";

/**
 * Provider-specific Request Filter
 * Применяет фильтры, привязанные к конкретному провайдеру или группе
 * Выполняется ПОСЛЕ выбора провайдера
 */
export class ProxyProviderRequestFilter {
  static async ensure(session: ProxySession): Promise<void> {
    if (session.getEndpointPolicy().bypassRequestFilters) {
      return;
    }

    if (!session.provider) {
      logger.warn(
        "[ProxyProviderRequestFilter] No provider selected, skipping provider-specific filters"
      );
      return;
    }

    if (session.request?.coreBody && (await requestFilterEngine.needsFullBody(session.request))) {
      await expandBody(session.request, session.clientAbortSignal);
    }
    try {
      await requestFilterEngine.applyForProvider(session);
    } catch (error) {
      // Fail-open: фильтр не блокирует основной поток
      logger.error("[ProxyProviderRequestFilter] Failed to apply provider-specific filters", {
        error,
        providerId: session.provider.id,
      });
    }
  }
}
