import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'

const getConfig = vi.hoisted(() => vi.fn())
const updateConfig = vi.hoisted(() => vi.fn())
const showSuccess = vi.hoisted(() => vi.fn())
const showError = vi.hoisted(() => vi.fn())
const copyToClipboard = vi.hoisted(() => vi.fn())

vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
vi.mock('@/api/admin/coveoneMigration', () => ({ adminCoveOneMigrationAPI: { getConfig, updateConfig } }))
vi.mock('@/stores',() => ({ useAppStore: () => ({ showSuccess, showError }) }))
vi.mock('@/composables/useClipboard', () => ({ useClipboard: () => ({ copyToClipboard }) }))

import CoveOneMigrationSettings from '../CoveOneMigrationSettings.vue'

const config = {
  enabled: true,
  has_shared_secret: true,
  callback_url: 'https://coveone.dev/migrate/apinode/callback',
  api_base_url: 'https://api.coveone.dev',
  settle_seconds: 10
}
const secretInput = '#coveone-migration-secret'
const saveButton = '[data-testid="coveone-migration-save"]'

async function render() {
  const panel = mount(CoveOneMigrationSettings)
  await flushPromises()
  return panel
}

beforeEach(() => {
  vi.resetAllMocks()
  getConfig.mockResolvedValue(config)
  updateConfig.mockResolvedValue(config)
})

describe('CoveOneMigrationSettings', () => {
  it('keeps the stored secret when the field is left blank', async () => {
    const panel = await render()
    expect(panel.get(secretInput).attributes('placeholder')).toBe('admin.settings.features.coveoneMigration.sharedSecretKeep')
    await panel.get(saveButton).trigger('click')
    await flushPromises()
    expect(updateConfig).toHaveBeenCalledWith({
      enabled: true,
      shared_secret: undefined,
      callback_url: config.callback_url,
      api_base_url: config.api_base_url,
      settle_seconds: 10
    })
    expect(showSuccess).toHaveBeenCalled()
  })

  it('generates a copyable secret and clears it after saving', async () => {
    const panel = await render()
    await panel.get('[data-testid="coveone-migration-generate"]').trigger('click')
    const secret = (panel.get(secretInput).element as HTMLInputElement).value
    expect(secret).toMatch(/^[0-9a-f]{64}$/)
    await panel.get('[data-testid="coveone-migration-copy"]').trigger('click')
    expect(copyToClipboard).toHaveBeenCalledWith(secret)

    await panel.get(saveButton).trigger('click')
    await flushPromises()
    expect(updateConfig.mock.calls[0]?.[0].shared_secret).toBe(secret)
    expect((panel.get(secretInput).element as HTMLInputElement).value).toBe('')
    expect(panel.find('[data-testid="coveone-migration-copy"]').exists()).toBe(false)
  })

  it('blocks saving until the config has loaded', async () => {
    getConfig.mockRejectedValueOnce({ status: 500, message: 'db down' })
    const panel = await render()
    expect(panel.get('[role="alert"]').text()).toContain('db down')
    expect(panel.get(saveButton).attributes('disabled')).toBeDefined()

    await panel.get('[role="alert"] button').trigger('click')
    await flushPromises()
    expect(panel.find('[role="alert"]').exists()).toBe(false)
    expect(panel.get(saveButton).attributes('disabled')).toBeUndefined()
  })

  it('shows the server error and keeps the draft when saving fails', async () => {
    updateConfig.mockRejectedValue({ status: 400, message: 'coveone_migration.callback_url: https is required' })
    const panel = await render()
    await panel.get('#coveone-migration-callback-url').setValue('http://coveone.dev')
    await panel.get(saveButton).trigger('click')
    await flushPromises()
    expect(showError).toHaveBeenCalledWith('coveone_migration.callback_url: https is required')
    expect((panel.get('#coveone-migration-callback-url').element as HTMLInputElement).value).toBe('http://coveone.dev')
  })
})
