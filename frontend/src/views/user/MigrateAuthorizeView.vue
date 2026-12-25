<template>
  <div class="min-h-screen bg-gray-50 px-4 py-10 dark:bg-dark-900">
    <main class="mx-auto max-w-2xl space-y-5">
      <div>
        <h1 class="text-xl font-semibold text-gray-900 dark:text-white">{{ t('coveoneMigration.title') }}</h1>
        <p class="mt-1 text-sm text-gray-500 dark:text-dark-400">{{ t('coveoneMigration.description') }}</p>
      </div>

      <p v-if="error" role="alert" class="rounded-lg bg-red-50 p-4 text-sm text-red-700 dark:bg-red-900/20 dark:text-red-300">{{ error }}</p>
      <div v-if="loading || redirecting" class="card p-8 text-center text-sm" role="status">
        {{ redirecting ? t('coveoneMigration.redirecting') : t('common.loading') }}
      </div>
      <button v-else-if="!preview && intent" type="button" class="btn btn-secondary" @click="load">
        {{ t('common.refresh') }}
      </button>

      <template v-if="preview && !redirecting">
        <section class="card space-y-4 p-6">
          <div class="rounded-lg border-2 border-primary-500 p-4 text-center">
            <p class="text-sm text-gray-500 dark:text-dark-400">{{ t('coveoneMigration.targetAccount') }}</p>
            <p class="mt-1 break-all text-2xl font-semibold text-gray-900 dark:text-white" data-testid="target-email">{{ preview.coveone_email }}</p>
          </div>
          <p class="break-all text-sm text-gray-600 dark:text-dark-300">{{ t('coveoneMigration.sourceAccount') }}: {{ preview.apinode_email }}</p>
          <div v-if="!preview.email_matches" class="rounded-lg bg-amber-50 p-4 dark:bg-amber-900/20" data-testid="email-confirm">
            <label for="migration-confirm-email" class="text-sm text-amber-800 dark:text-amber-300">{{ t('coveoneMigration.emailMismatch') }}</label>
            <input
              id="migration-confirm-email"
              v-model="confirmEmail"
              type="email"
              autocomplete="off"
              class="input mt-3"
              :placeholder="t('coveoneMigration.emailPlaceholder')"
            />
          </div>
        </section>

        <section v-if="preview.blockers.length" role="alert" class="rounded-lg bg-red-50 p-4 text-sm text-red-700 dark:bg-red-900/20 dark:text-red-300" data-testid="blockers">
          <div class="flex items-start justify-between gap-4">
            <p class="font-medium">{{ t('coveoneMigration.blocked') }}</p>
            <button type="button" class="btn btn-secondary btn-sm" @click="load">{{ t('common.refresh') }}</button>
          </div>
          <ul class="mt-2 list-disc space-y-1 pl-5">
            <li v-for="blocker in preview.blockers" :key="blocker">{{ t(`coveoneMigration.errors.${blocker}`) }}</li>
          </ul>
        </section>

        <section class="card space-y-3 p-6 text-sm">
          <h2 class="font-semibold text-gray-900 dark:text-white">{{ t('coveoneMigration.balance') }}</h2>
          <dl class="space-y-2">
            <div v-for="row in amountRows" :key="row.label" class="flex justify-between gap-4">
              <dt class="text-gray-500 dark:text-dark-400">{{ row.label }}</dt>
              <dd class="tabular-nums">${{ row.value }}</dd>
            </div>
            <div class="flex justify-between gap-4 border-t border-gray-100 pt-2 font-semibold dark:border-dark-700">
              <dt>{{ t('coveoneMigration.creditsTotal') }}</dt>
              <dd class="tabular-nums" data-testid="credits-total">{{ preview.credits_total }} Credits</dd>
            </div>
          </dl>
          <p v-if="isPositive(preview.affiliate_usd)" class="text-gray-500 dark:text-dark-400">{{ t('coveoneMigration.affiliateNote') }}</p>
          <p v-if="isPositive(preview.frozen_affiliate_usd)" class="text-amber-700 dark:text-amber-400">{{ t('coveoneMigration.frozenAffiliateNote') }}</p>
          <p v-if="isPositive(preview.debt_usd)" class="text-amber-700 dark:text-amber-400">{{ t('coveoneMigration.debtNote') }}</p>
        </section>

        <section class="card space-y-3 p-6 text-sm">
          <h2 class="font-semibold text-gray-900 dark:text-white">{{ t('coveoneMigration.keys') }}</h2>
          <p v-if="!preview.keys.length" class="text-gray-500 dark:text-dark-400">{{ t('coveoneMigration.noKeys') }}</p>
          <label v-if="hasLimitedKeys" class="flex items-start gap-2 rounded-lg bg-amber-50 p-4 text-amber-800 dark:bg-amber-900/20 dark:text-amber-300">
            <input v-model="clearKeyLimits" type="checkbox" class="mt-0.5" data-testid="clear-limits" />
            <span>{{ t('coveoneMigration.clearKeyLimits') }}</span>
          </label>
          <ul class="divide-y divide-gray-100 dark:divide-dark-700">
            <li v-for="key in preview.keys" :key="key.source_key_id" class="space-y-1 py-3" data-testid="migration-key">
              <div class="flex flex-wrap items-center justify-between gap-2">
                <span class="min-w-0 break-all font-medium">{{ key.name }} <code class="text-xs text-gray-500 dark:text-dark-400">{{ key.key_hint }}</code></span>
                <span class="badge" :class="willImport(key) ? 'badge-success' : 'badge-gray'">
                  {{ willImport(key) ? t('coveoneMigration.willImport') : t('coveoneMigration.willSkip') }}
                </span>
              </div>
              <p v-if="key.group_name" class="text-xs text-gray-500 dark:text-dark-400">{{ key.group_name }} · {{ key.platform }}</p>
              <p v-if="key.reason" class="text-xs text-amber-700 dark:text-amber-400">
                {{ t(`coveoneMigration.skipReasons.${key.reason}`) }}<template v-if="key.decision === 'needs_limit_clear'">: {{ limitSummary(key) }}</template>
              </p>
              <p v-if="willImport(key) && key.dropped_settings.length" class="text-xs text-gray-500 dark:text-dark-400">
                {{ t('coveoneMigration.droppedSettings') }}: {{ key.dropped_settings.map((name) => t(`coveoneMigration.settings.${name}`)).join(', ') }}
              </p>
            </li>
          </ul>
        </section>

        <section class="card space-y-3 p-6 text-sm">
          <h2 class="font-semibold text-gray-900 dark:text-white">{{ t('coveoneMigration.notice') }}</h2>
          <ul class="list-disc space-y-1 pl-5 text-gray-600 dark:text-dark-300">
            <li>{{ t('coveoneMigration.noticeInvoice') }}</li>
            <li>{{ t('coveoneMigration.noticeGateway') }}</li>
            <li>{{ t('coveoneMigration.noticeFinalAmount') }}</li>
          </ul>
          <div v-if="preview.active_subscriptions.length" class="rounded-lg bg-amber-50 p-4 text-amber-800 dark:bg-amber-900/20 dark:text-amber-300" data-testid="subscriptions">
            <p>{{ t('coveoneMigration.subscriptions') }}</p>
            <ul class="mt-2 list-disc pl-5">
              <li v-for="(sub, index) in preview.active_subscriptions" :key="index">
                {{ t('coveoneMigration.subscriptionItem', { name: sub.group_name, date: formatDateTime(sub.expires_at) }) }}
              </li>
            </ul>
            <label class="mt-3 flex items-start gap-2">
              <input v-model="ackSubscriptions" type="checkbox" class="mt-0.5" data-testid="ack-subscriptions" />
              <span>{{ t('coveoneMigration.ackSubscriptions') }}</span>
            </label>
          </div>
          <label class="flex items-start gap-2 font-medium">
            <input v-model="ackIrreversible" type="checkbox" class="mt-0.5" data-testid="ack-irreversible" />
            <span>{{ t('coveoneMigration.ackIrreversible') }}</span>
          </label>
          <button type="button" class="btn btn-primary w-full" :disabled="!canConfirm" data-testid="confirm" @click="submit">
            {{ submitting ? t('coveoneMigration.confirming') : t('coveoneMigration.confirm') }}
          </button>
        </section>
      </template>
    </main>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRoute, useRouter } from 'vue-router'
