<template>
  <div class="card" data-testid="coveone-migration-settings">
    <div class="border-b border-gray-100 px-6 py-4 dark:border-dark-700">
      <h2 class="text-lg font-semibold text-gray-900 dark:text-white">
        {{ t('admin.settings.features.coveoneMigration.title') }}
      </h2>
      <p class="mt-1 text-sm text-gray-500 dark:text-gray-400">
        {{ t('admin.settings.features.coveoneMigration.description') }}
      </p>
    </div>
    <div class="space-y-5 p-6">
      <div
        v-if="loadError"
        role="alert"
        class="flex flex-wrap items-center justify-between gap-3 rounded-lg bg-red-50 px-3 py-2 text-sm text-red-700 dark:bg-red-900/20 dark:text-red-300"
      >
        <span>{{ t('admin.settings.features.coveoneMigration.loadFailed') }} {{ loadError }}</span>
        <button type="button" class="btn btn-secondary btn-sm" :disabled="loading" @click="load">
          {{ t('admin.settings.features.coveoneMigration.retry') }}
        </button>
      </div>

      <div class="flex items-center justify-between gap-4">
        <div>
          <label class="text-sm font-medium text-gray-700 dark:text-gray-300">
            {{ t('admin.settings.features.coveoneMigration.enabled') }}
          </label>
          <p class="mt-0.5 text-xs text-gray-500 dark:text-gray-400">
            {{ t('admin.settings.features.coveoneMigration.enabledHint') }}
          </p>
        </div>
        <Toggle v-model="form.enabled" :disabled="disabled" data-testid="coveone-migration-enabled" />
      </div>

      <div>
        <label class="input-label" for="coveone-migration-secret">
          {{ t('admin.settings.features.coveoneMigration.sharedSecret') }}
        </label>
        <div class="flex flex-wrap gap-2">
          <input
            id="coveone-migration-secret"
            v-model="form.shared_secret"
            type="password"
            autocomplete="new-password"
            class="input min-w-0 flex-1"
            :placeholder="hasSharedSecret ? t('admin.settings.features.coveoneMigration.sharedSecretKeep') : ''"
            :disabled="disabled"
            @keydown.enter.prevent="save"
          />
          <button
            type="button"
            class="btn btn-secondary"
            :disabled="disabled"
            data-testid="coveone-migration-generate"
            @click="generateSecret"
          >
            {{ t('admin.settings.features.coveoneMigration.generateSecret') }}
          </button>
          <button
            v-if="form.shared_secret"
            type="button"
            class="btn btn-secondary"
            data-testid="coveone-migration-copy"
            @click="copyToClipboard(form.shared_secret)"
          >
            {{ t('common.copy') }}
          </button>
        </div>
        <p class="mt-1.5 text-xs text-gray-500 dark:text-gray-400">
          {{ t('admin.settings.features.coveoneMigration.sharedSecretHint') }}
        </p>
        <p v-if="form.shared_secret" class="mt-1 text-xs text-amber-600 dark:text-amber-400">
          {{ t('admin.settings.features.coveoneMigration.sharedSecretCopyHint') }}
        </p>
      </div>

      <div>
        <label class="input-label" for="coveone-migration-callback-url">
          {{ t('admin.settings.features.coveoneMigration.callbackUrl') }}
        </label>
        <input
          id="coveone-migration-callback-url"
          v-model="form.callback_url"
          type="url"
          class="input"
          placeholder="https://coveone.dev/migrate/apinode/callback"
          :disabled="disabled"
          @keydown.enter.prevent="save"
        />
        <p class="mt-1.5 text-xs text-gray-500 dark:text-gray-400">
          {{ t('admin.settings.features.coveoneMigration.callbackUrlHint') }}
        </p>
      </div>

      <div class="grid gap-4 sm:grid-cols-2">
        <div>
          <label class="input-label" for="coveone-migration-api-base-url">
            {{ t('admin.settings.features.coveoneMigration.apiBaseUrl') }}
          </label>
          <input
            id="coveone-migration-api-base-url"
            v-model="form.api_base_url"
            type="url"
            class="input"
            placeholder="https://api.coveone.dev"
            :disabled="disabled"
            @keydown.enter.prevent="save"
          />
          <p class="mt-1.5 text-xs text-gray-500 dark:text-gray-400">
            {{ t('admin.settings.features.coveoneMigration.apiBaseUrlHint') }}
          </p>
        </div>
        <div>
          <label class="input-label" for="coveone-migration-settle-seconds">
            {{ t('admin.settings.features.coveoneMigration.settleSeconds') }}
          </label>
          <input
            id="coveone-migration-settle-seconds"
            v-model.number="form.settle_seconds"
            type="number"
            min="0"
            step="1"
            class="input"
            placeholder="10"
            :disabled="disabled"
            @keydown.enter.prevent="save"
          />
          <p class="mt-1.5 text-xs text-gray-500 dark:text-gray-400">
            {{ t('admin.settings.features.coveoneMigration.settleSecondsHint') }}
          </p>
        </div>
      </div>

      <div class="flex justify-end">
        <button
          type="button"
          class="btn btn-primary"
          :disabled="disabled"
          data-testid="coveone-migration-save"
          @click="save"
        >
          {{ saving ? t('common.saving') : t('admin.settings.features.coveoneMigration.save') }}
        </button>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { adminCoveOneMigrationAPI, type CoveOneMigrationConfig } from '@/api/admin/coveoneMigration'
import Toggle from '@/components/common/Toggle.vue'
import { useClipboard } from '@/composables/useClipboard'
import { useAppStore } from '@/stores'
import { extractApiErrorMessage } from '@/utils/apiError'

const { t } = useI18n()
const appStore = useAppStore()
const { copyToClipboard } = useClipboard()

const loading = ref(false)
const loaded = ref(false)
const loadError = ref('')
const saving = ref(false)
const hasSharedSecret = ref(false)
const form = reactive({
  enabled: false,
  shared_secret: '',
  callback_url: '',
  api_base_url: '',
  // An emptied number input yields ''.
  settle_seconds: 10 as number | ''
})

// Saving before a successful load would overwrite the stored config with blanks.
const disabled = computed(() => !loaded.value || saving.value)

function apply(config: CoveOneMigrationConfig) {
  hasSharedSecret.value = config.has_shared_secret
  form.enabled = config.enabled
  form.shared_secret = ''
  form.callback_url = config.callback_url
  form.api_base_url = config.api_base_url
  form.settle_seconds = config.settle_seconds
}

async function load() {
  loading.value = true
  loadError.value = ''
  try {
    apply(await adminCoveOneMigrationAPI.getConfig())
    loaded.value = true
  } catch (err) {
    loadError.value = extractApiErrorMessage(err, t('common.error'))
  } finally {
    loading.value = false
  }
}

function generateSecret() {
  const bytes = crypto.getRandomValues(new Uint8Array(32))
  form.shared_secret = Array.from(bytes, (byte) => byte.toString(16).padStart(2, '0')).join('')
}

async function save() {
  if (disabled.value) return
  saving.value = true
  try {
    apply(await adminCoveOneMigrationAPI.updateConfig({
      enabled: form.enabled,
      shared_secret: form.shared_secret.trim() || undefined,
      callback_url: form.callback_url,
      api_base_url: form.api_base_url,
      settle_seconds: form.settle_seconds === '' ? undefined : form.settle_seconds
    }))
    appStore.showSuccess(t('admin.settings.features.coveoneMigration.saved'))
  } catch (err) {
    appStore.showError(extractApiErrorMessage(err, t('common.error')))
  } finally {
    saving.value = false
  }
}

onMounted(load)
</script>
