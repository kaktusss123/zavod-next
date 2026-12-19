<script lang="ts">
  import type { ZavodApi } from "../../lib/api.js";

  let { read, node, epoch, target, seq, turn, insert }: {
    read: NonNullable<ZavodApi["getScheduleMessages"]>;
    node: string;
    epoch: string;
    target: string;
    seq: number;
    turn: string;
    insert?: (quote: string) => boolean;
  } = $props();

  let loading = $state(false);
  let answer = $state("");
  let error = $state("");

  async function toggle() {
    if (loading) return;
    error = "";
    if (answer) {
      answer = "";
      return;
    }
    loading = true;
    try {
      const page = await read(node, target, seq);
      const reply = page.messages.find(m =>
        m.seq > seq && m.turnId === turn && m.kind === "message" && m.role === "assistant");
      if (page.nodeEpoch !== epoch || page.sessionId !== target || reply?.textTruncated || !reply?.text?.trim()) {
        throw new Error("Missing or incomplete analysis reply");
      }
      answer = reply.text;
    } catch {
      error = "Не удалось показать ответ целиком. Откройте ход или повторите попытку.";
    } finally {
      loading = false;
    }
  }

  function add() {
    const quote = answer.split(/\r\n?|\n|\u2028|\u2029/).map(line => "> " + line).join("\n");
    if (!insert?.("Цитата из фонового разбора\n" + quote)) {
      error = "Не удалось добавить цитату. Проверьте состояние отправки и повторите попытку.";
    }
  }
</script>

<button aria-disabled={loading} aria-busy={loading} aria-expanded={!!answer} onclick={toggle}>
  {loading ? "Загрузка…" : answer ? "Свернуть разбор" : "Показать разбор"}
</button>
{#if answer}
  <blockquote class="my-2 whitespace-pre-wrap border-l-2 border-accent pl-3">{answer}</blockquote>
  {#if insert}
    <p>Проверьте цитату перед отправкой. В обычной истории она будет доступна другим агентам, в том числе на связанных машинах.</p>
    <button class="primary" onclick={add}>Добавить в черновик</button>
  {/if}
{/if}
{#if error}<div role="alert" class="text-status-danger">{error}</div>{/if}
