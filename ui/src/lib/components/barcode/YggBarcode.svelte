<script lang="ts">
  import { reportClient } from "$lib/rpc";
  import { translate } from "$lib/locale/i18n";
  import Skeleton from "$lib/components/ui/Skeleton.svelte";

  export type BarcodeFormat = "qr" | "code128" | "ean13" | "ean8" | "code39" | "datamatrix";
  export type BarcodeOutput = "svg" | "png";

  interface Props {
    format?: BarcodeFormat;
    content: string;
    output?: BarcodeOutput;
    width?: number;
    height?: number;
    margin?: number;
    alt?: string;
    class?: string;
  }

  let {
    format = "qr",
    content,
    output = "svg",
    width = 200,
    height = 200,
    margin = 4,
    alt,
    class: className = "",
  }: Props = $props();

  let objectUrl = $state("");
  let loading = $state(false);
  let errorMsg = $state("");

  const trimmedContent = $derived(content.trim());
  const altText = $derived(alt ?? `${format.toUpperCase()} barcode: ${trimmedContent}`);

  $effect(() => {
    const fmt = format;
    const val = trimmedContent;
    const out = output;
    const w = width;
    const h = height;
    const m = margin;

    if (!val) {
      objectUrl = "";
      errorMsg = "";
      loading = false;
      return;
    }

    let cancelled = false;
    let createdUrl = "";

    loading = true;
    errorMsg = "";

    reportClient
      .renderBarcode({
        format: fmt,
        content: val,
        output: out,
        width: w,
        height: h,
        margin: m,
      })
      .then((res) => {
        if (cancelled) return;
        const bytes = new Uint8Array(res.data);
        const mime = res.contentType || (out === "png" ? "image/png" : "image/svg+xml");
        const blob = new Blob([bytes], { type: mime });
        createdUrl = URL.createObjectURL(blob);
        objectUrl = createdUrl;
        loading = false;
      })
      .catch((err: unknown) => {
        if (cancelled) return;
        objectUrl = "";
        errorMsg = err instanceof Error && err.message ? err.message : translate("barcode.error");
        loading = false;
      });

    return () => {
      cancelled = true;
      if (createdUrl) {
        URL.revokeObjectURL(createdUrl);
      }
    };
  });
</script>

<div
  class="inline-flex flex-col items-center justify-center rounded-md border border-ygg-border bg-ygg-surface p-2 {className}"
>
  {#if !trimmedContent}
    <span class="px-2 py-1 text-xs text-ygg-text-muted">{translate("barcode.empty")}</span>
  {:else if loading}
    <div class="flex flex-col items-center gap-1.5" aria-busy="true" aria-label={translate("barcode.loading")}>
      <Skeleton class="h-24 w-24 rounded-md" />
    </div>
  {:else if errorMsg}
    <div
      role="alert"
      class="rounded bg-ygg-danger-bg px-2.5 py-1.5 text-xs font-medium text-ygg-danger"
    >
      {errorMsg}
    </div>
  {:else if objectUrl}
    <img
      src={objectUrl}
      alt={altText}
      style="max-width: {width}px; max-height: {height}px;"
      class="block h-auto w-auto rounded-sm bg-ygg-surface p-1"
    />
  {/if}
</div>
