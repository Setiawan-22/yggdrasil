<script lang="ts">
  import { themeStore } from "$lib/stores/theme.svelte";

  interface Props {
    variant?: "mark" | "lockup";
    size?: number;
    class?: string;
  }

  let { variant = "mark", size = 28, class: className = "" }: Props = $props();

  const markSrc = $derived(
    themeStore.resolved === "dark"
      ? "/brand/yggdrasil-mark-dark.svg"
      : "/brand/yggdrasil-mark.svg",
  );
</script>

{#if variant === "lockup"}
  <span class="inline-flex items-center gap-2.5 select-none {className}">
    <img
      src={markSrc}
      alt=""
      aria-hidden="true"
      style={`height:${size}px;width:auto;`}
      class="shrink-0 object-contain"
    />
    <span class="text-base font-semibold tracking-tight text-ygg-text">Yggdrasil</span>
  </span>
{:else}
  <img
    src={markSrc}
    alt="Yggdrasil"
    style={`height:${size}px;width:auto;`}
    class="shrink-0 object-contain select-none {className}"
  />
{/if}
