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
