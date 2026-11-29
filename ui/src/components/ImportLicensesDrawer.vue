<script setup>
import { computed, ref, watch } from 'vue'
import { CircleCheck, FileUp, TriangleAlert } from 'lucide-vue-next'
import UiDrawer from '@/components/UiDrawer.vue'
import { licensesAPI, slugAPI } from '@/stores/api'
import { csvToImportDocument, describeCSV } from '@/lib/csvImport'
import { notifyLicensesChanged } from '@/lib/ui'
import { errorMessage } from '@/lib/format'

const props = defineProps({
  open: { type: Boolean, default: false },
})

const emit = defineEmits(['close'])

const fileInput = ref(null)
const fileName = ref('')
const fileText = ref('')
const fileCount = ref(0)
// Set when the chosen file is a CSV: its rows, which become JSON once a slug is picked.
const csv = ref(null)
const csvSlug = ref('')
const slugs = ref([])
const error = ref('')
const busy = ref(false)
// The dry-run result for the current file; null until the file has been checked.
const check = ref(null)
// The result of the real import; set once it has run.
const done = ref(null)

const canImport = computed(() => check.value && check.value.error_count === 0 && check.value.imported > 0)
const hiddenErrors = computed(() => (check.value ? check.value.error_count - check.value.errors.length : 0))

const needsSlug = computed(() => Boolean(csv.value) && !csv.value.hasSlugColumn)

const loadSlugs = async () => {
  try {
    const res = await slugAPI.list()
    slugs.value = res.data.slugs || []
  } catch (err) {
    error.value = errorMessage(err, 'Failed to load slugs')
  }
}

const reset = () => {
  fileName.value = ''
  fileText.value = ''
  fileCount.value = 0
  csv.value = null
  csvSlug.value = ''
  error.value = ''
  check.value = null
  done.value = null
  if (fileInput.value) fileInput.value.value = ''
}

const plural = (count, word) => `${count.toLocaleString()} ${word}${count === 1 ? '' : 's'}`

const pickFile = async (event) => {
  const file = event.target.files?.[0]
  check.value = null
  error.value = ''
  fileText.value = ''
  fileCount.value = 0
  csv.value = null
  fileName.value = file?.name || ''
  if (!file) return

  const text = await file.text()
  if (/\.csv$/i.test(file.name) || file.type === 'text/csv') {
    try {
      csv.value = describeCSV(text)
    } catch (err) {
      error.value = err.message
      return
    }
    fileCount.value = csv.value.rows.length
    if (!csv.value.hasSlugColumn && !csvSlug.value) {
      csvSlug.value = (slugs.value.find((slug) => slug.is_default) || slugs.value[0])?.name || ''
    }
    await buildFromCSV()
    return
  }

  let parsed
  try {
    parsed = JSON.parse(text)
  } catch {
    error.value = 'This file is not valid JSON.'
    return
  }
  if (!parsed || typeof parsed !== 'object' || !Array.isArray(parsed.licenses)) {
    error.value = 'Expected a JSON object with a "licenses" array, like the file Export downloads.'
    return
  }
  fileText.value = text
  fileCount.value = parsed.licenses.length
  await runCheck()
}

const buildFromCSV = async () => {
  check.value = null
  if (!csv.value || (needsSlug.value && !csvSlug.value)) return
  fileText.value = JSON.stringify(csvToImportDocument(csv.value, csvSlug.value || undefined))
  await runCheck()
}

watch(csvSlug, () => {
  if (csv.value) buildFromCSV()
})

// A 422 still carries a full import report, listing what is wrong with the file.
const send = async (dryRun) => {
  try {
    const res = await licensesAPI.import(fileText.value, dryRun)
    return res.data
  } catch (err) {
    if (err?.response?.status === 422 && err.response.data?.errors) return err.response.data
    throw err
  }
}

const runCheck = async () => {
  busy.value = true
  error.value = ''
  try {
    check.value = await send(true)
  } catch (err) {
    error.value = errorMessage(err, 'Could not check the file')
  } finally {
    busy.value = false
  }
}

const runImport = async () => {
  busy.value = true
  error.value = ''
  try {
    const result = await send(false)
    if (result.error_count > 0) {
      // Something changed since the check, e.g. a slug was archived. Show the new report.
      check.value = result
      return
    }
    done.value = result
    notifyLicensesChanged()
  } catch (err) {
    error.value = errorMessage(err, 'Import failed')
  } finally {
    busy.value = false
  }
}

watch(
  () => props.open,
  (open) => {
    if (!open) return
    reset()
    loadSlugs()
  },
)
</script>

