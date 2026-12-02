<script setup>
import { computed, ref, watch } from 'vue'
import { CircleCheck, FileUp, TriangleAlert } from 'lucide-vue-next'
import UiDrawer from '@/components/UiDrawer.vue'
import { licensesAPI, slugAPI } from '@/stores/api'
import { csvToImportDocument, describeCSV } from '@/lib/csvImport'
import { licenseSlices, runImport as sendInParts, splitImportDocument } from '@/lib/importBatches'
import { notifyLicensesChanged } from '@/lib/ui'
import { errorMessage } from '@/lib/format'

const props = defineProps({
  open: { type: Boolean, default: false },
})

const emit = defineEmits(['close'])

const fileInput = ref(null)
const fileName = ref('')
const fileCount = ref(0)
// The file as an import document, and the requests it is sent in (one unless it exceeds the server's limits).
const doc = ref(null)
const parts = ref([])
// Set when the chosen file is a CSV: its rows, which become JSON once a slug is picked.
const csv = ref(null)
const csvSlug = ref('')
const slugs = ref([])
const error = ref('')
const busy = ref(false)
// True while a real import is writing; choosing another file is blocked until it ends.
const importing = ref(false)
// While a multi-part file is being sent: { part, of }.
const progress = ref(null)
// The dry-run result for the current file; null until the file has been checked.
const check = ref(null)
// The result of the real import; set once it has run.
const done = ref(null)
// Set when a real import stopped part-way: earlier parts were imported, this part and later ones were not.
const partial = ref(null)

// Ownership of the drawer's state. Choosing a file, changing the CSV slug, resetting and closing each take a
// new generation; an async read, check or import only applies its result while its generation is current.
// Without this, a slow check of an earlier file could enable Import for the file chosen after it.
let generation = 0
const claim = () => ++generation
const owns = (mine) => mine === generation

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

const clearFile = () => {
  doc.value = null
  parts.value = []
  fileCount.value = 0
  csv.value = null
  error.value = ''
  check.value = null
  partial.value = null
  progress.value = null
  busy.value = false
}

const reset = () => {
  claim()
  clearFile()
  fileName.value = ''
  csvSlug.value = ''
  done.value = null
  importing.value = false
  if (fileInput.value) fileInput.value.value = ''
}

const plural = (count, word) => `${count.toLocaleString()} ${word}${count === 1 ? '' : 's'}`

// licenseTexts, for a JSON file, are each license's original text, so it is sent exactly as written.
const useDocument = async (value, mine, licenseTexts) => {
  try {
    parts.value = splitImportDocument(value, licenseTexts ? { licenseTexts } : {})
  } catch (err) {
    error.value = err.message
    return
  }
  doc.value = value
  await runCheck(mine)
}

