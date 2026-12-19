<script lang="ts">
  import type { ZavodApi } from "../../lib/api.js";

  let { read, node, epoch, target, seq, turn, git, insert }: {
    read: NonNullable<ZavodApi["getScheduleMessages"]>;
    node: string;
    epoch: string;
    target: string;
    seq: number;
    turn: string;
    git?: { project: string; head: string };
    insert?: (quote: string) => boolean;
  } = $props();

  let loading = $state(false);
  let answer = $state("");
  let error = $state("");

  const oneLine = (text: string) => text.replace(/[\r\n\u2028\u2029]+/g, " ").trim();
  const gitMeta = $derived.by(() => {
    if (!git) return undefined;
    const project = oneLine(git.project);
    const head = oneLine(git.head);
    return project && head ? { project, head } : undefined;
  });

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
      const after = page.messages.filter(m => m.seq > seq);
      const replies = after.filter(m => m.turnId === turn && m.kind === "message" && m.role === "assistant");
      const reply = replies.length === 1 ? replies[0] : undefined;
      const complete = !page.hasMore || after.at(-1)?.turnId !== turn;
      if (page.nodeEpoch !== epoch || page.sessionId !== target || !complete || !reply || reply.textTruncated || !reply.text?.trim()) {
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
    const header = gitMeta ? `> Git HEAD · ${gitMeta.project} · ${gitMeta.head} · #${seq}\n` : "";
    if (!insert?.("Цитата из фонового разбора\n" + header + quote + "\n\n")) {
      error = "Не удалось добавить цитату. Проверьте состояние отправки и повторите попытку.";
    }
  }
</script>

<button aria-disabled={loading} aria-busy={loading} aria-expanded={!!answer} onclick={toggle}>
  {loading ? "Загрузка…" : answer ? "Свернуть разбор" : "Показать разбор"}
</button>
{#if answer}
  {#if gitMeta}
    <div class="my-2 space-y-1 text-xs text-text-secondary break-words [overflow-wrap:anywhere]">
      <div>Git HEAD · {gitMeta.project} · <code class="break-all select-all">{gitMeta.head}</code> · #{seq}</div>
      <p>Pi видит название проекта и версии без кода. Проверьте изменения в рабочем разговоре.</p>
    </div>
  {/if}
  <blockquote class="my-2 whitespace-pre-wrap break-words [overflow-wrap:anywhere] border-l-2 border-accent pl-3">{answer}</blockquote>
  {#if insert}
    <p>Проверьте цитату перед отправкой. В обычной истории она будет доступна другим агентам, в том числе на связанных машинах.</p>
    <button class="primary" onclick={add}>Добавить в черновик</button>
  {/if}
{/if}
{#if error}<div role="alert" class="text-status-danger">{error}</div>{/if}