import { coveoneMigrationAPI, type MigrationPreview, type MigrationPreviewKey } from '@/api/coveoneMigration'
import { useAuthStore } from '@/stores/auth'
import { extractApiErrorCode, extractI18nErrorMessage } from '@/utils/apiError'
import { formatDateTime } from '@/utils/format'

const { t } = useI18n()
const route = useRoute()
const router = useRouter()
const authStore = useAuthStore()

const intent = typeof route.query.intent === 'string' ? route.query.intent : ''
const preview = ref<MigrationPreview | null>(null)
const loading = ref(false)
const submitting = ref(false)
const redirecting = ref(false)
const error = ref('')
const confirmEmail = ref('')
const clearKeyLimits = ref(false)
const ackIrreversible = ref(false)
const ackSubscriptions = ref(false)

const hasLimitedKeys = computed(() => preview.value?.keys.some((key) => key.decision === 'needs_limit_clear') ?? false)

const amountRows = computed(() => {
  const data = preview.value
  if (!data) return []
  return [
    { label: t('coveoneMigration.paid'), value: data.paid_usd },
    { label: t('coveoneMigration.gift'), value: data.gift_usd },
    { label: t('coveoneMigration.affiliate'), value: data.affiliate_usd },
    ...(isPositive(data.frozen_affiliate_usd) ? [{ label: t('coveoneMigration.frozenAffiliate'), value: data.frozen_affiliate_usd }] : []),
    ...(isPositive(data.debt_usd) ? [{ label: t('coveoneMigration.debt'), value: data.debt_usd }] : [])
  ]
})

