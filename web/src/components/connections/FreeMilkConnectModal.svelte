<script lang="ts">
  // FreeMilk connect.
  //
  // The account API only issues its bearer for an Apple or Google identity token
  // it can verify at the IdP. The app's registered OAuth client cannot be
  // completed headlessly (a restricted web client with one registered redirect
  // URI, plus Apple Sign In bound to the app), so this modal offers the two
  // paths a person can actually finish:
  //
  //   token    paste the access token (or gateway API key) copied out of a
  //            signed-in FreeMilk Mac/iPhone. Always works, needs no browser.
  //   exchange the browser page returned a Google/Apple ID token; hand it here
  //            and the gateway trades it for the account bearer server-side.
  //
  // Both end in the same sealed connection row, so the provider page does not
  // care which one was used.
  import { api } from '../../api/client'

  interface Props {
    isOpen: boolean
    onClose: () => void
    onConnected: () => void
  }
  let { isOpen, onClose, onConnected }: Props = $props()

  type Mode = 'token' | 'exchange'
  let mode = $state<Mode>('token')
  let token = $state('')
  // Plain strings, not literal unions: <select bind:value> hands back a
  // string, and a union type would make every bind a type error.
  let kind = $state('auto')
  let provider = $state('google')
  let identityToken = $state('')
  let name = $state('')
  let busy = $state(false)
  let error = $state('')
  let done = $state('')

  // Reset on every open: a half-typed token or a stale error from last time is
  // worse than an empty form.
  $effect(() => {
    if (isOpen) {
      mode = 'token'
      token = ''
      kind = 'auto'
      provider = 'google'
      identityToken = ''
      name = ''
      error = ''
      done = ''
      busy = false
    }
  })

  function handleKeyDown(event: KeyboardEvent) {
    if (event.key === 'Escape') onClose()
  }

  async function submitToken() {
    if (busy || !token.trim()) return
    busy = true
    error = ''
    try {
      const res = await api.freeMilkToken(
        token.trim(),
        kind === 'auto' ? undefined : (kind as 'account' | 'gateway-key'),
        name.trim() || undefined,
      )
      done = res.connectionId
      onConnected()
    } catch (err) {
      error = err instanceof Error ? err.message : String(err)
    } finally {
      busy = false
    }
  }

  async function submitExchange() {
    if (busy || !identityToken.trim()) return
    busy = true
    error = ''
    try {
      const res = await api.freeMilkExchange(provider as 'google' | 'apple', identityToken.trim())
      done = res.connectionId
      onConnected()
    } catch (err) {
      error = err instanceof Error ? err.message : String(err)
    } finally {
      busy = false
    }
  }
</script>

