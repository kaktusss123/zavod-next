<script lang="ts">
  import App from "./App.svelte";
  import SignIn from "./components/SignIn.svelte";
  import { createAppStores } from "./stores/app.svelte.js";

  const stores = createAppStores();
  const signedOut = $derived(stores.shell.authRequired || stores.ws.sessionRevoked);

  $effect(() => {
    if (!signedOut) return () => stores.destroy();
  });
</script>

{#if signedOut}
  <SignIn message={stores.ws.sessionRevoked ? "Доступ этого браузера отозван." : undefined} />
{:else}
  <App {stores} />
{/if}