const canConfirm = computed(() => {
  const data = preview.value
  if (!data || submitting.value || data.blockers.length > 0 || !ackIrreversible.value) return false
  if (data.active_subscriptions.length > 0 && !ackSubscriptions.value) return false
  return data.email_matches || confirmEmail.value.trim().toLowerCase() === data.coveone_email.trim().toLowerCase()
})

function isPositive(amount: string): boolean {
  return /[1-9]/.test(amount)
}

function willImport(key: MigrationPreviewKey): boolean {
  return key.decision === 'import' || (key.decision === 'needs_limit_clear' && clearKeyLimits.value)
}

function limitSummary(key: MigrationPreviewKey): string {
  return Object.entries(key.limits)
    .filter(([, value]) => isPositive(value))
    .map(([name, value]) => `${t(`coveoneMigration.limits.${name}`)} $${value}`)
    .join(', ')
}

function describeError(err: unknown): string {
  return extractI18nErrorMessage(err, t, 'coveoneMigration.errors', t('coveoneMigration.failed'))
}

function returnToCoveOne(callbackURL: string) {
  redirecting.value = true
  window.location.assign(callbackURL)
}

async function load() {
  error.value = ''
  loading.value = true
  try {
    const inspected = await coveoneMigrationAPI.inspect(intent)
    if (inspected.callback_url) {
      returnToCoveOne(inspected.callback_url)
      return
    }
    if (!authStore.isAuthenticated) {
      await router.replace({ path: '/login', query: { redirect: route.fullPath } })
      return
    }
    preview.value = await coveoneMigrationAPI.preview(intent)
  } catch (err) {
    preview.value = null
    error.value = describeError(err)
  } finally {
    loading.value = false
  }
}

async function submit() {
  if (!preview.value || !canConfirm.value) return
  submitting.value = true
  error.value = ''
  try {
    const result = await coveoneMigrationAPI.confirm({
      intent,
      preview_hash: preview.value.preview_hash,
      clear_key_limits: clearKeyLimits.value,
      ack_irreversible: ackIrreversible.value,
      ack_subscriptions: ackSubscriptions.value,
      confirm_email: confirmEmail.value.trim()
    })
    returnToCoveOne(result.callback_url)
  } catch (err) {
    // The account may already be frozen even though the response was lost.
    const inspected = await coveoneMigrationAPI.inspect(intent).catch(() => null)
    if (inspected?.callback_url) {
      returnToCoveOne(inspected.callback_url)
      return
    }
    if (extractApiErrorCode(err) === 'MIGRATION_PREVIEW_STALE') {
      ackIrreversible.value = false
      await load()
    }
    error.value = describeError(err)
  } finally {
    submitting.value = false
  }
}

onMounted(() => {
  if (!intent) {
    error.value = t('coveoneMigration.errors.MIGRATION_INVALID_INTENT')
    return
  }
  void load()
})
</script>
