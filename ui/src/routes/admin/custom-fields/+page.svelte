<script lang="ts">
  import type { CustomFieldDefinition } from "$gen/ygg/customfield/v1/customfield_pb";
  import { Badge, Button, Card, Input, Select, Skeleton } from "$lib/components/ui";
  import { translate } from "$lib/locale/i18n";
  import { customFieldClient, handleRpcError } from "$lib/rpc";
  import { authStore } from "$lib/stores/auth.svelte";
  import { toastStore } from "$lib/stores/toast.svelte";

  const activeLocale = $derived(authStore.locale);

  let entityType = $state("helpdesk.ticket");
  let loading = $state(false);
  let fields = $state<CustomFieldDefinition[]>([]);

  let editingId = $state("");
  let editingVersion = $state(0n);
  let fieldKey = $state("");
  let label = $state("");
  let i18nKey = $state("");
  let fieldType = $state("text");
  let optionsJson = $state("{}");
  let isRequired = $state(false);
  let displayOrder = $state("10");
  let saving = $state(false);

  async function loadFields(): Promise<void> {
    if (!entityType.trim()) return;
    loading = true;
    try {
      const res = await customFieldClient.listFieldDefinitions({
        entityType: entityType.trim(),
      });
      fields = res.items;
    } catch (err) {
      handleRpcError(err);
    } finally {
      loading = false;
    }
  }

  $effect(() => {
    void loadFields();
  });

  function startEdit(f: CustomFieldDefinition) {
    editingId = f.id;
    editingVersion = f.version;
    fieldKey = f.fieldKey;
    label = f.label;
    i18nKey = f.i18nKey;
    fieldType = f.fieldType;
    optionsJson = f.optionsJson || "{}";
    isRequired = f.isRequired;
    displayOrder = String(f.displayOrder);
  }

  function resetForm() {
    editingId = "";
    editingVersion = 0n;
    fieldKey = "";
    label = "";
    i18nKey = "";
    fieldType = "text";
    optionsJson = "{}";
    isRequired = false;
    displayOrder = "10";
  }

  async function handleSave(e: SubmitEvent): Promise<void> {
    e.preventDefault();
    if (!entityType.trim() || !fieldKey.trim() || !label.trim()) return;
    saving = true;
    try {
      await customFieldClient.upsertFieldDefinition({
        id: editingId || undefined,
        entityType: entityType.trim(),
        fieldKey: fieldKey.trim(),
        label: label.trim(),
        i18nKey: i18nKey.trim(),
        fieldType,
        optionsJson: optionsJson.trim() || "{}",
        isRequired,
        displayOrder: Number(displayOrder) || 0,
        isActive: true,
        expectedVersion: editingVersion,
      });
      toastStore.success("Custom field saved");
      resetForm();
      await loadFields();
    } catch (err) {
      handleRpcError(err);
    } finally {
      saving = false;
    }
  }

  async function handleDelete(id: string): Promise<void> {
    try {
      await customFieldClient.deleteFieldDefinition({ id });
      toastStore.success("Custom field deleted");
      if (editingId === id) {
        resetForm();
      }
      await loadFields();
    } catch (err) {
      handleRpcError(err);
    }
  }
</script>

