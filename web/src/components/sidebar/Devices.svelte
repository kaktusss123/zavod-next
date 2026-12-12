<script lang="ts">
  import { onMount } from "svelte";
  import QrCode from "lucide-svelte/icons/qr-code";
  import { deviceApi, type Devices } from "../../lib/devices.js";
  import Button from "../ui/Button.svelte";

  // The parent keys this panel by node ID. Closing it cancels any in-flight requests.
  let { nodeId }: { nodeId: string } = $props();
  const controller = new AbortController();
  // svelte-ignore state_referenced_locally
  const api = deviceApi(nodeId, controller.signal);
  let data = $state<Devices>();
  let qr = $state<Awaited<ReturnType<typeof api.create>>>();
  let label = $state("Телефон");
  let confirming = $state("");
  let busy = $state(false);
  let error = $state("");
  let notice = $state("");
  let generation = 0;

  async function copyLink() {
    const current = qr;
    if (!current || current.expiresAt <= Date.now()) return;
    let message: string;
    try {
      await current.copyLink();
      message = "Ссылка скопирована.";
    } catch {
      message = "Не удалось скопировать ссылку. Разрешите доступ к буферу обмена или отсканируйте QR-код.";
    }
    if (qr === current && !busy) notice = message;
  }

  async function refresh() {
    const request = ++generation;
    try {
      const result = await api.list();
      if (request !== generation) return;
      data = result;
      error = "";
      if (qr) {
        const device = data.devices.find((d) => d.id === qr?.id);
        if (!device?.pending) {
          qr = undefined;
          notice = device ? "Устройство подключено." : "Ссылка больше не действует.";
        }
      }
    } catch (err) {
      if (request === generation) error = failure(err);
    }
  }

  function failure(err: unknown) {
    return err instanceof Error && err.name === "Error"
      ? err.message
      : "Узел не ответил. Обновите список устройств.";
  }

  onMount(() => {
    void refresh();
    return () => controller.abort();
  });

  $effect(() => {
    if (!qr) return;
    const expiry = setTimeout(() => {
      qr = undefined;
      notice = "Время входа истекло. Создайте новый QR-код.";
      void refresh();
    }, Math.max(0, qr.expiresAt - Date.now()));
    let polling = false;
    const poll = setInterval(async () => {
      if (polling || busy || confirming) return;
      polling = true;
      await refresh();
      polling = false;
    }, 3500);
    return () => {
      clearTimeout(expiry);
      clearInterval(poll);
    };
  });

  async function mutate(id?: string) {
    if (!data || busy || (!id && (!label.trim() || qr))) return;
    busy = true;
    ++generation;
    error = notice = confirming = "";
    try {
      if (id) {
        await api.revoke(id);
        if (qr?.id === id) qr = undefined;
        data.devices = data.devices.filter((device) => device.id !== id);
        notice = "Доступ отозван.";
      } else {
        qr = await api.create(label.trim(), data.publicUrl);
      }
      await refresh();
    } catch (err) {
      error = failure(err);
    } finally {
      busy = false;
    }
  }
</script>

<section aria-label="Устройства" data-setting-field="nodes.devices" class="mb-5 overflow-hidden rounded-xl border border-border-subtle bg-[#10100f] text-[0.8125rem]">
  <div class="space-y-3 px-4 py-4">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <strong class="font-medium">Устройства</strong>
      <Button variant="ghost" disabled={busy} onclick={() => void refresh()}>Обновить список</Button>
    </div>
    {#if error}
      <p role="alert" class="text-status-danger">{error}</p>
    {/if}
    {#if notice}<p role="status">{notice}</p>{/if}
    {#if data}
      {#if data.publicUrl}
        <p class="break-all text-text-secondary">{data.publicUrl}</p>
        {#if qr}
          <div class="grid justify-items-center gap-3 text-center">
            <img class="w-60 max-w-full rounded-lg bg-white" src={qr.src} alt="Одноразовый QR-код для входа в Завод" />
            <p>Отсканируйте код или откройте ссылку на своём устройстве.<br />
              Один вход до {new Date(qr.expiresAt).toLocaleTimeString("ru-RU")}. Не делитесь ссылкой и кодом.</p>
            <div class="flex flex-wrap justify-center gap-2">
              <Button variant="primary" disabled={busy} onclick={() => void copyLink()}>Скопировать ссылку</Button>
              <Button disabled={busy} onclick={() => qr && void mutate(qr.id)}>Отозвать доступ</Button>
            </div>
          </div>
        {:else}
          <p>Войти на другом устройстве можно по QR-коду или одноразовой ссылке.</p>
          <form class="flex flex-wrap items-end gap-2" onsubmit={(e) => { e.preventDefault(); void mutate(); }}>
            <label class="min-w-0 flex-1 basis-36 text-text-secondary">
              Название устройства
              <input bind:value={label} required maxlength="64" disabled={busy}
                class="mt-1 block min-h-9 w-full rounded-md border border-border-default bg-bg-canvas px-2 text-base text-text-primary" />
            </label>
            <Button type="submit" variant="primary" class="min-h-9" disabled={busy || !label.trim()}>
              <QrCode size={16} /> Создать QR-код
            </Button>
          </form>
        {/if}
      {:else}
        <p class="text-text-secondary">Для входа по QR-коду выберите узел с настроенным адресом HTTPS.</p>
      {/if}
    {:else if !error}
      <p role="status">Загрузка устройств…</p>
    {/if}
  </div>
  {#each data?.devices ?? [] as device (device.id)}
    {#if device.id !== qr?.id}
      <div class="flex flex-wrap items-center justify-between gap-2 border-t border-border-subtle px-4 py-3">
        <div class="min-w-0">
          <div class="break-words">{device.label} {device.current ? "· Этот браузер" : ""}</div>
          <div class="text-xs text-text-secondary">
            {device.pending ? "Ожидает входа" : "Подключено"} · {new Date(device.createdAt).toLocaleString("ru-RU")}
          </div>
        </div>
        {#if confirming === device.id}
          <div class="flex flex-wrap gap-2">
            <Button onclick={() => (confirming = "")}>Отмена</Button>
            <Button variant="danger" onclick={() => void mutate(device.id)}>Подтвердить отзыв</Button>
          </div>
        {:else}
          <Button disabled={busy} onclick={() => (confirming = device.id)}>Отозвать</Button>
        {/if}
      </div>
    {/if}
  {/each}
</section>
