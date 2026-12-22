<script lang="ts">
  import {
    readMCPElicitationForm,
    type MCPElicitation,
  } from "../../lib/mcp-elicitation.js";
  import Button from "../ui/Button.svelte";

  interface Props {
    elicitation: MCPElicitation;
    disabled: boolean;
    onAnswer: (answer: Record<string, unknown>) => void;
  }

  let { elicitation, disabled, onAnswer }: Props = $props();
  let error = $state("");

  function submit(event: SubmitEvent & { currentTarget: HTMLFormElement }): void {
    event.preventDefault();
    if (disabled || elicitation.mode !== "form") return;
    const result = readMCPElicitationForm(elicitation.fields, new FormData(event.currentTarget));
    if ("error" in result) {
      error = result.error;
      return;
    }
    error = "";
    onAnswer({ action: "accept", content: result.content });
  }
</script>

<form autocomplete="off" class="space-y-2.5" onsubmit={submit} oninput={() => { error = ""; }}>
  <p class="text-xs text-text-secondary">MCP server <strong class="text-text-primary">{elicitation.serverName}</strong></p>
  {#if elicitation.mode === "form"}
    {#each elicitation.fields as field (field.name)}
      <fieldset {disabled} class="min-w-0 space-y-1.5 rounded-lg border border-border-subtle bg-bg-panel/60 p-2.5">
        <legend class="px-1 text-[0.6875rem] font-medium text-text-secondary">
          {field.title}{field.required ? " (required)" : ""}
        </legend>
        {#if field.description}
          <p class="text-xs text-text-secondary">{field.description}</p>
        {/if}
        {#if field.type === "array"}
          {#each field.options as option, index (index)}
            <label class="flex items-center gap-2 text-xs text-text-primary">
              <input
                type="checkbox"
                name={field.name}
                value={index}
                checked={Array.isArray(field.defaultValue) && field.defaultValue.includes(option.value)}
                class="accent-[var(--zavod-accent)]"
              />
              {option.label}
            </label>
          {/each}
        {:else if field.type === "boolean" || field.options.length > 0}
          <select
            name={field.name}
            aria-label={field.title}
            class="w-full max-w-full min-w-0 rounded-md border border-border-default bg-bg-field px-2 py-1 text-xs text-text-primary focus-visible:outline-2 focus-visible:outline-focus-ring"
          >
            <option value="" class="bg-bg-surface text-text-primary">Select…</option>
            {#if field.type === "boolean"}
              <option value="true" selected={field.defaultValue === true} class="bg-bg-surface text-text-primary">Yes</option>
              <option value="false" selected={field.defaultValue === false} class="bg-bg-surface text-text-primary">No</option>
            {:else}
              {#each field.options as option, index (index)}
                <option value={index} selected={field.defaultValue === option.value} class="bg-bg-surface text-text-primary">{option.label}</option>
              {/each}
            {/if}
          </select>
        {:else}
          <input
            type={field.type === "string" ? "text" : "number"}
            name={field.name}
            aria-label={field.title}
            value={typeof field.defaultValue === "string" || typeof field.defaultValue === "number" ? field.defaultValue : ""}
            step={field.type === "number" ? "any" : undefined}
            autocomplete="off"
            class="w-full rounded-md border border-border-default bg-bg-field px-2 py-1 text-xs text-text-primary focus-visible:outline-2 focus-visible:outline-focus-ring"
          />
        {/if}
      </fieldset>
    {/each}
  {:else if elicitation.mode === "url"}
    <p class="text-xs text-text-secondary">
      Destination <strong class="text-text-primary">{elicitation.host}</strong>
    </p>
    <p class="break-all font-mono text-[0.6875rem] text-text-secondary">{elicitation.href}</p>
  {:else}
    <p class="text-xs text-text-secondary">This request cannot be displayed.</p>
  {/if}

  {#if error}
    <p role="alert" class="text-xs text-status-danger-text">{error}</p>
  {/if}

  <div class="flex flex-wrap gap-1.5">
    {#if elicitation.mode === "form"}
      <Button type="submit" variant="primary" size="xs" {disabled}>Submit</Button>
    {:else if elicitation.mode === "url"}
      <Button
        type="button"
        variant="primary"
        size="xs"
        {disabled}
        onclick={() => {
          if (disabled || elicitation.mode !== "url") return;
          window.open(elicitation.href, "_blank", "noopener,noreferrer");
          onAnswer({ action: "accept" });
        }}
      >Accept and open link</Button>
    {/if}
    <Button type="button" variant="danger" size="xs" {disabled} onclick={() => onAnswer({ action: "decline" })}>
      Decline
    </Button>
    <Button type="button" variant="ghost" size="xs" {disabled} onclick={() => onAnswer({ action: "cancel" })}>
      Cancel
    </Button>
  </div>
</form>