const pickFile = async (event) => {
  const mine = claim()
  const file = event.target.files?.[0]
  clearFile()
  fileName.value = file?.name || ''
  if (!file) return

  const text = await file.text()
  if (!owns(mine)) return // another file was chosen while this one was being read

  if (/\.csv$/i.test(file.name) || file.type === 'text/csv') {
    try {
      csv.value = describeCSV(text)
    } catch (err) {
      error.value = err.message
      return
    }
    fileCount.value = csv.value.rows.length
    const slugBefore = csvSlug.value
    if (!csv.value.hasSlugColumn && !csvSlug.value) {
      csvSlug.value = (slugs.value.find((slug) => slug.is_default) || slugs.value[0])?.name || ''
    }
    // A changed slug triggers the watcher below, which builds and checks the file itself.
    if (csvSlug.value === slugBefore) await buildFromCSV()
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
  fileCount.value = parsed.licenses.length
  await useDocument(parsed, mine, licenseSlices(text))
}

const buildFromCSV = async () => {
  const mine = claim()
  check.value = null
  error.value = ''
  doc.value = null
  parts.value = []
  if (!csv.value || (needsSlug.value && !csvSlug.value)) return
  let value
  try {
    value = csvToImportDocument(csv.value, csvSlug.value || undefined)
  } catch (err) {
    error.value = err.message
    return
  }
  await useDocument(value, mine)
}

watch(csvSlug, () => {
  if (csv.value) buildFromCSV()
})

// A 422 still carries a full import report, listing what is wrong with the part.
const sendPart = async (body, dryRun) => {
  try {
    const res = await licensesAPI.import(body, dryRun)
    return res.data
  } catch (err) {
    if (err?.response?.status === 422 && err.response.data?.errors) return err.response.data
    throw err
  }
}

const send = (dryRun, mine) =>
  sendInParts({
    doc: doc.value,
    parts: parts.value,
    dryRun,
    send: sendPart,
    onProgress: (part, of) => {
      if (owns(mine)) progress.value = of > 1 ? { part, of } : null
    },
  })

const runCheck = async (mine) => {
  busy.value = true
  error.value = ''
  try {
    const result = await send(true, mine)
    if (owns(mine)) check.value = result
  } catch (err) {
    if (owns(mine)) error.value = errorMessage(err, 'Could not check the file')
  } finally {
    if (owns(mine)) {
      busy.value = false
      progress.value = null
    }
  }
}

const runImport = async () => {
  const mine = generation
  busy.value = true
  importing.value = true
  error.value = ''
  partial.value = null
  let result = null
  try {
    result = await send(false, mine)
    if (!owns(mine)) return
    if (result.error_count > 0) {
      // Something changed since the check, e.g. a slug was archived. Show the new report, and say which
      // parts already went in: running the same file again later skips them.
      check.value = result
      if (result.imported > 0 || result.partsSent > 1) partial.value = result
      return
    }
    done.value = result
  } catch (err) {
    if (owns(mine)) error.value = errorMessage(err, 'Import failed')
  } finally {
    // Refresh the list whenever this import may have written anything, even if the drawer has since been
    // closed or reset. A failed request part-way through a multi-part file may also have written parts.
    if (!result || result.imported > 0) notifyLicensesChanged()
    if (owns(mine)) {
      busy.value = false
      importing.value = false
      progress.value = null
    }
  }
}

watch(
  () => props.open,
  (open) => {
    reset()
    if (open) loadSlugs()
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
          class="flex items-center gap-3 rounded-xl bg-surface-lowest px-4 py-3.5 shadow-ghost transition"
          :class="importing ? 'cursor-not-allowed opacity-60' : 'cursor-pointer hover:bg-surface-container'"
        >
          <FileUp class="h-5 w-5 shrink-0 text-ink-muted" :stroke-width="1.8" />
          <span class="min-w-0 flex-1">
            <span class="block truncate text-sm text-ink">{{ fileName || 'Choose a .json file' }}</span>
            <span v-if="fileCount" class="block font-label text-xs text-ink-faint">{{ plural(fileCount, 'license') }}</span>
          </span>
          <input ref="fileInput" type="file" accept=".json,application/json,.csv,text/csv" class="sr-only" :disabled="importing" @change="pickFile" />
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

      <p v-if="busy && !check" class="text-sm text-ink-muted">
        Checking file<template v-if="progress">, part {{ progress.part }} of {{ progress.of }}</template>…
      </p>

      <div v-if="check" class="space-y-3">
        <div v-if="check.error_count === 0" class="rounded-xl bg-surface-lowest p-4 shadow-ghost">
          <p class="text-sm font-medium text-ink-strong">
            <template v-if="check.imported > 0">Ready to import {{ plural(check.imported, 'license') }}</template>
            <template v-else>Nothing to import</template>
          </p>
          <p v-if="check.skipped > 0" class="mt-1 text-sm text-ink-muted">
            {{ plural(check.skipped, 'key') }} already {{ check.skipped === 1 ? 'exists' : 'exist' }} and will be skipped.
          </p>
          <p v-if="parts.length > 1 && check.imported > 0" class="mt-1 text-sm text-ink-muted">
            The file is larger than one request allows, so it will be sent in {{ parts.length }} parts.
          </p>
        </div>

        <div v-else class="rounded-xl bg-critical/10 p-4">
          <p class="flex items-center gap-2 text-sm font-medium text-critical">
            <TriangleAlert class="h-4 w-4" :stroke-width="2" />
            {{ plural(check.error_count, 'problem') }} found.
            <template v-if="!partial">Nothing was imported.</template>
          </p>
          <p v-if="partial" class="mt-2 text-xs leading-5 text-ink-soft">
            The import stopped at part {{ partial.partsSent }} of {{ partial.parts }}.
            {{ plural(partial.imported, 'license') }} from earlier parts {{ partial.imported === 1 ? 'was' : 'were' }} imported;
            nothing from part {{ partial.partsSent }} onwards was. Importing the fixed file again skips the licenses already in.
          </p>
          <ul class="mt-3 max-h-72 space-y-1.5 overflow-y-auto">
            <li v-for="(issue, i) in check.errors" :key="`${issue.index}-${i}`" class="text-xs leading-5 text-ink-soft">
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
          <template v-if="busy && check">Importing<template v-if="progress"> part {{ progress.part }} of {{ progress.of }}</template>…</template>
          <template v-else>{{ canImport ? `Import ${plural(check.imported, 'license')}` : 'Import' }}</template>
        </button>
      </template>
    </template>
  </UiDrawer>
</template>