{#if isOpen}
  <div
    class="fixed inset-0 z-50 flex items-center justify-center bg-black/60 p-4"
    role="presentation"
    onclick={(e) => e.target === e.currentTarget && onClose()}
    onkeydown={handleKeyDown}
  >
    <div
      class="flex max-h-[85vh] w-full max-w-xl flex-col rounded-2xl border border-border bg-surface p-5 shadow-xl"
      role="dialog"
      aria-modal="true"
      aria-labelledby="freemilk-connect-title"
    >
      <div class="mb-4 flex items-start justify-between gap-4">
        <div>
          <h3 id="freemilk-connect-title" class="text-sm font-semibold text-text-main">
            Connect FreeMilk
          </h3>
          <p class="mt-0.5 text-xs text-text-muted">
            Add the account you already use in the FreeMilk app. FreeMilk is ad-funded with a daily
            allowance that resets at 00:00 UTC.
          </p>
        </div>
        <button
          type="button"
          onclick={onClose}
          aria-label="Close"
          class="shrink-0 rounded-md p-1 text-text-muted hover:bg-surface-2 hover:text-text-main"
        >
          <span class="material-symbols-outlined text-[20px]" aria-hidden="true">close</span>
        </button>
      </div>

      {#if error}
        <div class="mb-3 rounded-lg border border-red-500/40 bg-red-500/10 px-3 py-2 text-xs text-red-400">
          {error}
        </div>
      {/if}

      {#if done}
        <div class="mb-3 rounded-lg border border-green-500/40 bg-green-500/10 px-3 py-2 text-xs text-green-400">
          Connected as <span class="font-mono">{done}</span>.
        </div>
      {/if}

      <div class="mb-4 flex gap-1 rounded-lg border border-border-subtle bg-surface-2 p-1 text-xs">
        <button
          type="button"
          class={mode === 'token'
            ? 'flex-1 rounded-md bg-surface px-2 py-1.5 font-medium text-text-main shadow-sm'
            : 'flex-1 rounded-md px-2 py-1.5 text-text-muted'}
          onclick={() => (mode = 'token')}
        >
          Paste a token
        </button>
        <button
          type="button"
          class={mode === 'exchange'
            ? 'flex-1 rounded-md bg-surface px-2 py-1.5 font-medium text-text-main shadow-sm'
            : 'flex-1 rounded-md px-2 py-1.5 text-text-muted'}
          onclick={() => (mode = 'exchange')}
        >
          Exchange an identity token
        </button>
      </div>

      {#if mode === 'token'}
        <div class="space-y-3">
          <p class="text-xs text-text-muted">
            Open FreeMilk on your Mac or iPhone, sign in, and copy the access token (a long
            <code class="rounded bg-surface-2 px-1">a.b.c</code> value) — or a gateway API key.
          </p>
          <label class="block text-xs text-text-main">
            <span class="mb-1 block font-medium">Token</span>
            <textarea
              bind:value={token}
              rows="3"
              placeholder="eyJ… or a gateway key"
              class="w-full rounded-lg border border-border bg-surface-2 px-2 py-1.5 font-mono text-[11px] text-text-main"
            ></textarea>
          </label>
          <div class="flex flex-wrap items-center gap-3 text-xs text-text-main">
            <label class="flex items-center gap-1.5">
              <span class="text-text-muted">Kind</span>
              <select bind:value={kind} class="rounded-md border border-border bg-surface-2 px-2 py-1">
                <option value="auto">Detect</option>
                <option value="account">Account token</option>
                <option value="gateway-key">Gateway key</option>
              </select>
            </label>
            <label class="flex flex-1 items-center gap-1.5">
              <span class="text-text-muted">Name</span>
              <input
                bind:value={name}
                placeholder="optional"
                class="min-w-0 flex-1 rounded-md border border-border bg-surface-2 px-2 py-1"
              />
            </label>
          </div>
          <p class="text-[11px] text-text-muted">
            The account token drives the account API; a gateway key drives completions on
            <code class="rounded bg-surface-2 px-1">ai.milq.ai</code>.
          </p>
          <div class="flex justify-end">
            <button
              type="button"
              onclick={submitToken}
              disabled={busy || !token.trim()}
              class="rounded-lg bg-primary px-3 py-1.5 text-xs font-medium text-white hover:bg-primary-hover disabled:cursor-not-allowed disabled:opacity-50"
            >
              {busy ? 'Saving…' : 'Save token'}
            </button>
          </div>
        </div>
      {:else}
        <div class="space-y-3">
          <p class="text-xs text-text-muted">
            Paste an ID token from a Google or Apple sign-in for this FreeMilk account. The
            gateway verifies it with the provider and stores the resulting account token.
          </p>
          <label class="flex items-center gap-2 text-xs text-text-main">
            <span class="text-text-muted">Provider</span>
            <select bind:value={provider} class="rounded-md border border-border bg-surface-2 px-2 py-1">
              <option value="google">Google</option>
              <option value="apple">Apple</option>
            </select>
          </label>
          <label class="block text-xs text-text-main">
            <span class="mb-1 block font-medium">Identity token</span>
            <textarea
              bind:value={identityToken}
              rows="4"
              placeholder="eyJ…"
              class="w-full rounded-lg border border-border bg-surface-2 px-2 py-1.5 font-mono text-[11px] text-text-main"
            ></textarea>
          </label>
          <div class="flex justify-end">
            <button
              type="button"
              onclick={submitExchange}
              disabled={busy || !identityToken.trim()}
              class="rounded-lg bg-primary px-3 py-1.5 text-xs font-medium text-white hover:bg-primary-hover disabled:cursor-not-allowed disabled:opacity-50"
            >
              {busy ? 'Exchanging…' : 'Exchange and save'}
            </button>
          </div>
        </div>
      {/if}
    </div>
  </div>
{/if}