<template>
  <UiDrawer :open="open" title="Import licenses" width="max-w-lg" @close="emit('close')">
    <div v-if="done" class="flex flex-col items-center pt-8 text-center">
      <span class="flex h-12 w-12 items-center justify-center rounded-full bg-success/10 text-success shadow-[0_0_32px_-4px_rgba(74,225,118,0.5)]">
        <CircleCheck class="h-6 w-6" :stroke-width="2" />
      </span>
      <h3 class="mt-5 text-lg font-semibold text-ink-strong">Imported {{ plural(done.imported, 'license') }}</h3>
      <p class="mt-1 text-sm text-ink-muted">
        Customers can keep using the keys they already have.
        <template v-if="done.skipped > 0"><br />{{ plural(done.skipped, 'key') }} already existed and {{ done.skipped === 1 ? 'was' : 'were' }} left unchanged.</template>
      </p>
    </div>

    <div v-else class="space-y-5">
      <p class="text-sm leading-6 text-ink-muted">
        Bring in licenses issued somewhere else, such as another license provider or another copy of this server.
        License keys are kept exactly as they are, and any devices listed in the file stay activated.
        Keys that already exist here are skipped, so you can run the same file again safely. No webhooks are sent.
      </p>

      <label class="block">
        <span class="field-label">File</span>
        <span
          class="flex cursor-pointer items-center gap-3 rounded-xl bg-surface-lowest px-4 py-3.5 shadow-ghost transition hover:bg-surface-container"
        >
          <FileUp class="h-5 w-5 shrink-0 text-ink-muted" :stroke-width="1.8" />
          <span class="min-w-0 flex-1">
            <span class="block truncate text-sm text-ink">{{ fileName || 'Choose a .json file' }}</span>
            <span v-if="fileCount" class="block font-label text-xs text-ink-faint">{{ plural(fileCount, 'license') }}</span>
          </span>
          <input ref="fileInput" type="file" accept=".json,application/json,.csv,text/csv" class="sr-only" @change="pickFile" />
        </span>
        <span class="field-hint">
          A JSON file in the format Export downloads, or a CSV such as a LemonSqueezy license key export.
          CSV columns <code class="font-mono">key</code>, <code class="font-mono">activation_limit</code> and
          <code class="font-mono">created_at</code> map onto the license, and a <code class="font-mono">fingerprints</code>
          column lists already-activated devices (separate several with <code class="font-mono">;</code>). Every other column is saved as metadata.
        </span>
      </label>

      <template v-if="needsSlug">
        <label class="block">
          <span class="field-label">Slug for these licenses</span>
          <select v-model="csvSlug" class="field" :disabled="busy">
            <option value="" disabled>Choose a slug</option>
            <option v-for="slug in slugs" :key="slug.id" :value="slug.name">{{ slug.name }}</option>
          </select>
          <span class="field-hint">
            Sets the product and attributes. A blank <code class="font-mono">activation_limit</code> uses this slug's seat count.
          </span>
        </label>
      </template>

      <p v-if="csv && csv.metadataColumns.length" class="text-xs text-ink-muted">
        Saved as metadata:
        <code v-for="column in csv.metadataColumns" :key="column" class="ml-1 font-mono text-ink-soft">{{ column }}</code>
      </p>

      <p v-if="busy && !check" class="text-sm text-ink-muted">Checking file…</p>

      <div v-if="check" class="space-y-3">
        <div v-if="check.error_count === 0" class="rounded-xl bg-surface-lowest p-4 shadow-ghost">
          <p class="text-sm font-medium text-ink-strong">
            <template v-if="check.imported > 0">Ready to import {{ plural(check.imported, 'license') }}</template>
            <template v-else>Nothing to import</template>
          </p>
          <p v-if="check.skipped > 0" class="mt-1 text-sm text-ink-muted">
            {{ plural(check.skipped, 'key') }} already {{ check.skipped === 1 ? 'exists' : 'exist' }} and will be skipped.
          </p>
        </div>

        <div v-else class="rounded-xl bg-critical/10 p-4">
          <p class="flex items-center gap-2 text-sm font-medium text-critical">
            <TriangleAlert class="h-4 w-4" :stroke-width="2" />
            {{ plural(check.error_count, 'problem') }} found. Nothing was imported.
          </p>
          <ul class="mt-3 max-h-72 space-y-1.5 overflow-y-auto">
            <li v-for="issue in check.errors" :key="issue.index" class="text-xs leading-5 text-ink-soft">
              <span class="font-label text-ink-faint">licenses[{{ issue.index }}]</span>
              <span v-if="issue.license_key" class="ml-1.5 font-mono">{{ issue.license_key }}</span>
              <span class="ml-1.5">{{ issue.message }}</span>
            </li>
          </ul>
          <p v-if="hiddenErrors > 0" class="mt-2 text-xs text-ink-faint">…and {{ hiddenErrors.toLocaleString() }} more.</p>
          <p class="mt-3 text-xs text-ink-muted">Fix the file and choose it again.</p>
        </div>
      </div>

      <p v-if="error" class="rounded-lg bg-critical/10 px-3 py-2 text-sm text-critical">{{ error }}</p>
    </div>

    <template #footer>
      <template v-if="done">
        <button class="btn-ghost" @click="reset">Import another file</button>
        <button class="btn-primary ml-auto" @click="emit('close')">Done</button>
      </template>
      <template v-else>
        <button class="btn-ghost" @click="emit('close')">Cancel</button>
        <button class="btn-primary ml-auto" :disabled="busy || !canImport" @click="runImport">
          {{ busy && check ? 'Importing…' : canImport ? `Import ${plural(check.imported, 'license')}` : 'Import' }}
        </button>
      </template>
    </template>
  </UiDrawer>
</template>
