---
name: zavod-visualize
description: Explain a decision with an interactive view inside a Zavod reply.
---

Use a visual when it helps the reader compare alternatives, understand a flow, see a trend, or try an interface. Keep simple answers in text. For a requested project change or a standalone deliverable, do that work separately.

1. Pick one question per view. Show the meaningful initial state without interaction. Give comparisons the same scale, sample data and starting point. Label illustrative data and distinguish it from observations. For a prototype, implement the primary action, return path and reset. Simulate effects locally.
2. Build a self-contained HTML fragment. Use inline CSS, JS, SVG or canvas. No imports, external resources, network, forms that submit, navigation, storage, parent access or host API. Embed small images as data URLs only. Do not include credentials or private data. The fragment and scripts are stored in the session.
3. Use the conversation's language. Inherit the reading font, leave the outer background transparent and start with the content. Use var(--foreground), var(--muted-foreground), var(--background), var(--card), var(--border), var(--primary) and var(--chart-1) through var(--chart-6). Use real buttons, keyboard focus, labels, legible contrast and units. Do not rely on color alone.
4. Fit a narrow phone as well as a desktop. Use intrinsic height, wrapping controls and scalable diagrams. The feed previews tall views and can reveal the full document. Put the key result first and let long charts and tables grow without their own vertical scrollbars. Avoid viewport height units, body height percentages and wide fixed layouts. Verify labels, interactions and error states. Use mode "wide" for a large view that benefits from expansion.
5. Call zavod_visualize with title, optionally mode, and either html (for small views or when disk writes are unavailable) or file (a .html/.htm file inside the session directory, outside uploads/). For large interactive prototypes (roughly >15 KB), assemble the HTML incrementally in the session directory (from small modules/files or append steps rather than one giant tool call) and publish it via file so you do not re-emit the entire HTML inline. The result is a reference. Insert it verbatim as its own paragraph with a blank line before and after, outside quotes, lists and code fences. Only use references returned by this tool in the current session. Never use local paths or native Codex markers. Publish separate views for multiple alternatives, each beside the relevant explanation. To revise, publish the new version and use its new reference.
6. Keep the surrounding explanation useful even if the view cannot load. If publication fails, correct the input or explain the result in text.

## Delegating Subagents

When session tools are enabled, spawn delegated workers via `zavod_create_session` with `kind: "subagent"` and an initial `prompt`. Subagent sessions stay hidden from the main sidebar, appear inside this session's Subagents tab, and automatically wake this session with a redacted final summary when their turn finishes—do not poll `zavod_get_session` in a loop. Use `zavod_send_message` on the subagent's `sessionId` for follow-up turns (which automatically re-arms the completion wake).
