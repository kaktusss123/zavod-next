<script lang="ts">
  let { owner, harness, problem, expanded = false }: {
    owner: string;
    harness?: string;
    problem?: string;
    expanded?: boolean;
  } = $props();
</script>

<details open={expanded} class="space-y-2 text-sm break-words [overflow-wrap:anywhere]">
  <summary class="cursor-pointer py-2 text-accent">Как настроить разборы в отдельном чате Pi</summary>
  {#if problem}
    <p>Отдельный разбор в Pi недоступен · {problem}.</p>
  {/if}
  <p>Эта настройка нужна только для разбора без инструментов в отдельном чате. Напоминания и поручения в рабочем разговоре действуют и без неё.</p>
  <p>На машине «{owner}» укажите один абсолютный путь к проверенному Pi в <code>ZAVOD_ANALYSIS_PI</code> и <code class="whitespace-nowrap">--pi-bin</code>. В настройках Pi оставьте команду и окружение по умолчанию.</p>
  {#if harness === "pi"}
    <p>Pi использует модель и уровень этого разговора.</p>
  {:else if !harness}
    <p>Для рабочих разговоров Pi нужны поддерживаемая модель и уровень самого разговора. Для Codex и agy модель разбора задаётся отдельно.</p>
  {:else}
    <p>Модель рабочего разговора сохранится. Выберите для Pi один из двух вариантов.</p>
  {/if}
  <p><code>opencode-go/deepseek-v4.1-flash</code> с уровнем <code>high</code> — единственная поддерживаемая внешняя модель. Нужен <code>OPENCODE_API_KEY</code> в окружении сервера.</p>
  <p><strong>Локальная модель</strong> требует сервера <code>openai-completions</code> без проверки ключа. Задайте <code>ZAVOD_ANALYSIS_URL</code> по полю <code>baseUrl</code> из <code>models.json</code> Pi, например <code>http://127.0.0.1:8080/v1</code>.</p>
  {#if harness !== "pi"}
    <p>Для отдельного разбора из Codex или agy явно задайте <code>ZAVOD_ANALYSIS_MODEL=provider/model</code>. Для внешней модели оставьте <code>ZAVOD_ANALYSIS_URL</code> пустым.</p>
  {/if}
  <p>Перезапустите сервер. После первого ответа откройте «Поручения» в рабочем разговоре. Когда вы добавите наблюдение или сохраните инструкцию, Завод покажет доступность разбора. Справка — <code>zavod serve --help</code>.</p>
</details>
