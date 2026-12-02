// Splits an import document into requests the server accepts, so an export of any size can be restored.
//
// POST /management/licenses/import takes at most MAX_LICENSES_PER_REQUEST licenses and 32 MiB per request
// (maxImportLicenses and maxImportBodyBytes in internal/api/management_license_transfer.go). A file within
// both limits is sent as one request, exactly as before. A larger file is cut into parts that each fit.

export const MAX_LICENSES_PER_REQUEST = 10000
// Below the server's 32 MiB so the envelope and any rounding never push a part over.
export const MAX_BYTES_PER_REQUEST = 30 * 1024 * 1024

const encoder = new TextEncoder()
const byteLength = (value) => encoder.encode(JSON.stringify(value)).length

// Returns [{ offset, body }], where body is the JSON text to send and offset is the file position of the
// part's first license, used to report errors against the whole file. Fields besides licenses (format,
// version) are copied into every part so the server still checks them.
export const splitImportDocument = (doc, { maxLicenses = MAX_LICENSES_PER_REQUEST, maxBytes = MAX_BYTES_PER_REQUEST } = {}) => {
  const { licenses, exported_at: _exportedAt, ...header } = doc
  const envelopeBytes = byteLength({ ...header, licenses: [] })

  const parts = []
  let current = []
  let currentBytes = envelopeBytes
  let offset = 0

  licenses.forEach((license, idx) => {
    const size = byteLength(license) + 1 // + the comma between licenses
    if (envelopeBytes + size > maxBytes) {
      throw new Error(`License ${idx} is too large to import on its own (${size.toLocaleString()} bytes).`)
    }
    if (current.length > 0 && (current.length >= maxLicenses || currentBytes + size > maxBytes)) {
      parts.push({ offset, licenses: current })
      offset = idx
      current = []
      currentBytes = envelopeBytes
    }
    current.push(license)
    currentBytes += size
  })
  if (current.length > 0) parts.push({ offset, licenses: current })

  return parts.map((part) => ({ offset: part.offset, body: JSON.stringify({ ...header, licenses: part.licenses }) }))
}

// The server finds duplicate keys within a request. Across parts it cannot: the second copy would just be
// skipped as already existing. Report those here, worded like the server's own message.
export const crossPartDuplicates = (doc, parts) => {
  const partStarts = parts.map((part) => part.offset)
  const partOf = (idx) => {
    let part = 0
    while (part + 1 < partStarts.length && partStarts[part + 1] <= idx) part++
    return part
  }

  const firstSeen = new Map()
  const issues = []
  doc.licenses.forEach((license, idx) => {
    const key = typeof license?.license_key === 'string' ? license.license_key.trim() : ''
    if (!key) return
    if (!firstSeen.has(key)) {
      firstSeen.set(key, idx)
      return
    }
    const first = firstSeen.get(key)
    if (partOf(first) !== partOf(idx)) {
      issues.push({ index: idx, license_key: key, message: `license_key duplicates licenses[${first}]` })
    }
  })
  return issues
}

const MAX_LISTED = 100

const emptyReport = (dryRun, total) => ({
  dry_run: dryRun,
  total,
  imported: 0,
  skipped: 0,
  skipped_licenses: [],
  error_count: 0,
  errors: [],
})

// Adds one part's server report to the running report for the whole file, moving indexes to file positions.
export const mergeReport = (report, partReport, offset) => {
  const shift = (issue) => ({ ...issue, index: issue.index + offset })
  report.imported += partReport.imported || 0
  report.skipped += partReport.skipped || 0
  report.error_count += partReport.error_count || 0
  report.skipped_licenses.push(...(partReport.skipped_licenses || []).map(shift))
  report.errors.push(...(partReport.errors || []).map(shift))
  report.skipped_licenses = report.skipped_licenses.slice(0, MAX_LISTED)
  report.errors = report.errors.sort((a, b) => a.index - b.index).slice(0, MAX_LISTED)
  return report
}

// Sends every part in order and returns one report for the whole file.
// send(body, dryRun) must resolve to the server's report, including for 422 responses.
// A dry run checks every part. A real import stops at the first part with errors; parts before it stay
// imported, which is safe because importing the same file again skips keys that already exist.
export const runImport = async ({ doc, parts, dryRun, send, onProgress = () => {} }) => {
  const report = emptyReport(dryRun, doc.licenses.length)
  const duplicates = crossPartDuplicates(doc, parts)
  if (duplicates.length > 0) {
    mergeReport(report, { error_count: duplicates.length, errors: duplicates }, 0)
    if (!dryRun) return { ...report, parts: parts.length, partsSent: 0 }
  }

  let partsSent = 0
  for (const part of parts) {
    onProgress(partsSent + 1, parts.length)
    const partReport = await send(part.body, dryRun)
    mergeReport(report, partReport, part.offset)
    partsSent++
    if (!dryRun && partReport.error_count > 0) break
  }
  return { ...report, parts: parts.length, partsSent }
}
