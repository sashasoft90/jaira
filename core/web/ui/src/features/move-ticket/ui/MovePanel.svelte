<script lang="ts">
  import { onMount, untrack } from 'svelte';
  import { newId, UnlockButton, useWriter } from '@/entities/phone';
  import type { Moves } from '@/entities/ticket';
  import { fetchForm } from '@/features/write-ticket';
  import { Refused, type Reason } from '@/shared/api';
  import { Button } from '@/shared/ui/button';
  import * as NativeSelect from '@/shared/ui/native-select';
  import { Textarea } from '@/shared/ui/textarea';
  import { moveTicket } from '../api/move';
  import { fieldLabel } from '../model/fields';

  let { id, move, isMoving = false, onchanged }: {
    id: string;
    // Gone once the move filed the ticket: what was said stays.
    move?: Moves;
    isMoving?: boolean;
    // Called after a refusal too: the ticket may have changed.
    onchanged: () => void;
  } = $props();

  const writer = useWriter();
  let isOpen = $state(untrack(() => isMoving));
  // Only a page opened through --allow-host signs; unknown until read.
  let isSigning = $state<boolean>();
  let to = $state('');
  let fill = $state<Record<string, string>>({});
  let reasons = $state.raw<Reason[]>([]);
  let busy = $state(false);
  let said = $state('');
  let error = $state('');

  const lanes = $derived(move?.lanes ?? []);
  const fields = $derived([...new Set(reasons.flatMap((r) => r.field ?? []))]);

  async function load() {
    try {
      const form = await fetchForm('default');
      isSigning = !!form.read_only;
      if (isSigning) await writer.look(form);
    } catch (e) { error = (e as Error).message; }
  }
  onMount(load);

  function choose() {
    reasons = [];
    error = said = '';
  }

  async function press() {
    if (!move) return;
    const { stand } = move;
    busy = true;
    error = said = '';
    try {
      const signing = await writer.signing(newId());
      if (!signing) return;
      const typed = Object.fromEntries(fields.flatMap((f) => (fill[f]?.trim() ? [[f, fill[f]]] : [])));
      const { lane, unsent, warning } = await moveTicket({ ticket: id, to, stand, fill: typed }, signing);
      reasons = [];
      fill = {};
      to = '';
      said = [`Moved to ${lane}.`, unsent && `Saved on that computer, not sent yet: ${unsent}`, warning].filter(Boolean).join(' ');
    } catch (e) {
      reasons = e instanceof Refused ? e.refused : [];
      error = e instanceof Refused ? e.message : `jaira web did not answer (${(e as Error).message}). It may have moved all the same: open the ticket again to see.`;
    } finally {
      busy = false;
      onchanged();
    }
  }
</script>

<svelte:document onvisibilitychange={() => { if (document.visibilityState === 'visible') void load(); }} />

<div class="mt-2 grid justify-items-start gap-2">
  {#if move}
    <Button variant="outline" size="sm" aria-expanded={isOpen} onclick={() => (isOpen = !isOpen)}>Move</Button>
  {/if}
  {#if move && isOpen}
    {#if move.why}
      <p class="text-muted-foreground">{move.why}</p>
    {:else if isSigning === false}
      <p class="text-muted-foreground">It can go to {lanes.map((l) => l.name).join(', ')}. Moving needs the signature of a registered device: open this page through the address of <code>--allow-host</code> (see <code>jaira web --help</code>).</p>
    {:else if writer.access === 'open'}
      <label class="text-muted-foreground flex flex-wrap items-center gap-2">Move to
        <NativeSelect.Root class="text-foreground max-w-full" bind:value={to} onchange={choose} disabled={busy}>
          <NativeSelect.Option value="">choose a lane</NativeSelect.Option>
          {#each lanes as l (l.id)}<NativeSelect.Option value={l.id}>{l.name}</NativeSelect.Option>{/each}
        </NativeSelect.Root>
      </label>
      {#if reasons.length}
        <ul class="text-destructive grid gap-1" role="alert">
          {#each reasons as r, i (i)}
            <li>{r.text}{#if r.detail}<small class="text-muted-foreground block">{r.detail}</small>{/if}</li>
          {/each}
        </ul>
        {#each fields as f (f)}
          <label class="text-muted-foreground grid w-full gap-1">{fieldLabel(f)}<Textarea class="text-foreground" bind:value={fill[f]} disabled={busy} /></label>
        {/each}
      {/if}
      <Button size="sm" onclick={press} disabled={busy || !to}>{fields.length ? 'Fill in and move' : 'Move it'}</Button>
    {:else if writer.access === 'locked'}
      <p class="text-muted-foreground">It can go to {lanes.map((l) => l.name).join(', ')}.</p>
      <UnlockButton {writer} label="Unlock to move it" />
    {:else if writer.access}
      <p class="text-muted-foreground">It can go to {lanes.map((l) => l.name).join(', ')}. This device is not registered to sign: see <code>jaira web --help</code>.</p>
    {/if}
  {/if}
  <p class="text-muted-foreground text-sm empty:hidden" role="status">{busy ? 'Moving…' : said}</p>
  {#if error}<p class="text-destructive text-sm" role="alert">{error}</p>{/if}
</div>
