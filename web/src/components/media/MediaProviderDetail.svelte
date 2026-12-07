<script lang="ts">
  import { onMount } from 'svelte'
  import { api, getStoredAPIKey, type APIKey, type ProviderConnection, type Settings } from '../../api/client'
  import { emailPrivacy, formatEmailLabel } from '../../lib/privacy'
  import { copyToClipboard } from '../../lib/clipboard'
  import { getModelKind, getModelsByProviderId, PROVIDER_ID_TO_ALIAS } from '../../lib/models'
  import { parseCustomModelsResponse, subscribeCustomModelsChanged } from '../../lib/customModels'
  import type { ProviderCatalogItem } from '../../lib/providers'
  import Badge from '../../lib/ui/Badge.svelte'
  import ProviderArtwork from '../providers/ProviderArtwork.svelte'
  import { pushEscapeHandler } from '../../lib/ui/escapeStack'
  import { type MediaKind, MEDIA_KIND_INFO } from './mediaTypes'
  import NoAuthProxyCard from './NoAuthProxyCard.svelte'
  import TtsExampleCard from './TtsExampleCard.svelte'
  import SttExampleCard from './SttExampleCard.svelte'

  interface Props {
    provider: ProviderCatalogItem
    kind: MediaKind
    connections?: ProviderConnection[]
    apiKeys?: APIKey[]
    settings?: Settings
    onBack: () => void
    onRefresh: () => void
  }

  let {
    provider,
    kind,
    connections = [],
    apiKeys = [],
    settings = {},
    onBack,
    onRefresh
  }: Props = $props()

  const KIND_LABELS: Record<string, string> = {
    video: 'Video',
    embedding: 'Embedding',
    tts: 'Text To Speech',
    stt: 'Speech To Text',
    image: 'Text to Image',
    systemone: 'System One',
    webSearch: 'Web Search',
    webFetch: 'Web Fetch'
  }

  const KIND_PATHS: Record<string, string> = {
    video: '/dashboard/media-providers/video',
    embedding: '/dashboard/media-providers/embedding',
    tts: '/dashboard/media-providers/tts',
    stt: '/dashboard/media-providers/stt',
    image: '/dashboard/media-providers/image',
    systemone: '/dashboard/media-providers/systemone',
    webSearch: '/dashboard/media-providers/web',
    webFetch: '/dashboard/media-providers/web'
  }

  let kindTitle = $derived(KIND_LABELS[kind] || MEDIA_KIND_INFO[kind]?.title || kind)
  let parentPath = $derived(KIND_PATHS[kind] || `/dashboard/media-providers/${kind}`)

  // treg device-code sign-in. Only treg offers it: the gateway starts the
  // handshake, shows the pairing code and the treg.to URL, then polls until the
  // person approves there. The resulting team token is stored server-side as a
  // connection — this component only ever holds the code, never a credential.
  let tregFlow = $state<{
    login_id: string
    code: string
    login_url: string
    state: 'waiting' | 'complete' | 'error'
    message: string
  } | null>(null)
  let tregPoll = $state<ReturnType<typeof setInterval> | null>(null)
  let tregName = $state('')
  let isTreg = $derived(provider.id === 'treg')

  function stopTregPolling() {
    if (tregPoll !== null) {
      clearInterval(tregPoll)
      tregPoll = null
    }
  }

  async function startTregLogin() {
    tregFlow = null
    try {
      const res = await api.startTregLogin(tregName.trim() || undefined)
      tregFlow = {
        login_id: res.login_id,
        code: res.code,
        login_url: res.login_url,
        state: 'waiting',
        message: '',
      }
      stopTregPolling()
      tregPoll = setInterval(() => void pollTreg(), Math.max(res.poll_after_s || 2, 1) * 1000)
    } catch (err) {
      tregFlow = {
        login_id: '',
        code: '',
        login_url: '',
        state: 'error',
        message: err instanceof Error ? err.message : String(err),
      }
    }
  }

  async function pollTreg() {
    const flow = tregFlow
    if (!flow || flow.state !== 'waiting') return
    try {
      const res = await api.pollTregLogin(flow.login_id)
      if (res.status === 'complete') {
        stopTregPolling()
        tregFlow = {
          ...flow,
          state: 'complete',
          message: `Added ${res.email || 'treg account'}${res.team ? ` (${res.team})` : ''}.`,
        }
        onRefresh()
      } else if (res.status === 'error') {
        stopTregPolling()
        tregFlow = { ...flow, state: 'error', message: res.message }
      }
    } catch (err) {
      // A transient poll failure is not a failed login: the code stays valid
      // until the flow expires, so the interval keeps going.
      tregFlow = { ...flow, message: err instanceof Error ? err.message : String(err) }
    }
  }


  // Strategy & Round Robin
  let isRoundRobin = $state(false)
  let stickyLimit = $state('1')

  $effect(() => {
    const strategy = settings?.providerStrategies?.[provider.id]
    isRoundRobin = strategy?.fallbackStrategy === 'round-robin'
    stickyLimit = String(strategy?.stickyRoundRobinLimit ?? 1)
  })

  async function toggleRoundRobin() {
    isRoundRobin = !isRoundRobin
    const current = settings?.providerStrategies || {}
    const updated = {
      ...current,
      [provider.id]: {
        ...(current[provider.id] || {}),
        fallbackStrategy: isRoundRobin ? 'round-robin' : 'priority',
        stickyRoundRobinLimit: Number(stickyLimit) || 1
      }
    }
    try {
      await api.updateSettings({ providerStrategies: updated })
      onRefresh()
    } catch (e) {
      console.error('Failed to toggle round robin', e)
    }
  }

  async function handleStickyLimitChange() {
    if (!isRoundRobin) return
    const current = settings?.providerStrategies || {}
    const updated = {
      ...current,
      [provider.id]: {
        ...(current[provider.id] || {}),
        fallbackStrategy: 'round-robin',
        stickyRoundRobinLimit: Number(stickyLimit) || 1
      }
    }
    try {
      await api.updateSettings({ providerStrategies: updated })
      onRefresh()
    } catch (e) {
      console.error('Failed to update sticky limit', e)
    }
  }

  // Connections state
  let providerConns = $derived(connections.filter((c) => c.provider === provider.id))
  let showAddConnModal = $state(false)
  $effect(() => {
    if (!showAddConnModal) {
      stopTregPolling()
      tregFlow = null
      tregName = ''
    }
    return () => stopTregPolling()
  })
  // Escape on the shared stack, so a dialog opened over this one closes first.
  $effect(() => {
    if (!showAddConnModal) return
    return pushEscapeHandler(() => (showAddConnModal = false))
  })
  let newConnKey = $state('')
  let newConnName = $state('')
  let newConnError = $state('')
  let isSavingConn = $state(false)

  let editingConn = $state<ProviderConnection | null>(null)
  let editConnName = $state('')
  let isEditingActive = $state(true)
  // Non-null while a reorder request is in flight.
  let reorderingConnId = $state<string | null>(null)

  // The server's own verdict for this row. testStatus alone says "was this key
  // ever rejected", not "can it serve right now": a spent balance keeps
  // testStatus=active and parks the account, which is exactly the "saldo habis
  // tapi masih nyantol" case. Prefer effectiveStatus and fall back to
  // testStatus for older servers.
  function connState(conn: ProviderConnection): {
    label: string
    cls: string
    detail: string
    needsAction: boolean
  } {
    const status = (conn.effectiveStatus || conn.testStatus || '').toLowerCase()
    const lastError = conn.lastError || ''
    if (status === 'quota_exhausted') {
      return {
        label: 'saldo habis',
        cls: 'bg-red-500/10 text-red-500 border-red-500/30',
        detail: lastError || 'Credit or balance is spent — top up in treg.to, or delete this account.',
        needsAction: true,
      }
    }
    if (status === 'rate_limited') {
      return {
        label: 'cooldown',
        cls: 'bg-amber-500/10 text-amber-600 dark:text-amber-400 border-amber-500/30',
        detail: lastError || 'Temporarily throttled; it retries on its own.',
        needsAction: false,
      }
    }
    if (status === 'error' || status === 'expired' || status === 'unavailable' || status === 'reauth_required') {
      return {
        label: status === 'expired' ? 'expired' : 'error',
        cls: 'bg-red-500/10 text-red-500 border-red-500/30',
        detail: lastError || 'This account is not serving.',
        needsAction: true,
      }
    }
    if (status === 'disabled' || conn.isActive !== 1) {
      return { label: 'disabled', cls: 'bg-surface-2 text-text-muted border-border', detail: '', needsAction: false }
    }
    return { label: 'ok', cls: 'bg-emerald-500/10 text-emerald-600 dark:text-emerald-400 border-emerald-500/20', detail: '', needsAction: false }
  }

  function isConnKindActive(conn: ProviderConnection): boolean {
    if (conn.isActive !== 1) return false
    if (conn.mediaEnabled === false || conn.isMediaActive === false) return false
    const psd = (conn.providerSpecificData || {}) as Record<string, any>
    if (psd.mediaEnabled === false || psd.isMediaActive === false) return false
    const disabled = (Array.isArray(psd.disabledKinds) ? psd.disabledKinds : (conn.disabledKinds || [])) as string[]
    return !disabled.includes(kind) && !disabled.includes('media')
  }

  async function handleToggleConnActive(conn: ProviderConnection) {
    if (conn.isActive !== 1) {
      // Locked: connection was disabled globally on Providers page
      return
    }
    const currentActive = isConnKindActive(conn)
    const psd = (conn.providerSpecificData || {}) as Record<string, any>
    const currentDisabled = (Array.isArray(psd.disabledKinds) ? [...psd.disabledKinds] : [...(conn.disabledKinds || [])]) as string[]
    const nextDisabled = currentActive
      ? Array.from(new Set([...currentDisabled, kind]))
      : currentDisabled.filter((k) => k !== kind)
    try {
      await api.updateConnection(conn.id, {
        providerSpecificData: {
          ...psd,
          disabledKinds: nextDisabled
        }
      })
      onRefresh()
    } catch (e) {
      console.error('Failed to toggle connection media active', e)
    }
  }

  async function handleDeleteConn(id: string) {
    if (!confirm('Are you sure you want to delete this connection?')) return
    try {
      await api.deleteConnection(id)
      onRefresh()
    } catch (e) {
      console.error('Failed to delete connection', e)
    }
  }

  // Single server-side transactional call instead of two independent PUTs:
  // a partial failure between those two writes left two rows sharing a
  // priority, and a stable sort over tied priorities made every later click a
  // literal no-op. The in-flight flag also stops a second click from firing a
  // swap computed from the same stale list.
  async function handleMovePriority(idx: number, delta: -1 | 1) {
    const conn = providerConns[idx]
    if (!conn || reorderingConnId) return
    const target = providerConns[idx + delta]
    if (!target) return
    reorderingConnId = conn.id
    try {
      await api.reorderConnection(conn.id, delta < 0 ? 'up' : 'down')
      onRefresh()
    } catch (e) {
      alert(`Reorder failed: ${e instanceof Error ? e.message : String(e)}`)
    } finally {
      reorderingConnId = null
    }
  }

  async function handleSaveNewConnection() {
    if (!newConnKey.trim()) {
      newConnError = 'API Key is required.'
      return
    }
    isSavingConn = true
    newConnError = ''
    try {
      await api.createConnection({
        provider: provider.id,
        authType: 'apikey',
        apiKey: newConnKey.trim(),
        name: newConnName.trim() || undefined,
      })
      showAddConnModal = false
      newConnKey = ''
      newConnName = ''
      onRefresh()
    } catch (err) {
      newConnError = err instanceof Error ? err.message : String(err)
    } finally {
      isSavingConn = false
    }
  }

  function handleOpenEditConn(conn: ProviderConnection) {
    editingConn = conn
    editConnName = formatEmailLabel(conn.displayName || conn.name, $emailPrivacy) || ''
    isEditingActive = conn.isActive === 1
  }

  async function handleSaveEditedConn() {
    if (!editingConn) return
    try {
      const payload: { name?: string; isActive?: number } = {
        isActive: isEditingActive ? 1 : 0
      }
      const trimmed = editConnName.trim()
      const original = (editingConn.displayName || editingConn.name || '').trim()
      const masked = formatEmailLabel(original, $emailPrivacy).trim()
      if (trimmed !== original && trimmed !== masked) {
        payload.name = trimmed || undefined
      }
      await api.updateConnection(editingConn.id, payload)
      editingConn = null
      onRefresh()
    } catch (err) {
      alert(`Save failed: ${err instanceof Error ? err.message : String(err)}`)
    }
  }

  // Models state — upstream parity (ModelsCard kindFilter): builtin filtered by
  // kind + custom models for this provider+kind (providerAlias match, builtin dedupe).
  let customKindModels = $state<Array<{ id: string; name?: string }>>([])
  let rawModels = $derived(getModelsByProviderId(provider.id))
  // The id /v1/models/web publishes for this provider's lane. A web provider
  // has no chat catalogue (PROVIDER_MODELS carries none for it), so
  // mediaModels is empty and every consumer that fell back to the bare
  // provider id sent "treg" — an id the server publishes as "treg/search" and
  // "treg/fetch". Status checks and snippets have to agree with the listing.
  const webSeat = $derived(
    kind === 'webSearch' ? 'search' : kind === 'webFetch' ? 'fetch' : ''
  )
  function webModelId(): string {
    const alias = provider.alias || provider.id
    return webSeat ? `${alias}/${webSeat}` : alias
  }

  let mediaModels = $derived.by(() => {
    const builtin = rawModels.filter((m) => getModelKind(m) === kind)
    const seen = new Set(builtin.map((m) => m.id))
    const models = [...builtin, ...customKindModels.filter((m) => m.id && !seen.has(m.id))]
    // A web provider publishes no chat catalogue, so its lane id comes from
    // the provider itself: "treg/search" or "treg/fetch", exactly what
    // /v1/models/web lists. Without this the model picker is empty and every
    // fallback in this view degrades to the bare provider id.
    if (models.length === 0 && webSeat) {
      models.push({ id: `${provider.alias || provider.id}/${webSeat}` } as any)
    }
    return models
  })
  let selectedModelId = $state('')
  let selectedModelObj = $derived(mediaModels.find((m: any) => m.id === selectedModelId) ?? null)

  // Custom media models — upstream SttExampleCard parity: (d.models || [])
  // filtered by kind + providerAlias (alias or id), reload on focus/changed.
  // $effect tracks provider.id/kind so navigation between providers reloads.
  $effect(() => {
    const pid = provider.id
    const k = kind
    const storageAlias = provider.alias || PROVIDER_ID_TO_ALIAS[pid] || pid
    const loadCustom = () => {
      api.getCustomModels?.().then((d: any) => {
        customKindModels = parseCustomModelsResponse(d).filter(
          (m: any) => getModelKind(m) === k && (m.providerAlias === storageAlias || m.providerAlias === pid)
        )
      }).catch(() => {})
    }
    loadCustom()
    const unsub = subscribeCustomModelsChanged(loadCustom)
    return unsub
  })
  let selectedVoice = $state('alloy')
  let ttsResponseFormat = $state('json')
  let sttResponseFormat = $state('json')
  let copiedModelId = $state<string | null>(null)
  let testingModelId = $state<string | null>(null)
  let modelTestResults = $state<Record<string, { ok: boolean; error?: string; note?: string; latency?: number }>>({})

  $effect(() => {
    if (mediaModels.length > 0 && !selectedModelId) {
      selectedModelId = mediaModels[0].id
    }
  })

  function resolveQualifiedModel(rawModelId: string): string {
    const p = provider.alias || provider.id
    if (!rawModelId) return p
    if (rawModelId.startsWith(`${provider.id}/`) || (provider.alias && rawModelId.startsWith(`${provider.alias}/`))) {
      return rawModelId
    }
    return `${p}/${rawModelId}`
  }

  function handleCopyModel(id: string) {
    const full = resolveQualifiedModel(id)
    copyToClipboard(full)
    copiedModelId = id
    setTimeout(() => { copiedModelId = null }, 2000)
  }

  async function handleTestModel(modelId: string) {
    const full = resolveQualifiedModel(modelId)
    testingModelId = modelId
    const start = performance.now()
    try {
      // The kind picks the endpoint the probe travels on, exactly like the Run
      // button below it — probing a System One model through chat completions
      // is what made this button fail while the button beside it worked.
      const res = await api.testModel(full, kind)
      modelTestResults[modelId] = {
        ok: res.ok,
        error: res.error,
        note: res.note,
        latency: res.latencyMs ?? Math.round(performance.now() - start),
      }
    } catch (err) {
      modelTestResults[modelId] = { ok: false, error: err instanceof Error ? err.message : 'Error', latency: Math.round(performance.now() - start) }
    } finally {
      testingModelId = null
    }
  }

  // Per-account real-time test. Each row gets its own state so testing account
  // two does not clear account one's verdict, and the probe is pinned to that
  // row's connection: "the provider answers" is not the question an operator
  // asks when one account looks wrong.
  let connTestResults = $state<
    Record<string, { state: 'running' | 'ok' | 'fail'; message?: string; latency?: number }>
  >({})

  async function testConnectionAccount(conn: ProviderConnection) {
    const id = conn.id
    connTestResults[id] = { state: 'running' }
    const start = performance.now()
    try {
      const res = await api.testModel(webModelId(), kind, id)
      connTestResults[id] = {
        state: res.ok ? 'ok' : 'fail',
        message: res.ok ? res.note || undefined : res.error || 'Failed',
        latency: res.latencyMs ?? Math.round(performance.now() - start),
      }
      onRefresh()
    } catch (err) {
      connTestResults[id] = {
        state: 'fail',
        message: err instanceof Error ? err.message : String(err),
        latency: Math.round(performance.now() - start),
      }
    }
  }

  // Config attributes
  const FIELD_SCHEMA: Record<string, { label: string; format: (v: any) => string; isLink?: boolean; mono?: boolean }> = {
    mode: { label: 'Mode', format: (v) => v },
    defaultModel: { label: 'Model', format: (v) => v, mono: true },
    baseUrl: { label: 'Endpoint', format: (v) => v, isLink: true, mono: true },
    costPerQuery: { label: 'Cost / call', format: (v) => v === 0 ? 'Free' : `$${Number(v).toFixed(4)}` },
    pricingUrl: { label: 'Pricing', format: () => 'View pricing', isLink: true },
    freeTier: { label: 'Free tier', format: (v) => v },
    freeMonthlyQuota: { label: 'Free quota', format: (v) => v === 0 ? '—' : v >= 999999 ? 'Unlimited' : `${Number(v).toLocaleString()} / mo` },
    searchTypes: { label: 'Types', format: (v) => Array.isArray(v) ? v.join(', ') : String(v) },
    formats: { label: 'Formats', format: (v) => Array.isArray(v) ? v.join(', ') : String(v) },
    maxMaxResults: { label: 'Max results', format: (v) => String(v) },
    maxCharacters: { label: 'Max chars', format: (v) => Number(v).toLocaleString() },
  }

  let effectiveConfig = $derived.by(() => {
    if (kind === 'webFetch') {
      return (provider as any).fetchConfig || null
    }
    if (kind === 'tts') {
      return (provider as any).ttsConfig || null
    }
    if (kind === 'stt') {
      return (provider as any).sttConfig || null
    }
    if (kind === 'embedding') {
      return (provider as any).embeddingConfig || null
    }
    if (kind === 'systemone') {
      return (provider as any).systemoneConfig || null
    }
    if (kind === 'webSearch') {
      if ((provider as any).searchConfig) {
        return (provider as any).searchConfig
      }
      if ((provider as any).searchViaChat) {
        const svc = (provider as any).searchViaChat
        return {
          mode: 'chat-completions',
          defaultModel: svc.defaultModel,
          pricingUrl: svc.pricingUrl,
          freeTier: svc.freeTier,
        }
      }
      return { mode: 'chat-completions', defaultModel: mediaModels[0]?.id || provider.alias || provider.id }
    }
    if (kind === 'video' || kind === 'image') {
      return { mode: 'chat-completions', defaultModel: mediaModels[0]?.id || provider.alias || provider.id }
    }
    return null
  })

  let configRows = $derived.by(() => {
    if (!effectiveConfig) return []
    return Object.entries(FIELD_SCHEMA)
      .filter(([key]) => effectiveConfig[key] !== undefined && effectiveConfig[key] !== null && effectiveConfig[key] !== '')
      .map(([key, schema]) => ({
        key,
        label: schema.label,
        value: schema.format(effectiveConfig[key]),
        isLink: schema.isLink,
        mono: schema.mono,
        raw: effectiveConfig[key],
      }))
  })

  // Example inputs & runner
  let activeApiKey = $state('')
  let selectedConnId = $state('')
  let exampleInput = $state('')
  let exampleQuestion = $state('Does this request require urgent attention?')
  let searchType = $state('web')
  let maxResults = $state(5)
  let country = $state('')
  let language = $state('')
  let fetchFormat = $state('markdown')
  let fetchMaxChars = $state(0)
  let copiedCurl = $state(false)
  let isTestingExample = $state(false)
  let exampleResponse = $state<string | null>(null)
  let exampleLatency = $state<number | null>(null)

  $effect(() => {
    if (kind === 'video') {
      exampleInput = 'A serene lake at sunset'
    } else if (kind === 'image') {
      exampleInput = 'A cute cat wearing a hat'
    } else if (kind === 'tts') {
      exampleInput = 'Hello, this is a text to speech test.'
    } else if (kind === 'stt') {
      exampleInput = 'audio.mp3'
    } else if (kind === 'embedding') {
      exampleInput = 'The quick brown fox jumps over the lazy dog'
    } else if (kind === 'systemone') {
      exampleInput = 'My payments have failed for three days and I am losing sales. Please help now.'
    } else if (kind === 'webSearch') {
      exampleInput = 'What is the latest news about AI?'
    } else {
      exampleInput = 'https://example.com'
    }
  })

  // Which stored key this card's snippets should use.
  //
  // The old rule took the first active key, which is fine until that key's
  // allowlist excludes the model this card asks for: every snippet then fails
  // with `403 ... not allowed to use model "treg/search"` even though another
  // key on the same install is allowed to call it. Pick a key that actually
  // admits the model this card is about, preferring an unrestricted one.
  //
  // The allowlist travels on the key list (`access`), so this costs no extra
  // request. A key whose access is unknown is treated as a candidate rather
  // than excluded — the gate is still the authority, and hiding a usable key
  // would be worse than a snippet that fails on a policy the dashboard could
  // not read.
  function keyAdmitsModel(k: APIKey, model: string): boolean {
    if (!k.access || k.access.restricted !== true) return true
    const allow = k.access.allow ?? []
    if (allow.length === 0) return false
    const base = model.toLowerCase()
    const provider = (provider.alias || provider.id).toLowerCase()
    return allow.some((pattern) => {
      const p = pattern.trim().toLowerCase()
      if (!p || p.startsWith('!') || p.startsWith('-')) return false
      if (p === '*') return true
      if (!p.includes('*')) {
        if (p === base) return true
        // Mirror the server's lane rule: a bare provider entry covers its web
        // lane ids (`treg` admits `treg/search`), because that is the only id
        // /v1/models/web publishes for a web provider. Limited to the lane seats
        // the gate recognises, and never applied to a chat model: an entry of
        // "openai" must not widen into "openai/gpt-4o".
        if (p !== provider) return false
        const seat = base.startsWith(p + '/') ? base.slice(p.length + 1) : ''
        return seat === 'search' || seat === 'fetch' || seat === 'scrape'
      }
      // Mirror the server's glob (cross-segment), so the pick here and the
      // gate there cannot disagree about an obvious pattern.
      const rx = new RegExp('^' + p.split('*').map((part) => part.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')).join('.*') + '$')
      return rx.test(base) || rx.test(provider)
    })
  }

  let modelKeyId = $state('')
  let modelKeyHint = $state('')
  // The operator may pick a key by hand; this flag stops the automatic pick
  // from overwriting that choice on the next reactive pass.
  let keyPickedByHand = $state(false)

  function pickKeyById(id: string) {
    const k = (apiKeys ?? []).find((key) => key.id === id)
    if (!k?.key) return
    activeApiKey = k.key
    modelKeyId = k.id
    keyPickedByHand = true
    modelKeyHint = keyAdmitsModel(k, webModelId())
      ? `Using "${k.name || k.id}" (chosen).`
      : `"${k.name || k.id}" does not allow "${webModelId()}" — the request will be refused until you add it to that key's Model access.`
  }

  $effect(() => {
    const model = webModelId()
    const keys = apiKeys ?? []
    if (keys.length === 0) return
    if (keyPickedByHand) return

    // Prefer a key that actually admits the model. "Alive" is not the only
    // test: an unrestricted key, or one whose allowlist was never read, is a
    // candidate; a restricted key must admit the lane id. Among candidates the
    // most recently used one wins, because that is the key this install is
    // actually spending, not the oldest row in the table.
    const usable = keys
      .filter((k) => k.isActive === 1 && k.key && keyAdmitsModel(k, model))
      .sort((a, b) => (b.lastUsedAt ?? '').localeCompare(a.lastUsedAt ?? '') || (b.usedCount ?? 0) - (a.usedCount ?? 0))
    const chosen = usable[0]
    if (chosen?.key) {
      activeApiKey = chosen.key
      modelKeyId = chosen.id
      modelKeyHint = usable.length > 1 ? `${usable.length} keys allow this model; using "${chosen.name || chosen.id}".` : ''
      return
    }
    // Nothing admits it: keep a usable key so the snippet still runs and the
    // server can name the policy, and say why the choice is not a match.
    const fallback = keys.find((k) => k.isActive === 1 && k.key)
    if (fallback?.key) {
      activeApiKey = fallback.key
      modelKeyId = fallback.id
    }
    modelKeyHint = `No stored key allows "${model}". Add it to a key's Model access, or use a key without a restricted allowlist.`
  })

  onMount(() => {
    const stored = getStoredAPIKey()
    if (stored) activeApiKey = stored
  })

  let exampleEndpoint = $derived.by(() => {
    const origin = typeof window !== 'undefined' ? window.location.origin : 'http://localhost:20130'
    if (kind === 'video') return `${origin}/v1/videos/generations`
    if (kind === 'image') return `${origin}/v1/images/generations`
    if (kind === 'tts') return `${origin}/v1/audio/speech`
    if (kind === 'stt') return `${origin}/v1/audio/transcriptions`
    if (kind === 'embedding') return `${origin}/v1/embeddings`
    if (kind === 'systemone') return `${origin}/v1/systemone`
    if (kind === 'webSearch') return `${origin}/v1/search`
    return `${origin}/v1/web/fetch`
  })

  let exampleCurl = $derived.by(() => {
    const origin = typeof window !== 'undefined' ? window.location.origin : 'http://localhost:20130'
    const key = activeApiKey || 'YOUR_KEY'
    const defaultModel = selectedModelId || mediaModels[0]?.id || ''
    const qualifiedModel = resolveQualifiedModel(defaultModel)

    if (kind === 'video') {
      return `curl -X POST ${origin}/v1/videos/generations \\\n  -H "Content-Type: application/json" \\\n  -H "Authorization: Bearer ${key}" \\\n  -d '{"model":"${qualifiedModel}","prompt":"${exampleInput || 'A serene lake at sunset'}"}'`
    }
    if (kind === 'image') {
      return `curl -X POST ${origin}/v1/images/generations \\\n  -H "Content-Type: application/json" \\\n  -H "Authorization: Bearer ${key}" \\\n  -d '{"model":"${qualifiedModel}","prompt":"${exampleInput || 'A cute cat wearing a hat'}","n":1,"size":"auto","quality":"auto","background":"auto","image_detail":"high","output_format":"png"}'`
    }
    if (kind === 'embedding') {
      return `curl -X POST ${origin}/v1/embeddings \\\n  -H "Content-Type: application/json" \\\n  -H "Authorization: Bearer ${key}" \\\n  -d '{"model":"${qualifiedModel}","input":"${exampleInput || 'The quick brown fox jumps over the lazy dog'}"}'`
    }
    if (kind === 'tts') {
      return `curl -X POST ${origin}/v1/audio/speech \\\n  -H "Content-Type: application/json" \\\n  -H "Authorization: Bearer ${key}" \\\n  -d '{"model":"${qualifiedModel}/${selectedVoice || 'alloy'}","input":"${exampleInput || 'Hello, this is a text to speech test.'}"}' \\\n  --output speech.mp3`
    }
    if (kind === 'stt') {
      return `curl -X POST ${origin}/v1/audio/transcriptions \\\n  -H "Authorization: Bearer ${key}" \\\n  -F "file=@${exampleInput || 'audio.mp3'}" \\\n  -F "model=${qualifiedModel}" \\\n  -F "response_format=${sttResponseFormat}"`
    }
    if (kind === 'systemone') {
      if ((selectedModelObj as any)?.payloadShape === 'fields') {
        return `curl -X POST ${origin}/v1/systemone \\\n  -H "Content-Type: application/json" \\\n  -H "Authorization: Bearer ${key}" \\\n  -d '{"model":"${qualifiedModel}","state":"${exampleInput}","fields":{"probe":{"type":"text","instructions":"${exampleQuestion}"}}}'`
      }
      return `curl -X POST ${origin}/v1/systemone \\\n  -H "Content-Type: application/json" \\\n  -H "Authorization: Bearer ${key}" \\\n  -d '{"model":"${qualifiedModel}","state":"${exampleInput}","questions":{"is_urgent":{"type":"noul","instructions":"${exampleQuestion}"}}}'`
    }
    if (kind === 'webSearch') {
      const extra: Record<string, any> = {
        search_type: searchType,
        max_results: maxResults,
      }
      if (country.trim()) extra.country = country.trim()
      if (language.trim()) extra.language = language.trim()
      const reqObj = {
        model: webModelId(),
        query: exampleInput,
        ...extra,
      }
      return `curl -X POST ${origin}/v1/search \\\n  -H "Content-Type: application/json" \\\n  -H "Authorization: Bearer ${key}" \\\n  -d '${JSON.stringify(reqObj)}'`
    }
    if (kind === 'webFetch') {
      const reqObj: Record<string, any> = {
        model: webModelId(),
        url: exampleInput,
        format: fetchFormat,
      }
      if (fetchMaxChars > 0) reqObj.max_characters = fetchMaxChars
      return `curl -X POST ${origin}/v1/web/fetch \\\n  -H "Content-Type: application/json" \\\n  -H "Authorization: Bearer ${key}" \\\n  -d '${JSON.stringify(reqObj)}'`
    }
    return ''
  })

  let defaultResponse = $derived.by(() => {
    if (kind === 'video') return `{\n  "data": [\n    { "url": "https://..." }\n  ]\n}`
    if (kind === 'image') return `{\n  "data": [\n    { "url": "https://...", "b64_json": "..." }\n  ]\n}`
    if (kind === 'tts') return `// Audio generated (binary MP3)\n// Or response_format=json:\n{\n  "format": "mp3",\n  "audio": "//NExAANa..."\n}`
    if (kind === 'stt') return `{\n  "text": "Hello world..."\n}`
    if (kind === 'embedding') return `{\n  "object": "list",\n  "data": [{\n    "object": "embedding",\n    "index": 0,\n    "embedding": [0.002301, -0.019212, 0.004815, ...]\n  }],\n  "model": "${selectedModelId || 'default'}",\n  "usage": { "prompt_tokens": 9, "total_tokens": 9 }\n}`
    if (kind === 'systemone') return `{\n  "model": "${selectedModelId || 'jev-1.13'}",\n  "answers": {\n    "is_urgent": { "type": "noul", "noul": 0.99 }\n  },\n  "usage": { "input_tokens": 312, "output_tokens": 48 }\n}`
    if (kind === 'webSearch') return `{\n  "results": [\n    { "title": "Example Domain", "url": "https://example.com", "snippet": "Hello world..." }\n  ]\n}`
    return `{\n  "title": "Example Domain",\n  "text": "Hello world..."\n}`
  })

  function copyCurl() {
    copyToClipboard(exampleCurl)
    copiedCurl = true
    setTimeout(() => { copiedCurl = false }, 2000)
  }

  async function handleTestExample() {
    isTestingExample = true
    exampleResponse = null
    const start = performance.now()
    try {
      const defaultModel = selectedModelId || mediaModels[0]?.id || ''
      const qualifiedModel = resolveQualifiedModel(defaultModel)

      const headers: Record<string, string> = {}
      if (activeApiKey) headers['Authorization'] = `Bearer ${activeApiKey}`
      if (selectedConnId) {
        headers['x-connection-id'] = selectedConnId
        headers['x-provider-connection-id'] = selectedConnId
      }

      let res: Response | undefined = undefined
      if (kind === 'video') {
        headers['Content-Type'] = 'application/json'
        res = await fetch('/v1/videos/generations', {
          method: 'POST',
          headers,
          body: JSON.stringify({ model: qualifiedModel, prompt: exampleInput })
        })
      } else if (kind === 'image') {
        headers['Content-Type'] = 'application/json'
        res = await fetch('/v1/images/generations', {
          method: 'POST',
          headers,
          body: JSON.stringify({ model: qualifiedModel, prompt: exampleInput, n: 1, size: 'auto', quality: 'auto', background: 'auto', image_detail: 'high', output_format: 'png' })
        })
      } else if (kind === 'tts') {
        headers['Content-Type'] = 'application/json'
        res = await fetch(`/v1/audio/speech?response_format=${ttsResponseFormat || 'json'}`, {
          method: 'POST',
          headers,
          body: JSON.stringify({
            model: `${qualifiedModel}/${selectedVoice || 'alloy'}`,
            input: exampleInput,
            voice: selectedVoice || 'alloy',
            response_format: ttsResponseFormat || 'json'
          })
        })
      } else if (kind === 'stt') {
        const formData = new FormData()
        formData.append('model', qualifiedModel)
        formData.append('response_format', sttResponseFormat || 'json')
        const dummyBlob = new Blob(['ID3...'], { type: 'audio/mp3' })
        formData.append('file', dummyBlob, exampleInput || 'audio.mp3')
        res = await fetch('/v1/audio/transcriptions', {
          method: 'POST',
          headers,
          body: formData
        })
      } else if (kind === 'embedding') {
        headers['Content-Type'] = 'application/json'
        res = await fetch('/v1/embeddings', {
          method: 'POST',
          headers,
          body: JSON.stringify({ model: qualifiedModel, input: exampleInput })
        })
      } else if (kind === 'systemone') {
        headers['Content-Type'] = 'application/json'
        const systemoneBody = (selectedModelObj as any)?.payloadShape === 'fields'
          ? { model: qualifiedModel, state: exampleInput, fields: { probe: { type: 'text', instructions: exampleQuestion } } }
          : { model: qualifiedModel, state: exampleInput, questions: { is_urgent: { type: 'noul', instructions: exampleQuestion } } }
        res = await fetch('/v1/systemone', {
          method: 'POST',
          headers,
          body: JSON.stringify(systemoneBody)
        })
      } else if (kind === 'webSearch') {
        headers['Content-Type'] = 'application/json'
        const extra: Record<string, any> = {
          search_type: searchType,
          max_results: maxResults,
        }
        if (country.trim()) extra.country = country.trim()
        if (language.trim()) extra.language = language.trim()
        res = await fetch('/v1/search', {
          method: 'POST',
          headers,
          body: JSON.stringify({
            model: webModelId(),
            query: exampleInput,
            ...extra,
          }),
        })
      } else if (kind === 'webFetch') {
        headers['Content-Type'] = 'application/json'
        const reqObj: Record<string, any> = {
          model: webModelId(),
          url: exampleInput,
          format: fetchFormat,
        }
        if (fetchMaxChars > 0) reqObj.max_characters = fetchMaxChars
        res = await fetch('/v1/web/fetch', {
          method: 'POST',
          headers,
          body: JSON.stringify(reqObj),
        })
      }

      if (!res) return
      exampleLatency = Math.round(performance.now() - start)
      const cType = res.headers.get('content-type') || ''
      if (cType.includes('application/json')) {
        const json = await res.json()
        exampleResponse = JSON.stringify(json, null, 2)
      } else if (cType.includes('audio/') || cType.includes('octet-stream')) {
        const blob = await res.blob()
        exampleResponse = `// Received audio binary: ${blob.type || 'audio/mp3'} (${blob.size} bytes)`
      } else {
        const txt = await res.text()
        exampleResponse = txt || `Status: ${res.status} ${res.statusText}`
      }
    } catch (err) {
      exampleResponse = `Error: ${err instanceof Error ? err.message : String(err)}`
      exampleLatency = Math.round(performance.now() - start)
    } finally {
      isTestingExample = false
    }
  }

</script>

<div class="flex flex-col gap-8 animate-fade-in max-w-7xl mx-auto">
  <!-- 1. Header (Back button, Provider Avatar, Name, Get Key, Service Badges) -->
  <div>
    <a
      class="inline-flex items-center gap-1 text-sm text-text-muted hover:text-primary transition-colors mb-4 cursor-pointer"
      href={parentPath}
      onclick={(e) => { e.preventDefault(); onBack() }}
    >
      <span class="material-symbols-outlined text-lg">arrow_back</span>
      {kindTitle}
    </a>
    <div class="flex flex-col gap-3 sm:flex-row sm:items-center sm:gap-4">
      <div
        class="size-12 rounded-lg flex items-center justify-center shrink-0 border border-border/40 overflow-hidden"
        style="background-color: {provider.color ? provider.color + '15' : '#88888815'}"
      >
        <ProviderArtwork
          id={provider.id}
          alt={provider.name}
          class="object-contain size-8 rounded text-sm leading-none font-semibold"
        />
      </div>
      <div class="min-w-0 flex-1">
        <div class="flex items-center gap-3">
          <h1 class="text-2xl sm:text-3xl font-semibold tracking-tight text-text-main">{provider.name}</h1>
          {#if provider.notice?.apiKeyUrl || provider.website}
            <a
              href={provider.notice?.apiKeyUrl || provider.website}
              target="_blank"
              rel="noopener noreferrer"
              class="text-xs text-primary hover:underline inline-flex items-center gap-1"
            >
              <span class="material-symbols-outlined text-sm">open_in_new</span>
              Get API Key
            </a>
          {/if}
          <!-- Media tabs never mount the Providers view, so without a toggle
               here the masking applied elsewhere is unreachable from the
               seven tabs that mount this component. -->
          <button
            type="button"
            onclick={() => emailPrivacy.toggle()}
            aria-pressed={$emailPrivacy}
            class="ml-auto flex h-8 shrink-0 items-center gap-1 rounded-lg border px-2 text-xs transition-colors cursor-pointer {$emailPrivacy
              ? 'border-brand-500/40 bg-brand-500/10 text-brand-500 font-medium'
              : 'border-border-subtle bg-surface text-text-muted hover:text-text-main hover:bg-surface-2'}"
            title={$emailPrivacy ? 'Show full email' : 'Mask / hide email'}
          >
            <span class="material-symbols-outlined text-[16px]">{$emailPrivacy ? 'visibility_off' : 'visibility'}</span>
            <span class="hidden sm:inline">{$emailPrivacy ? 'Email Masked' : 'Mask Email'}</span>
          </button>
        </div>
        <div class="flex items-center gap-1.5 mt-1 flex-wrap">
          {#each provider.serviceKinds || [] as sk}
            <Badge tone={sk.toLowerCase() === kind.toLowerCase() ? 'primary' : 'default'} size="sm">
              {sk.toUpperCase()}
            </Badge>
          {/each}
        </div>
      </div>
    </div>
  </div>

  <!-- 2. Notice Banner (Free tier / sign up) -->
  {#if provider.notice?.text}
    <div class="flex flex-col gap-2 rounded-lg border border-blue-500/30 bg-blue-500/10 px-3 py-2 sm:flex-row sm:items-center">
      <span class="material-symbols-outlined text-[16px] text-blue-500 shrink-0">info</span>
      <p class="min-w-0 flex-1 text-xs leading-relaxed text-blue-600 dark:text-blue-400">{provider.notice.text}</p>
      {#if provider.notice.apiKeyUrl}
        <a
          href={provider.notice.apiKeyUrl}
          target="_blank"
          rel="noopener noreferrer"
          class="inline-flex justify-center rounded bg-blue-500 px-2 py-1 text-xs font-medium text-white transition-colors hover:bg-blue-600 sm:py-0.5"
        >
          Get API Key →
        </a>
      {/if}
    </div>
  {/if}

  <!-- 3. Connections Card / NoAuthProxyCard -->
  {#if provider.noAuth}
    <NoAuthProxyCard providerId={provider.id} />
  {:else}
    <div class="bg-surface border border-border-subtle rounded-[14px] shadow-[var(--shadow-soft)] p-6">
      <div class="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between mb-4">
        <h2 class="text-lg font-semibold text-text-main">Connections</h2>
        <div class="flex flex-wrap items-center gap-2">
          <span class="text-xs text-text-muted font-medium">Round Robin</span>
          <div class="flex items-center gap-3">
            <button
              type="button"
              role="switch"
              aria-checked={isRoundRobin}
              onclick={toggleRoundRobin}
              class="relative inline-flex shrink-0 cursor-pointer rounded-full transition-colors duration-200 ease-in-out focus:outline-none focus:ring-2 focus:ring-brand-500/30 {isRoundRobin ? 'bg-brand-500' : 'bg-surface-3'} w-11 h-6"
            >
              <span class="pointer-events-none inline-block rounded-full bg-white shadow-sm transform transition duration-200 ease-in-out {isRoundRobin ? 'translate-x-5' : 'translate-x-0.5'} size-5 mt-0.5"></span>
            </button>
          </div>
          {#if isRoundRobin}
            <div class="flex flex-wrap items-center gap-1.5 ml-2">
              <span class="text-xs text-text-muted">Sticky:</span>
              <input
                type="number"
                min="1"
                bind:value={stickyLimit}
                onchange={handleStickyLimitChange}
                class="w-16 px-2 py-1 text-xs border border-border rounded-md bg-background text-text-main focus:outline-none focus:border-brand-500"
              />
            </div>
          {/if}
        </div>
      </div>

      {#if providerConns.length === 0}
        <div class="flex flex-col items-center justify-center py-8 border border-dashed border-border rounded-xl text-text-muted text-xs gap-2">
          <span>No connections yet for {provider.name}.</span>
          <button
            type="button"
            onclick={() => (showAddConnModal = true)}
            class="inline-flex items-center gap-1 px-3 py-1.5 rounded-lg bg-primary text-white font-medium hover:bg-primary/90 transition-colors cursor-pointer"
          >
            <span class="material-symbols-outlined text-sm">add</span>
            Add Connection
          </button>
        </div>
      {:else}
        <div class="flex flex-col gap-2">
          {#each providerConns as conn, idx (conn.id)}
            {@const isLocked = conn.isActive !== 1}
            {@const isKindActive = isConnKindActive(conn)}
            {@const state = connState(conn)}
            <div class="flex flex-col gap-2 p-3 rounded-lg border bg-sidebar/50 {state.needsAction ? 'border-red-500/30' : 'border-border'}">
              <div class="flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between">
              <div class="flex items-center gap-2 min-w-0">
                <div class="flex flex-col items-center gap-0.5 shrink-0">
                  <button
                    type="button"
                    disabled={idx === 0 || !!reorderingConnId}
                    onclick={() => handleMovePriority(idx, -1)}
                    class="p-1 text-text-muted hover:text-text-main disabled:opacity-30 disabled:cursor-not-allowed cursor-pointer"
                    title="Move Up"
                  >
                    <span class="material-symbols-outlined text-sm">keyboard_arrow_up</span>
                  </button>
                  <button
                    type="button"
                    disabled={idx === providerConns.length - 1 || !!reorderingConnId}
                    onclick={() => handleMovePriority(idx, 1)}
                    class="p-1 text-text-muted hover:text-text-main disabled:opacity-30 disabled:cursor-not-allowed cursor-pointer"
                    title="Move Down"
                  >
                    <span class="material-symbols-outlined text-sm">keyboard_arrow_down</span>
                  </button>
                </div>
                <span class="material-symbols-outlined text-base text-text-muted shrink-0">key</span>
                <span class="text-sm font-medium text-text-main truncate">{formatEmailLabel(conn.displayName || conn.name || conn.email || conn.id, $emailPrivacy)}</span>
                <button
                  type="button"
                  disabled={isLocked}
                  onclick={() => handleToggleConnActive(conn)}
                  title={isLocked ? 'Disabled for all services on the Providers page' : isKindActive ? `Disable for ${kindTitle}` : `Enable for ${kindTitle}`}
                  class="px-2 py-0.5 rounded text-[11px] font-semibold cursor-pointer transition-colors disabled:opacity-50 disabled:cursor-not-allowed {isLocked ? 'bg-surface-2 text-text-muted border border-border' : isKindActive ? 'bg-emerald-500/10 text-emerald-600 dark:text-emerald-400 border border-emerald-500/20' : 'bg-surface-2 text-text-muted border border-border'}"
                >
                  {isLocked ? 'locked' : isKindActive ? 'active' : 'disabled'}
                </button>
                <span class="text-xs text-text-muted font-mono">#{idx + 1}</span>
                <span
                  class="px-2 py-0.5 rounded text-[11px] font-semibold border {state.cls}"
                  title={state.detail}
                >
                  {state.label}
                </span>
              </div>
              <div class="flex items-center gap-1.5 shrink-0">
                <button
                  type="button"
                  onclick={() => testConnectionAccount(conn)}
                  disabled={connTestResults[conn.id]?.state === 'running'}
                  class="inline-flex items-center gap-1 px-2.5 py-1 text-xs rounded-lg border border-border hover:bg-surface-2 text-text-main transition-colors cursor-pointer disabled:opacity-60 disabled:cursor-wait"
                  title="Send one real request through THIS account"
                >
                  <span class="material-symbols-outlined text-sm {connTestResults[conn.id]?.state === 'running' ? 'animate-spin' : ''}">
                    {connTestResults[conn.id]?.state === 'running' ? 'progress_activity' : 'play_arrow'}
                  </span>
                  Test
                </button>
                <button
                  type="button"
                  onclick={() => handleOpenEditConn(conn)}
                  class="inline-flex items-center gap-1 px-2.5 py-1 text-xs rounded-lg border border-border hover:bg-surface-2 text-text-main transition-colors cursor-pointer"
                >
                  <span class="material-symbols-outlined text-sm">edit</span>
                  Edit
                </button>
                <button
                  type="button"
                  onclick={() => handleDeleteConn(conn.id)}
                  class="inline-flex items-center gap-1 px-2.5 py-1 text-xs rounded-lg border transition-colors cursor-pointer {state.needsAction
                    ? 'border-red-500/40 bg-red-500/10 text-red-500 hover:bg-red-500/20 font-semibold'
                    : 'border-red-500/20 text-red-500 hover:bg-red-500/10'}"
                  title={state.needsAction ? 'Delete this account and add another, or sign in with a different treg account' : 'Delete connection'}
                >
                  <span class="material-symbols-outlined text-sm">delete</span>
                  {state.needsAction ? 'Remove account' : 'Delete'}
                </button>
              </div>
              {#if state.needsAction && state.detail}
                <p class="text-[11px] leading-relaxed text-red-500/90 sm:pl-14">
                  {state.detail}
                  {#if provider.id === 'treg'}
                    <span class="text-text-muted"> — remove this account, or add another treg account.</span>
                  {/if}
                </p>
              {/if}
              {#if connTestResults[conn.id] && connTestResults[conn.id].state !== 'running'}
                {@const t = connTestResults[conn.id]}
                <p class="text-[11px] leading-relaxed sm:pl-14 {t.state === 'ok' ? 'text-emerald-600 dark:text-emerald-400' : 'text-red-500'}">
                  {t.state === 'ok' ? '✓ This account answered in ' : '✕ This account failed after '}
                  {t.latency}ms{t.message ? ` — ${t.message}` : ''}
                </p>
              {/if}
              </div>
            </div>
          {/each}
          <div class="pt-2">
            <button
              type="button"
              onclick={() => (showAddConnModal = true)}
              class="inline-flex items-center gap-1 px-3 py-1.5 text-xs font-semibold rounded-lg bg-primary text-white hover:bg-primary/90 transition-colors cursor-pointer"
            >
              <span class="material-symbols-outlined text-sm">add</span>
              Add
            </button>
          </div>
        </div>
      {/if}
    </div>
  {/if}

  <!-- 4. Models Card (for kinds that have models) -->
  {#if kind !== 'tts' && kind !== 'webSearch' && kind !== 'webFetch'}
    <div class="bg-surface border border-border-subtle rounded-[14px] shadow-[var(--shadow-soft)] p-6">
      <div class="flex items-center justify-between mb-4">
        <h2 class="text-lg font-semibold text-text-main">Models — {kind.toUpperCase()}</h2>
      </div>
      {#if mediaModels.length === 0}
        <p class="text-xs text-text-muted italic">No models registered for this kind.</p>
      {:else}
        <div class="flex flex-wrap gap-3">
          {#each mediaModels as m (m.id)}
            {@const verdict = modelTestResults[m.id]}
            <div
              class="group px-3 py-2 rounded-lg border flex items-center gap-2 hover:bg-sidebar/50
                {verdict?.ok ? 'border-green-500/40' : verdict ? 'border-red-500/40' : 'border-border'}"
            >
              <span
                class="material-symbols-outlined text-base text-text-muted"
                style="color: {verdict?.ok ? '#22c55e' : verdict ? '#ef4444' : 'inherit'}"
              >
                {verdict?.ok ? 'check_circle' : verdict ? 'cancel' : 'smart_toy'}
              </span>
              <div class="flex flex-col gap-1 min-w-0">
                <code class="text-xs text-text-muted font-mono bg-sidebar px-1.5 py-0.5 rounded">{m.id}</code>
                <span class="text-[9px] text-text-muted/70 italic pl-1">{m.name || m.id}</span>
                {#if verdict}
                  <span
                    class="text-[9px] pl-1 max-w-[220px] truncate {verdict.ok ? 'text-green-600 dark:text-green-400' : 'text-red-500'}"
                    title={verdict.error || verdict.note || ''}
                  >
                    {verdict.ok
                      ? `${verdict.latency ?? 0} ms${verdict.note ? ` · ${verdict.note}` : ''}`
                      : verdict.error || 'Test failed'}
                  </span>
                {/if}
              </div>
              <div class="flex items-center gap-1 ml-2">
                <button
                  type="button"
                  onclick={() => handleTestModel(m.id)}
                  disabled={testingModelId === m.id}
                  class="p-1 hover:bg-surface-2 rounded text-text-muted hover:text-primary transition-colors cursor-pointer disabled:cursor-not-allowed"
                  title={verdict?.error || (verdict?.ok ? `Test passed in ${verdict.latency ?? 0} ms` : 'Test Model')}
                >
                  <span class="material-symbols-outlined text-sm {testingModelId === m.id ? 'animate-spin' : ''}">science</span>
                </button>
                <button
                  type="button"
                  onclick={() => handleCopyModel(m.id)}
                  class="p-1 hover:bg-surface-2 rounded text-text-muted hover:text-primary transition-colors cursor-pointer"
                  title="Copy Model ID"
                >
                  <span class="material-symbols-outlined text-sm">{copiedModelId === m.id ? 'check' : 'content_copy'}</span>
                </button>
              </div>
            </div>
          {/each}
        </div>
      {/if}
    </div>
  {/if}

  <!-- 5. Config Card -->
  {#if configRows.length > 0 || provider.notice?.text}
    <div class="bg-surface border border-border-subtle rounded-[14px] shadow-[var(--shadow-soft)] p-6">
      <div class="flex items-center justify-between mb-3">
        <h2 class="text-lg font-semibold text-text-main">{kindTitle} Config</h2>
        {#if provider.notice?.apiKeyUrl || provider.website}
          <a
            href={provider.notice?.apiKeyUrl || provider.website}
            target="_blank"
            rel="noopener noreferrer"
            class="text-xs text-primary hover:underline inline-flex items-center gap-1"
          >
            <span class="material-symbols-outlined text-sm">open_in_new</span>
            Get API Key
          </a>
        {/if}
      </div>
      <div class="grid grid-cols-1 sm:grid-cols-2 gap-x-6 gap-y-2">
        {#each configRows as r (r.key)}
          <div class="flex items-center gap-3 min-w-0">
            <span class="text-xs text-text-muted w-28 shrink-0">{r.label}</span>
            {#if r.isLink}
              <a
                href={r.raw}
                target="_blank"
                rel="noopener noreferrer"
                class="text-sm text-primary hover:underline truncate {r.mono ? 'font-mono' : ''}"
              >
                {r.value}
              </a>
            {:else}
              <span class="text-sm text-text-main truncate {r.mono ? 'font-mono' : ''}">
                {r.value}
              </span>
            {/if}
          </div>
        {/each}
        {#if provider.notice?.text}
          <div class="flex items-start gap-3 min-w-0 sm:col-span-2">
            <span class="text-xs text-text-muted w-28 shrink-0 mt-0.5">Notice</span>
            <span class="text-sm text-text-main leading-relaxed">{provider.notice.text}</span>
          </div>
        {/if}
      </div>
    </div>
  {/if}

  <!-- 6. Example Playground Card -->
  {#if kind === 'tts'}
    <TtsExampleCard providerId={provider.id} {apiKeys} {connections} />
  {:else if kind === 'stt'}
    <SttExampleCard providerId={provider.id} {apiKeys} {connections} />
  {:else}
    <div class="bg-surface border border-border-subtle rounded-[14px] shadow-[var(--shadow-soft)] p-6">
    <h2 class="text-lg font-semibold text-text-main mb-4">Example</h2>
    <div class="flex flex-col gap-2.5">
      <!-- Model selector (if media models exist) -->
      {#if mediaModels.length > 0}
        <div class="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center sm:gap-3">
          <span class="w-full text-xs font-medium text-text-muted sm:w-20 sm:shrink-0">Model</span>
          <div class="w-full min-w-0 flex-1">
            <select
              bind:value={selectedModelId}
              class="w-full px-3 py-1.5 text-sm border border-border rounded-lg bg-background focus:outline-none focus:border-primary text-text-main"
            >
              {#each mediaModels as m}
                <option value={m.id}>{m.name || m.id}</option>
              {/each}
            </select>
          </div>
        </div>
      {/if}

      <!-- Endpoint -->
      <div class="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center sm:gap-3">
        <span class="w-full text-xs font-medium text-text-muted sm:w-20 sm:shrink-0">Endpoint</span>
        <div class="w-full min-w-0 flex-1">
          <span class="px-3 py-1.5 text-sm font-mono text-text-main bg-sidebar rounded-lg truncate block">
            {exampleEndpoint}
          </span>
        </div>
      </div>

      <!-- API Key -->
      <div class="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center sm:gap-3">
        <span class="w-full text-xs font-medium text-text-muted sm:w-20 sm:shrink-0">API Key</span>
        <div class="w-full min-w-0 flex-1">
          {#if apiKeys && apiKeys.length > 0}
            <!-- Pickable on purpose: the previous read-only span meant a key
                 that cannot call this model could not be swapped from here,
                 which is exactly when an operator needs to. The automatic pick
                 already chooses a key that admits the model; this is the
                 override for everything the allowlist cannot express. -->
            <select
              value={modelKeyId}
              onchange={(e) => pickKeyById((e.currentTarget as HTMLSelectElement).value)}
              class="w-full px-3 py-1.5 text-sm font-mono border border-border rounded-lg bg-background text-text-main focus:outline-none focus:border-primary"
            >
              {#each apiKeys.filter((k) => k.isActive === 1 && k.key) as k (k.id)}
                <option value={k.id}>
                  {k.name || k.id} — {k.access && k.access.restricted === true ? (keyAdmitsModel(k, webModelId()) ? 'allows this model' : 'does NOT allow this model') : 'unrestricted'}
                </option>
              {/each}
            </select>
          {:else}
            <span class="px-3 py-1.5 text-sm font-mono text-text-main bg-sidebar rounded-lg truncate block">
              <span class="text-text-muted italic">No key configured</span>
            </span>
          {/if}
          {#if modelKeyHint}
            <p class="mt-1 text-[11px] leading-relaxed {activeApiKey && !modelKeyHint.startsWith('No stored key') ? 'text-text-muted' : 'text-amber-600 dark:text-amber-400'}">
              {modelKeyHint}
            </p>
          {/if}
        </div>
      </div>

      <!-- Connection selector -->
      <div class="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center sm:gap-3">
        <span class="w-full text-xs font-medium text-text-muted sm:w-20 sm:shrink-0">Connection</span>
        <div class="w-full min-w-0 flex-1">
          <select
            bind:value={selectedConnId}
            class="w-full px-3 py-1.5 text-sm border border-border rounded-lg bg-background focus:outline-none focus:border-primary text-text-main"
          >
            <option value="">Auto (by priority)</option>
            {#each providerConns as conn}
              <option value={conn.id}>{formatEmailLabel(conn.displayName || conn.name || conn.email || conn.id.slice(0, 8), $emailPrivacy)}</option>
            {/each}
          </select>
        </div>
      </div>

      <!-- Kind-specific inputs -->
      {#if kind === 'video' || kind === 'image'}
        <div class="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center sm:gap-3">
          <span class="w-full text-xs font-medium text-text-muted sm:w-20 sm:shrink-0">Prompt</span>
          <div class="w-full min-w-0 flex-1 relative">
            <input
              bind:value={exampleInput}
              class="w-full px-3 py-1.5 pr-7 text-sm border border-border rounded-lg bg-background focus:outline-none focus:border-primary text-text-main font-mono"
            />
            {#if exampleInput}
              <button
                type="button"
                onclick={() => (exampleInput = '')}
                class="absolute right-2 top-1/2 -translate-y-1/2 text-text-muted hover:text-primary transition-colors cursor-pointer"
              >
                <span class="material-symbols-outlined text-[14px]">close</span>
              </button>
            {/if}
          </div>
        </div>
      {:else if kind === 'embedding'}
        <div class="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center sm:gap-3">
          <span class="w-full text-xs font-medium text-text-muted sm:w-20 sm:shrink-0">Input</span>
          <div class="w-full min-w-0 flex-1 relative">
            <input
              bind:value={exampleInput}
              class="w-full px-3 py-1.5 pr-7 text-sm border border-border rounded-lg bg-background focus:outline-none focus:border-primary text-text-main font-mono"
            />
            {#if exampleInput}
              <button
                type="button"
                onclick={() => (exampleInput = '')}
                class="absolute right-2 top-1/2 -translate-y-1/2 text-text-muted hover:text-primary transition-colors cursor-pointer"
              >
                <span class="material-symbols-outlined text-[14px]">close</span>
              </button>
            {/if}
          </div>
        </div>
      {:else if kind === 'systemone'}
        <div class="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center sm:gap-3">
          <span class="w-full text-xs font-medium text-text-muted sm:w-20 sm:shrink-0">State</span>
          <div class="w-full min-w-0 flex-1">
            <input
              bind:value={exampleInput}
              placeholder="Situation, support ticket, or text to evaluate"
              class="w-full px-3 py-1.5 text-sm border border-border rounded-lg bg-background focus:outline-none focus:border-primary text-text-main font-mono"
            />
          </div>
        </div>
        <div class="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center sm:gap-3">
          <span class="w-full text-xs font-medium text-text-muted sm:w-20 sm:shrink-0">Question</span>
          <div class="w-full min-w-0 flex-1">
            <input
              bind:value={exampleQuestion}
              placeholder="Enter evaluation question or criteria"
              class="w-full px-3 py-1.5 text-sm border border-border rounded-lg bg-background focus:outline-none focus:border-primary text-text-main font-mono"
            />
          </div>
        </div>
      {:else if kind === 'webSearch'}
        <div class="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center sm:gap-3">
          <span class="w-full text-xs font-medium text-text-muted sm:w-20 sm:shrink-0">Query</span>
          <div class="w-full min-w-0 flex-1 relative">
            <input
              bind:value={exampleInput}
              class="w-full px-3 py-1.5 text-sm border border-border rounded-lg bg-background focus:outline-none focus:border-primary text-text-main font-mono"
            />
          </div>
        </div>
        <div class="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center sm:gap-3">
          <span class="w-full text-xs font-medium text-text-muted sm:w-20 sm:shrink-0">Type</span>
          <div class="w-full min-w-0 flex-1">
            <select
              bind:value={searchType}
              class="w-full px-3 py-1.5 text-sm border border-border rounded-lg bg-background focus:outline-none focus:border-primary text-text-main"
            >
              <option value="web">web</option>
              <option value="news">news</option>
            </select>
          </div>
        </div>
        <div class="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center sm:gap-3">
          <span class="w-full text-xs font-medium text-text-muted sm:w-20 sm:shrink-0">Max results</span>
          <div class="w-full min-w-0 flex-1">
            <input
              type="number"
              min="1"
              max="100"
              bind:value={maxResults}
              class="w-full px-3 py-1.5 text-sm border border-border rounded-lg bg-background focus:outline-none focus:border-primary text-text-main font-mono"
            />
          </div>
        </div>
        <div class="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center sm:gap-3">
          <span class="w-full text-xs font-medium text-text-muted sm:w-20 sm:shrink-0">Country</span>
          <div class="w-full min-w-0 flex-1">
            <input
              type="text"
              bind:value={country}
              class="w-full px-3 py-1.5 text-sm border border-border rounded-lg bg-background focus:outline-none focus:border-primary text-text-main font-mono"
            />
          </div>
        </div>
        <div class="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center sm:gap-3">
          <span class="w-full text-xs font-medium text-text-muted sm:w-20 sm:shrink-0">Language</span>
          <div class="w-full min-w-0 flex-1">
            <input
              type="text"
              bind:value={language}
              class="w-full px-3 py-1.5 text-sm border border-border rounded-lg bg-background focus:outline-none focus:border-primary text-text-main font-mono"
            />
          </div>
        </div>
      {:else if kind === 'webFetch'}
        <div class="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center sm:gap-3">
          <span class="w-full text-xs font-medium text-text-muted sm:w-20 sm:shrink-0">URL</span>
          <div class="w-full min-w-0 flex-1">
            <input
              bind:value={exampleInput}
              class="w-full px-3 py-1.5 text-sm border border-border rounded-lg bg-background focus:outline-none focus:border-primary text-text-main font-mono"
            />
          </div>
        </div>
        <div class="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center sm:gap-3">
          <span class="w-full text-xs font-medium text-text-muted sm:w-20 sm:shrink-0">Format</span>
          <div class="w-full min-w-0 flex-1">
            <select
              bind:value={fetchFormat}
              class="w-full px-3 py-1.5 text-sm border border-border rounded-lg bg-background focus:outline-none focus:border-primary text-text-main"
            >
              <option value="markdown">markdown</option>
              <option value="text">text</option>
              <option value="html">html</option>
            </select>
          </div>
        </div>
        <div class="flex min-w-0 flex-col gap-1.5 sm:flex-row sm:items-center sm:gap-3">
          <span class="w-full text-xs font-medium text-text-muted sm:w-20 sm:shrink-0">Max chars</span>
          <div class="w-full min-w-0 flex-1">
            <input
              type="number"
              min="0"
              bind:value={fetchMaxChars}
              class="w-full px-3 py-1.5 text-sm border border-border rounded-lg bg-background focus:outline-none focus:border-primary text-text-main font-mono"
            />
          </div>
        </div>
      {/if}

      <!-- REQUEST Section -->
      <div class="mt-2">
        <div class="flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between mb-1.5">
          <span class="text-xs font-semibold text-text-muted uppercase tracking-wider">Request</span>
          <div class="flex w-full flex-col gap-2 sm:w-auto sm:flex-row sm:items-center">
            <button
              type="button"
              onclick={copyCurl}
              class="inline-flex items-center gap-1 text-xs text-text-muted hover:text-primary transition-colors cursor-pointer mr-2"
            >
              <span class="material-symbols-outlined text-[14px]">content_copy</span>
              {copiedCurl ? 'Copied' : 'Copy'}
            </button>
            <button
              type="button"
              onclick={handleTestExample}
              disabled={isTestingExample}
              class="flex w-full sm:w-auto items-center justify-center gap-1.5 px-3 py-1 rounded-lg bg-primary text-white text-xs font-medium hover:bg-primary/90 transition-colors disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer"
            >
              <span class="material-symbols-outlined text-[14px]">play_arrow</span>
              {isTestingExample ? 'Running...' : 'Run'}
            </button>
          </div>
        </div>
        <pre class="bg-sidebar rounded-lg px-3 py-2.5 text-xs font-mono text-text-main overflow-x-auto whitespace-pre-wrap break-all">{exampleCurl}</pre>
      </div>

      <!-- RESPONSE Section -->
      <div>
        <div class="flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between mb-1.5">
          <span class="text-xs font-semibold text-text-muted uppercase tracking-wider">
            Response {exampleLatency ? `(${exampleLatency}ms)` : ''}
          </span>
        </div>
        <pre class="bg-sidebar rounded-lg px-3 py-2.5 text-xs font-mono text-text-main overflow-x-auto whitespace-pre-wrap break-all opacity-70">{exampleResponse || defaultResponse}</pre>
      </div>
    </div>
    </div>
  {/if}
</div>

<!-- Modal: Add Connection -->
{#if showAddConnModal}
  <div class="fixed inset-0 z-50 flex items-center justify-center p-4">
    <div
      class="absolute inset-0 bg-black/50 backdrop-blur-[2px] transition-opacity"
      onclick={() => (showAddConnModal = false)}
      role="presentation"
    ></div>
    <div class="relative w-full max-w-md bg-surface border border-border-subtle rounded-[14px] shadow-[var(--shadow-elev)] p-6 z-10 flex flex-col gap-4">
      <div class="flex items-center justify-between">
        <h3 class="text-base font-semibold text-text-main">Add {provider.name} Connection</h3>
        <button
          type="button"
          onclick={() => (showAddConnModal = false)}
          class="p-1 rounded text-text-muted hover:text-text-main cursor-pointer"
        >
          <span class="material-symbols-outlined text-lg">close</span>
        </button>
      </div>
      {#if newConnError}
        <div class="p-2.5 rounded-lg bg-red-500/10 border border-red-500/30 text-red-500 text-xs">
          {newConnError}
        </div>
      {/if}
      {#if isTreg}
        <div class="rounded-xl border border-brand-500/30 bg-brand-500/5 p-3 flex flex-col gap-2">
          <div class="text-xs font-semibold text-text-main">Sign in with treg (no token to paste)</div>
          <p class="text-[11px] text-text-muted leading-relaxed">
            The gateway starts the sign-in and stores the resulting team token as a connection. The token is never
            sent to this page. You only type the code on treg.to.
          </p>
          <input
            type="text"
            bind:value={tregName}
            placeholder="Connection name (optional)"
            class="w-full px-3 py-2 text-sm border border-border rounded-lg bg-background text-text-main focus:outline-none focus:border-brand-500"
          />
          {#if !tregFlow || tregFlow.state === 'error'}
            {#if tregFlow?.message}
              <p class="text-[11px] text-red-500">{tregFlow.message}</p>
            {/if}
            <button
              type="button"
              onclick={startTregLogin}
              class="w-full px-3 py-2 rounded-lg bg-brand-500 hover:bg-brand-600 text-white text-xs font-semibold cursor-pointer"
            >
              Start treg sign-in
            </button>
          {:else if tregFlow.state === 'waiting'}
            <div class="flex items-center justify-between gap-2 p-2 rounded-lg bg-surface border border-border-subtle">
              <div class="flex flex-col">
                <span class="text-[10px] uppercase tracking-wider text-text-muted">Code</span>
                <span class="font-mono text-lg font-bold text-text-main tracking-widest">{tregFlow.code}</span>
              </div>
              <a
                href={tregFlow.login_url}
                target="_blank"
                rel="noreferrer"
                class="px-3 py-1.5 rounded-lg border border-border-subtle bg-surface-2 hover:bg-surface-3 text-text-main text-[11px] font-semibold"
              >
                Open treg.to
              </a>
            </div>
            <p class="text-[11px] text-text-muted flex items-center gap-1.5">
              <span class="size-1.5 rounded-full bg-brand-500 animate-pulse"></span>
              Type the code on treg.to and approve. Waiting for the token…
            </p>
            {#if tregFlow.message}
              <p class="text-[11px] text-text-muted">{tregFlow.message}</p>
            {/if}
          {:else if tregFlow.state === 'complete'}
            <p class="text-[11px] text-success font-medium">{tregFlow.message}</p>
          {/if}
        </div>
        <div class="flex items-center gap-2 text-[10px] text-text-muted">
          <span class="h-px flex-1 bg-border"></span>
          or paste a team token
          <span class="h-px flex-1 bg-border"></span>
        </div>
      {/if}
      <div class="flex flex-col gap-1.5">
        <label class="text-xs font-medium text-text-muted">API Key / Token</label>
        <input
          type="password"
          bind:value={newConnKey}
          placeholder="Enter API key"
          class="w-full px-3 py-2 text-sm border border-border rounded-lg bg-background text-text-main focus:outline-none focus:border-brand-500 font-mono"
        />
      </div>
      <div class="flex flex-col gap-1.5">
        <label class="text-xs font-medium text-text-muted">Display Name (optional)</label>
        <input
          type="text"
          bind:value={newConnName}
          placeholder="e.g. Primary Account"
          class="w-full px-3 py-2 text-sm border border-border rounded-lg bg-background text-text-main focus:outline-none focus:border-brand-500"
        />
      </div>
      <div class="flex items-center justify-end gap-2 pt-2 border-t border-border">
        <button
          type="button"
          onclick={() => (showAddConnModal = false)}
          class="px-3 py-1.5 text-xs font-semibold rounded-lg bg-surface-2 hover:bg-surface-3 text-text-main border border-border cursor-pointer"
        >
          Cancel
        </button>
        <button
          type="button"
          onclick={handleSaveNewConnection}
          disabled={isSavingConn}
          class="px-3 py-1.5 text-xs font-semibold rounded-lg bg-primary text-white hover:bg-primary/90 transition-colors cursor-pointer disabled:opacity-50"
        >
          {isSavingConn ? 'Saving...' : 'Add Connection'}
        </button>
      </div>
    </div>
  </div>
{/if}

<!-- Modal: Edit Connection -->
{#if editingConn}
  <div class="fixed inset-0 z-50 flex items-center justify-center p-4">
    <div
      class="absolute inset-0 bg-black/50 backdrop-blur-[2px] transition-opacity"
      onclick={() => (editingConn = null)}
      role="presentation"
    ></div>
    <div class="relative w-full max-w-md bg-surface border border-border-subtle rounded-[14px] shadow-[var(--shadow-elev)] p-6 z-10 flex flex-col gap-4">
      <div class="flex items-center justify-between">
        <h3 class="text-base font-semibold text-text-main">Edit Connection</h3>
        <button
          type="button"
          onclick={() => (editingConn = null)}
          class="p-1 rounded text-text-muted hover:text-text-main cursor-pointer"
        >
          <span class="material-symbols-outlined text-lg">close</span>
        </button>
      </div>
      <div class="flex flex-col gap-1.5">
        <label class="text-xs font-medium text-text-muted">Display Name</label>
        <input
          type="text"
          bind:value={editConnName}
          class="w-full px-3 py-2 text-sm border border-border rounded-lg bg-background text-text-main focus:outline-none focus:border-brand-500"
        />
      </div>
      <div class="flex items-center justify-between py-1">
        <span class="text-xs font-medium text-text-muted">Active</span>
        <input type="checkbox" bind:checked={isEditingActive} class="size-4 rounded text-brand-500 focus:ring-brand-500" />
      </div>
      <div class="flex items-center justify-end gap-2 pt-2 border-t border-border">
        <button
          type="button"
          onclick={() => (editingConn = null)}
          class="px-3 py-1.5 text-xs font-semibold rounded-lg bg-surface-2 hover:bg-surface-3 text-text-main border border-border cursor-pointer"
        >
          Cancel
        </button>
        <button
          type="button"
          onclick={handleSaveEditedConn}
          class="px-3 py-1.5 text-xs font-semibold rounded-lg bg-primary text-white hover:bg-primary/90 transition-colors cursor-pointer"
        >
          Save
        </button>
      </div>
    </div>
  </div>
{/if}
