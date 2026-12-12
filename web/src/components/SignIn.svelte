<script lang="ts">
  import QrCode from "lucide-svelte/icons/qr-code";
  import Button from "./ui/Button.svelte";
  let { message }: { message?: string } = $props();
</script>

<main class="grid min-h-dvh place-items-center bg-bg-canvas p-6 text-text-primary">
  <section class="grid max-w-sm justify-items-center gap-5 text-center" aria-labelledby="sign-in-title">
    <QrCode size={36} />
    <h1 id="sign-in-title" class="text-xl font-semibold">Вход в Завод</h1>
    {#if message}<p role="alert" class="text-sm text-status-warning">{message}</p>{/if}
    <p class="text-sm leading-6 text-text-secondary">
      На подключённом компьютере откройте настройки и выберите узел
      <strong class="break-all font-medium text-text-primary">{window.location.host}</strong>.
      В разделе «Устройства» нажмите «Создать QR-код». Отсканируйте код или скопируйте ссылку и откройте её в этом браузере.
    </p>
    <Button size="md" onclick={() => window.location.reload()}>Проверить вход</Button>
  </section>
</main>
