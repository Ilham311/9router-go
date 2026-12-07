/**
 * The treg device-code sign-in is the one path where the dashboard talks about
 * a credential it never sees. Two invariants are easy to break silently:
 *
 * - the page must poll with the login id and never ask for the token, and
 * - no response field it renders may carry one.
 *
 * bun test has no DOM, so the assertions run against the component source and
 * the API module, the way SkillsView.test.ts does.
 */
import { describe, expect, it } from 'bun:test'
import { readFileSync } from 'node:fs'
import { join } from 'node:path'

const VIEW_SRC = readFileSync(join(import.meta.dirname, 'MediaProviderDetail.svelte'), 'utf8')
const API_SRC = readFileSync(join(import.meta.dirname, '..', '..', 'api', 'endpoints', 'connections.ts'), 'utf8')
const API_TYPES = readFileSync(join(import.meta.dirname, '..', '..', 'api', 'types.ts'), 'utf8')
const RUNTIME_SRC = readFileSync(join(import.meta.dirname, '..', '..', 'api', 'runtime.ts'), 'utf8')

describe('treg device-code sign-in', () => {
  it('starts and polls through the two endpoints, encoded', () => {
    expect(API_SRC).toContain('/api/providers/treg/login/start')
    expect(API_SRC).toContain('/api/providers/treg/login/poll?login_id=')
    expect(API_SRC).toContain('encodeURIComponent(loginId)')
  })

  it('polls on a timer and stops on complete or error', () => {
    expect(VIEW_SRC).toContain('setInterval(() => void pollTreg()')
    expect(VIEW_SRC).toContain('stopTregPolling()')
    expect(VIEW_SRC).toContain("res.status === 'complete'")
    expect(VIEW_SRC).toContain("res.status === 'error'")
  })

  it('offers treg sign-in only on the treg provider', () => {
    expect(VIEW_SRC).toContain("provider.id === 'treg'")
    expect(VIEW_SRC).toContain('{#if isTreg}')
  })

  it('never reads a token out of a sign-in response', () => {
    // The answer types are the contract: neither start nor poll declares one.
    const startAnswer = API_SRC.slice(API_SRC.indexOf('startTregLogin'), API_SRC.indexOf('pollTregLogin'))
    const pollAnswer = API_SRC.slice(API_SRC.indexOf('pollTregLogin'))
    expect(startAnswer).not.toContain('token')
    expect(pollAnswer.slice(0, pollAnswer.indexOf('}'))).not.toContain('token:')
    expect(VIEW_SRC).not.toContain('tregFlow.token')
  })
})

describe('spent-account visibility', () => {
  it('prefers the server verdict over testStatus and marks a spent balance for removal', () => {
    // testStatus stays "active" for a parked account; effectiveStatus is the
    // field that says it cannot serve.
    expect(VIEW_SRC).toContain('conn.effectiveStatus || conn.testStatus')
    expect(VIEW_SRC).toContain("status === 'quota_exhausted'")
    expect(VIEW_SRC).toContain("label: 'saldo habis'")
    expect(VIEW_SRC).toContain('needsAction: true')
  })

  it('renders the status badge and a Remove account action', () => {
    expect(VIEW_SRC).toContain('{@const state = connState(conn)}')
    expect(VIEW_SRC).toContain('{state.label}')
    expect(VIEW_SRC).toContain("state.needsAction ? 'Remove account' : 'Delete'")
  })

  it('carries the server-derived fields through the API layer', () => {
    expect(API_TYPES).toContain('effectiveStatus?: string | null')
    expect(API_TYPES).toContain('isEffectivelyActive?: boolean')
    expect(RUNTIME_SRC).toContain("stringField(wire, 'effectiveStatus')")
  })
})

describe('web lane model id', () => {
  it('sends the id /v1/models/web publishes, not the bare provider', () => {
    // A web provider has no chat catalogue, so the empty-model fallback used to
    // send "treg" while the listing publishes "treg/search" and "treg/fetch".
    expect(VIEW_SRC).toContain('function webModelId()')
    expect(VIEW_SRC).toContain("kind === 'webSearch' ? 'search' : kind === 'webFetch' ? 'fetch' : ''")
    expect(VIEW_SRC).not.toContain('model: provider.alias || provider.id')
    // Every snippet and the Run button must use it.
    const uses = VIEW_SRC.split('webModelId()').length - 1
    expect(uses).toBeGreaterThanOrEqual(4)
  })

  it('offers a model even when the provider has no chat catalogue', () => {
    expect(VIEW_SRC).toContain('if (models.length === 0 && webSeat)')
    expect(VIEW_SRC).toContain('${provider.alias || provider.id}/${webSeat}')
  })
})

describe('allowlist-aware key selection', () => {
  it('picks a key that admits the model instead of the first active one', () => {
    expect(VIEW_SRC).toContain('function keyAdmitsModel')
    expect(VIEW_SRC).toContain('keys.filter((k) => k.isActive === 1 && k.key && keyAdmitsModel(k, model))')
    // Unrestricted keys are candidates; a restricted key is judged on its list.
    expect(VIEW_SRC).toContain("if (!k.access || k.access.restricted !== true) return true")
  })

  it('honours the same glob shape the server gate uses', () => {
    expect(VIEW_SRC).toContain("p === '*'")
    expect(VIEW_SRC).toContain("p.split('*')")
  })

  it('explains when no stored key allows the model', () => {
    expect(VIEW_SRC).toContain('No stored key allows')
    expect(VIEW_SRC).toContain('{modelKeyHint}')
  })
})

describe('client matcher mirrors the server gate', () => {
  it('covers web lane seats for a bare provider entry only', () => {
    expect(VIEW_SRC).toContain("seat === 'search' || seat === 'fetch' || seat === 'scrape'")
    expect(VIEW_SRC).toContain('if (p !== provider) return false')
  })

  it('never widens a chat provider entry into its catalogue', () => {
    // An allowlist of "openai" must not admit "openai/gpt-4o" here either,
    // or the card would pick a key the gate then refuses.
    expect(VIEW_SRC).toContain('if (p === base) return true')
  })
})

describe('per-account key and test controls', () => {
  it('lets the operator swap the key instead of showing a read-only span', () => {
    expect(VIEW_SRC).toContain('function pickKeyById')
    expect(VIEW_SRC).toContain('onchange={(e) => pickKeyById(')
    // A hand-picked key must survive the next reactive pass.
    expect(VIEW_SRC).toContain('if (keyPickedByHand) return')
  })

  it('prefers the key this install is actually spending', () => {
    expect(VIEW_SRC).toContain("(b.lastUsedAt ?? '').localeCompare(a.lastUsedAt ?? '')")
  })

  it('tests one account, pinned, and shows that account result', () => {
    expect(VIEW_SRC).toContain('async function testConnectionAccount')
    expect(VIEW_SRC).toContain('api.testModel(webModelId(), kind, id)')
    expect(VIEW_SRC).toContain("connTestResults[conn.id]?.state === 'running'")
    expect(VIEW_SRC).toContain('This account answered in')
    expect(VIEW_SRC).toContain('This account failed after')
  })
})
