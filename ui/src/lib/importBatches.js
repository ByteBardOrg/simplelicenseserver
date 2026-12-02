// Splits an import document into requests the server accepts, so an export of any size can be restored.
//
// POST /management/licenses/import takes at most MAX_LICENSES_PER_REQUEST licenses and MAX_BYTES_PER_REQUEST
// bytes per request (maxImportLicenses and maxImportBodyBytes in internal/api/management_license_transfer.go).
// A file within both limits is sent as one request. A larger one is cut into parts that each fit. Part sizes
// are counted exactly, so the UI accepts every license the server would: a license fails here only if it
// cannot fit in a request on its own, which the server would refuse too.
//
// Licenses from a JSON file are sent as their original text, never re-serialized: JSON.parse would round
// integers beyond 2^53 (an order ID in metadata, say), and the server keeps those exactly.

export const MAX_LICENSES_PER_REQUEST = 10000
export const MAX_BYTES_PER_REQUEST = 32 * 1024 * 1024

const encoder = new TextEncoder()
const byteLength = (text) => encoder.encode(text).length

// licenseSlices returns the source text of each element of the top-level "licenses" array of a JSON
// document that JSON.parse has already accepted, so the text is known to be valid. Like JSON.parse, it
// uses the last "licenses" key if there are several.
export const licenseSlices = (text) => {
  let i = 0
  const n = text.length
  const skipWhitespace = () => {
    while (i < n && (text[i] === ' ' || text[i] === '\t' || text[i] === '\n' || text[i] === '\r')) i++
  }
  const skipString = () => {
    i++ // opening quote
    while (text[i] !== '"') i += text[i] === '\\' ? 2 : 1
    i++ // closing quote
  }
  const skipValue = () => {
    const first = text[i]
    if (first === '"') return skipString()
    if (first === '{' || first === '[') {
      let depth = 0
      do {
        const ch = text[i]
        if (ch === '"') {
          skipString()
          continue
        }
        if (ch === '{' || ch === '[') depth++
        else if (ch === '}' || ch === ']') depth--
        i++
      } while (depth > 0)
      return
    }
    while (i < n && !',}] \t\n\r'.includes(text[i])) i++ // number, true, false or null
  }

  let slices = null
  skipWhitespace()
  if (text[i] !== '{') return null
  i++
  skipWhitespace()
  while (text[i] !== '}') {
    const keyStart = i
    skipString()
    const key = JSON.parse(text.slice(keyStart, i))
    skipWhitespace()
    i++ // colon
    skipWhitespace()
    if (key === 'licenses' && text[i] === '[') {
      slices = []
      i++
      skipWhitespace()
      while (text[i] !== ']') {
        const start = i
        skipValue()
        slices.push(text.slice(start, i))
        skipWhitespace()
        if (text[i] === ',') {
          i++
          skipWhitespace()
        }
      }
      i++ // closing bracket
    } else {
      skipValue()
    }
    skipWhitespace()
    if (text[i] === ',') {
      i++
      skipWhitespace()
    }
  }
  return slices
}

// Returns [{ offset, body }], where body is the JSON text to send and offset is the file position of the
// part's first license, used to report errors against the whole file. Top-level fields besides licenses
// (format, version) are copied into every part so the server still checks them; exported_at is dropped.
// licenseTexts are the licenses' JSON texts; they default to re-serializing doc.licenses (fine for CSV,
// whose values are all strings).
export const splitImportDocument = (
  doc,
  { licenseTexts = doc.licenses.map((license) => JSON.stringify(license)), maxLicenses = MAX_LICENSES_PER_REQUEST, maxBytes = MAX_BYTES_PER_REQUEST } = {},
) => {
  if (licenseTexts.length !== doc.licenses.length) {
    throw new Error('Could not read the licenses in this file.')
  }
  const { licenses: _licenses, exported_at: _exportedAt, ...header } = doc
  const head = JSON.stringify(header)
  const prefix = head === '{}' ? '{"licenses":[' : `${head.slice(0, -1)},"licenses":[`
  const suffix = ']}'
  const envelopeBytes = byteLength(prefix) + byteLength(suffix)

  const parts = []
  let current = []
  let currentBytes = envelopeBytes
  let offset = 0

  licenseTexts.forEach((licenseText, idx) => {
    const size = byteLength(licenseText)
    if (envelopeBytes + size > maxBytes) {
      throw new Error(
        `License ${idx} is too large to import: on its own it needs ${(envelopeBytes + size).toLocaleString()} bytes, and one request may be at most ${maxBytes.toLocaleString()}.`,
      )
    }
    const added = current.length > 0 ? size + 1 : size // + the comma before it
    if (current.length > 0 && (current.length >= maxLicenses || currentBytes + added > maxBytes)) {
      parts.push({ offset, texts: current })
      offset = idx
      current = []
      currentBytes = envelopeBytes
    }
    currentBytes += current.length > 0 ? size + 1 : size
    current.push(licenseText)
  })
  if (current.length > 0) parts.push({ offset, texts: current })

  return parts.map((part) => ({ offset: part.offset, body: `${prefix}${part.texts.join(',')}${suffix}` }))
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
