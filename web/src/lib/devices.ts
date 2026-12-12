import { renderSVG } from "uqr";

export interface Device {
  id: string;
  label: string;
  createdAt: string;
  pending: boolean;
  current: boolean;
}

export interface Devices {
  publicUrl: string;
  devices: Device[];
}

interface Link {
  id: string;
  url: string;
  expiresAt: string;
}

export function deviceApi(nodeId: string, signal: AbortSignal) {
  const path = "/api/auth/devices/" + encodeURIComponent(nodeId);
  async function request(method: string, suffix = "", label?: string) {
    const response = await fetch(path + suffix, {
      method,
      signal: AbortSignal.any([signal, AbortSignal.timeout(15000)]),
      cache: "no-store",
      redirect: "error",
      headers: { "X-Zavod-Devices": "1", "Content-Type": "application/json" },
      body: label === undefined ? undefined : JSON.stringify({ label }),
    });
    if (!response.ok) {
      switch (response.status) {
        case 401: throw new Error("Войдите в Завод заново.");
        case 403: throw new Error("Нет доступа к устройствам на этом узле.");
        case 409: throw new Error("Проверьте настройку HTTPS на узле.");
        case 503: throw new Error("Узел недоступен. Проверьте соединение.");
        default: throw new Error("Не удалось выполнить запрос. Обновите список устройств.");
      }
    }
    return response;
  }

  return {
    async list(): Promise<Devices> {
      const result: Devices = await (await request("GET")).json();
      if (typeof result?.publicUrl !== "string" || !Array.isArray(result.devices) ||
          result.devices.some((device) =>
            !device || typeof device.id !== "string" || !device.id ||
            typeof device.label !== "string" || typeof device.createdAt !== "string" ||
            typeof device.pending !== "boolean" || typeof device.current !== "boolean"
          )) {
        throw new Error("Обновите Завод на выбранном узле.");
      }
      return result;
    },
    async create(label: string, publicUrl: string) {
      const link: Link = await (await request("POST", "", label)).json();
      const url = new URL(link.url);
      const params = new URLSearchParams(url.hash.slice("#/auth/redeem?".length));
      const expiresAt = Date.parse(link.expiresAt);
      if (url.protocol !== "https:" || url.origin !== new URL(publicUrl).origin ||
          url.username || url.password || url.search || url.pathname !== "/" ||
          !url.hash.startsWith("#/auth/redeem?") || !params.get("code") ||
          !link.id || params.get("id") !== link.id || !Number.isFinite(expiresAt)) {
        throw new Error("Узел вернул некорректную ссылку.");
      }
      // Never send the one-time link to a third party or insert it as HTML.
      const svg = renderSVG(link.url, { border: 4, ecc: "M" });
      return {
        id: link.id,
        expiresAt,
        src: "data:image/svg+xml," + encodeURIComponent(svg),
        copyLink: () => navigator.clipboard.writeText(link.url),
      };
    },
    async revoke(id: string) {
      await request("DELETE", "/" + encodeURIComponent(id));
    },
  };
}