<div class="flex flex-col gap-5">
  <div class="flex flex-wrap items-center justify-between gap-3">
    <div>
      <h2 class="text-lg font-semibold text-ygg-text">
        {translate("admin.custom_fields.title", {}, undefined, activeLocale)}
      </h2>
      <p class="text-xs text-ygg-text-muted">
        {translate("admin.custom_fields.subtitle", {}, undefined, activeLocale)}
      </p>
    </div>
    <div class="flex items-end gap-2">
      <Input
        label={translate("admin.custom_fields.entity_type", {}, undefined, activeLocale)}
        bind:value={entityType}
        class="w-52"
      />
      <Button size="sm" variant="secondary" onclick={() => void loadFields()}>
        {translate("ui.action.reload", {}, undefined, activeLocale)}
      </Button>
    </div>
  </div>

  <div class="grid grid-cols-1 gap-5 lg:grid-cols-12">
    <div class="lg:col-span-5">
      <Card title={translate("admin.custom_fields.add_field", {}, undefined, activeLocale)}>
        <form onsubmit={handleSave} class="flex flex-col gap-3">
          <Input
            label={translate("admin.custom_fields.field_key", {}, undefined, activeLocale)}
            bind:value={fieldKey}
            required
            placeholder="asset_tag"
            readonly={Boolean(editingId)}
          />
          <Input label="Label" bind:value={label} required placeholder="Asset Tag" />
          <Input label="i18n Key (optional)" bind:value={i18nKey} placeholder="helpdesk.cf.asset_tag" />
          <div class="grid grid-cols-2 gap-3">
            <Select
              label={translate("admin.custom_fields.field_type", {}, undefined, activeLocale)}
              bind:value={fieldType}
              options={[
                { value: "text", label: "text" },
                { value: "number", label: "number" },
                { value: "decimal", label: "decimal" },
                { value: "bool", label: "bool" },
                { value: "date", label: "date" },
                { value: "select", label: "select" },
                { value: "json", label: "json" },
              ]}
            />
            <Input label="Display Order" type="number" bind:value={displayOrder} />
          </div>
          <label class="flex flex-col gap-1 text-xs font-medium text-ygg-text">
            <span>Options JSON</span>
            <textarea
              rows="3"
              bind:value={optionsJson}
              class="rounded-md border border-ygg-border bg-ygg-surface px-3 py-2 font-mono text-xs text-ygg-text focus:border-ygg-border-focus focus:outline-none"
            ></textarea>
          </label>
          <label class="inline-flex items-center gap-2 text-xs text-ygg-text">
            <input type="checkbox" bind:checked={isRequired} class="accent-ygg-primary" />
            <span>{translate("admin.custom_fields.required", {}, undefined, activeLocale)}</span>
          </label>
          <div class="flex justify-end gap-2">
            {#if editingId}
              <Button variant="secondary" size="sm" onclick={resetForm}>
                {translate("ui.action.cancel", {}, undefined, activeLocale)}
              </Button>
            {/if}
            <Button type="submit" size="sm" loading={saving}>
              {translate("ui.action.save", {}, undefined, activeLocale)}
            </Button>
          </div>
        </form>
      </Card>
    </div>

    <div class="lg:col-span-7">
      <Card title={`Fields for ${entityType}`} subtitle={`${fields.length} field(s)`}>
        {#if loading && fields.length === 0}
          <Skeleton variant="table" rows={4} />
        {:else if fields.length === 0}
          <p class="text-xs text-ygg-text-muted">No custom fields defined for this entity.</p>
        {:else}
          <div class="overflow-x-auto">
            <table class="w-full border-collapse text-left text-xs">
              <thead>
                <tr class="border-b border-ygg-border text-ygg-text-muted">
                  <th class="py-2 pr-3 font-medium">Key</th>
                  <th class="py-2 pr-3 font-medium">Label</th>
                  <th class="py-2 pr-3 font-medium">Type</th>
                  <th class="py-2 pr-3 font-medium">Required</th>
                  <th class="py-2 font-medium">Actions</th>
                </tr>
              </thead>
              <tbody>
                {#each fields as f (f.id)}
                  <tr class="border-b border-ygg-border/60">
                    <td class="py-2 pr-3 font-mono text-ygg-text">{f.fieldKey}</td>
                    <td class="py-2 pr-3 text-ygg-text">{f.label}</td>
                    <td class="py-2 pr-3"><Badge variant="primary" label={f.fieldType} /></td>
                    <td class="py-2 pr-3">
                      <Badge variant={f.isRequired ? "warning" : "muted"} label={f.isRequired ? "Yes" : "No"} />
                    </td>
                    <td class="py-2">
                      <div class="flex items-center gap-2">
                        <Button size="sm" variant="ghost" onclick={() => startEdit(f)}>
                          {translate("ui.action.edit", {}, undefined, activeLocale)}
                        </Button>
                        <Button size="sm" variant="ghost" onclick={() => void handleDelete(f.id)}>
                          {translate("ui.action.delete", {}, undefined, activeLocale)}
                        </Button>
                      </div>
                    </td>
                  </tr>
                {/each}
              </tbody>
            </table>
          </div>
        {/if}
      </Card>
    </div>
  </div>
</div>
