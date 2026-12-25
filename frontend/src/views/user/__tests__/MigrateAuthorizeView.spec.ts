import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'

const inspect = vi.hoisted(() => vi.fn())
const preview = vi.hoisted(() => vi.fn())
const confirm = vi.hoisted(() => vi.fn())
const replace = vi.hoisted(() => vi.fn())
const auth = vi.hoisted(() => ({ isAuthenticated: true }))

vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
vi.mock('vue-router', () => ({
  useRoute: () => ({ query: { intent: 'token' }, fullPath: '/migrate/coveone?intent=token' }),
  useRouter: () => ({ replace })
}))
vi.mock('@/api/coveoneMigration', () => ({ coveoneMigrationAPI: { inspect, preview, confirm } }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => auth }))
vi.mock('@/utils/format', () => ({ formatDateTime: (value: string) => value }))

import MigrateAuthorizeView from '../MigrateAuthorizeView.vue'

const key = {
  source_key_id: 55,
  name: 'prod',
  key_hint: 'sk-a…9f2c',
  group_name: 'GPT',
  platform: 'openai',
  decision: 'import',
  reason: '',
  limits: { quota: '0', rate_limit_5h: '0', rate_limit_1d: '0', rate_limit_7d: '0' },
  dropped_settings: []
}
const data = {
  coveone_email: 'u@example.com',
  apinode_email: 'u@example.com',
  email_matches: true,
  paid_usd: '12.34567890',
  gift_usd: '1.00000000',
  affiliate_usd: '0.00000000',
  debt_usd: '0.00000000',
  frozen_affiliate_usd: '0.00000000',
  credits_total: '1334.567890',
  blockers: [],
  active_subscriptions: [],
  keys: [key],
  preview_hash: 'hash'
}
const assign = vi.fn()

async function render(overrides: object = {}) {
  preview.mockResolvedValue({ ...data, ...overrides })
  const page = mount(MigrateAuthorizeView)
  await flushPromises()
  return page
}

beforeEach(() => {
  vi.resetAllMocks()
  auth.isAuthenticated = true
  inspect.mockResolvedValue({ coveone_email: 'u@example.com', callback_url: '' })
  confirm.mockResolvedValue({ export_id: 'mig_1', callback_url: 'https://coveone.example.com/callback' })
  vi.stubGlobal('location', { assign })
})

describe('MigrateAuthorizeView', () => {
  it('returns to CoveOne without signing in when the account is already frozen', async () => {
    auth.isAuthenticated = false
    inspect.mockResolvedValue({ coveone_email: 'u@example.com', callback_url: 'https://coveone.example.com/callback' })
    await render()
    expect(assign).toHaveBeenCalledWith('https://coveone.example.com/callback')
    expect(replace).not.toHaveBeenCalled()
  })

  it('asks an anonymous visitor to sign in and come back', async () => {
    auth.isAuthenticated = false
    await render()
    expect(replace).toHaveBeenCalledWith({ path: '/login', query: { redirect: '/migrate/coveone?intent=token' } })
    expect(preview).not.toHaveBeenCalled()
  })

  it('requires typing the target email when the two accounts differ', async () => {
    const page = await render({ apinode_email: 'old@example.com', email_matches: false })
    expect(page.get('[data-testid="target-email"]').text()).toBe('u@example.com')
    await page.get('[data-testid="ack-irreversible"]').setValue(true)
    expect(page.get('[data-testid="confirm"]').attributes('disabled')).toBeDefined()
    await page.get('#migration-confirm-email').setValue('U@example.com ')
    await page.get('[data-testid="confirm"]').trigger('click')
    await flushPromises()
    expect(confirm).toHaveBeenCalledWith({
      intent: 'token',
      preview_hash: 'hash',
      clear_key_limits: false,
      ack_irreversible: true,
      ack_subscriptions: false,
      confirm_email: 'U@example.com'
    })
    expect(assign).toHaveBeenCalledWith('https://coveone.example.com/callback')
  })

  it('skips limited keys unless the user opts in to clearing limits', async () => {
    const page = await render({
      keys: [{ ...key, decision: 'needs_limit_clear', reason: 'has_limits', limits: { ...key.limits, quota: '10' } }]
    })
    const checkbox = page.get<HTMLInputElement>('[data-testid="clear-limits"]')
    expect(checkbox.element.checked).toBe(false)
    expect(page.get('[data-testid="migration-key"]').text()).toContain('coveoneMigration.willSkip')
    await checkbox.setValue(true)
    expect(page.get('[data-testid="migration-key"]').text()).toContain('coveoneMigration.willImport')
  })

  it('hides the limit option when no key has limits', async () => {
    const page = await render()
    expect(page.find('[data-testid="clear-limits"]').exists()).toBe(false)
  })

  it('blocks confirmation while blockers or unacknowledged subscriptions remain', async () => {
    const page = await render({
      blockers: ['PENDING_PAYMENT'],
      active_subscriptions: [{ group_name: 'Pro', expires_at: '2027-01-10T00:00:00Z' }]
    })
    expect(page.get('[data-testid="blockers"]').text()).toContain('coveoneMigration.errors.PENDING_PAYMENT')
    await page.get('[data-testid="ack-irreversible"]').setValue(true)
    expect(page.get('[data-testid="confirm"]').attributes('disabled')).toBeDefined()

    preview.mockResolvedValue({ ...data, active_subscriptions: [{ group_name: 'Pro', expires_at: '2027-01-10T00:00:00Z' }] })
    await page.get('[data-testid="blockers"] button').trigger('click')
    await flushPromises()
    expect(page.get('[data-testid="confirm"]').attributes('disabled')).toBeDefined()
    await page.get('[data-testid="ack-subscriptions"]').setValue(true)
    expect(page.get('[data-testid="confirm"]').attributes('disabled')).toBeUndefined()
  })

  it('recovers when the account was frozen but the response was lost', async () => {
    const page = await render()
    confirm.mockRejectedValue({ status: 0, message: 'Network error' })
    inspect.mockResolvedValue({ coveone_email: 'u@example.com', callback_url: 'https://coveone.example.com/recovered' })
    await page.get('[data-testid="ack-irreversible"]').setValue(true)
    await page.get('[data-testid="confirm"]').trigger('click')
    await flushPromises()
    expect(assign).toHaveBeenCalledWith('https://coveone.example.com/recovered')
  })
})
