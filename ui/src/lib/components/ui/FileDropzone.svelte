<script lang="ts">
  import { translate } from "$lib/locale/i18n";
  import Icon from "./Icon.svelte";

  interface Props {
    accept?: string;
    multiple?: boolean;
    maxSizeBytes?: number;
    disabled?: boolean;
    label?: string;
    hint?: string;
    errors?: string[];
    class?: string;
    onFiles: (files: File[]) => void;
  }

  let {
    accept,
    multiple = false,
    maxSizeBytes = 10 * 1024 * 1024,
    disabled = false,
    label,
    hint = "PDF, PNG, CSV up to 10 MB",
    errors = [],
    class: className = "",
    onFiles,
  }: Props = $props();

  const generatedId = $props.id();
  let isDragging = $state(false);
  let localError = $state("");
  let fileInputRef = $state<HTMLInputElement | null>(null);

  const combinedErrors = $derived(localError ? [...errors, localError] : errors);

  function handleFileList(fileList: FileList | null) {
    localError = "";
    if (!fileList || fileList.length === 0) return;

    const selected = Array.from(fileList);
    const oversized = selected.find((f) => maxSizeBytes > 0 && f.size > maxSizeBytes);
    if (oversized) {
      localError = `${oversized.name} exceeds max file size (${Math.round(maxSizeBytes / (1024 * 1024))} MB).`;
      return;
    }

    onFiles(multiple ? selected : [selected[0]]);
  }

  function handleDrop(e: DragEvent) {
    e.preventDefault();
    isDragging = false;
    if (disabled) return;
    handleFileList(e.dataTransfer?.files ?? null);
  }
</script>

<div class="flex flex-col gap-1.5 {className}">
  {#if label}
    <label for={generatedId} class="text-sm font-medium text-ygg-text">
      {label}
    </label>
  {/if}

  <div
    role="button"
    tabindex={disabled ? -1 : 0}
    aria-disabled={disabled}
    onclick={() => {
      if (!disabled) fileInputRef?.click();
    }}
    onkeydown={(e) => {
      if (!disabled && (e.key === "Enter" || e.key === " ")) {
        e.preventDefault();
        fileInputRef?.click();
      }
    }}
    ondragover={(e) => {
      e.preventDefault();
      if (!disabled) isDragging = true;
    }}
    ondragleave={() => {
      isDragging = false;
    }}
    ondrop={handleDrop}
    class="flex cursor-pointer flex-col items-center justify-center gap-1.5 rounded-lg border-2 border-dashed px-4 py-6 text-center transition focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ygg-border-focus {disabled ? 'cursor-not-allowed opacity-60' : ''} {isDragging ? 'border-ygg-primary bg-ygg-primary-subtle' : combinedErrors.length > 0 ? 'border-ygg-danger bg-ygg-danger-bg/40' : 'border-ygg-border bg-ygg-surface hover:bg-ygg-surface-muted'}"
  >
    <Icon name="upload" size={20} class="text-ygg-text-muted" />
    <p class="text-sm font-medium text-ygg-text">{translate("ui.dropzone.prompt")}</p>
    {#if hint}
      <p class="text-xs text-ygg-text-muted">{hint}</p>
    {/if}

    <input
      bind:this={fileInputRef}
      id={generatedId}
      type="file"
      {accept}
      {multiple}
      {disabled}
      class="visually-hidden"
      onchange={(e) => {
        handleFileList(e.currentTarget.files);
        e.currentTarget.value = "";
      }}
    />
  </div>

  {#if combinedErrors.length > 0}
    <ul class="flex flex-col gap-1">
      {#each combinedErrors as err, idx (`${idx}-${err}`)}
        <li class="rounded bg-ygg-danger-bg px-2.5 py-1 text-xs font-medium text-ygg-danger">
          {err}
        </li>
      {/each}
    </ul>
  {/if}
</div>
