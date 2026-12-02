// Turns a CSV of licenses (for example a LemonSqueezy license key export) into the server's import format.
//
// Recognised columns, matched case-insensitively with spaces treated as underscores:
//   key / license_key                  -> license_key
//   activation_limit / max_activations -> max_activations (blank means the slug's default)
//   created_at, expires_at             -> kept as timestamps
//   status                             -> LemonSqueezy's "disabled" becomes "revoked"
//   slug                               -> per-row slug; otherwise the slug picked in the UI applies
//   fingerprints / fingerprint         -> active devices; several per cell separated by ; , | or spaces.
//                                         Each must be exactly the value the app sends as its fingerprint.
// Every other non-empty column (email, order_id, instances_count, …) is stored in the license metadata.

const columnAliases = {
  key: 'license_key',
  license_key: 'license_key',
  licence_key: 'license_key',
  activation_limit: 'max_activations',
  max_activations: 'max_activations',
  created_at: 'created_at',
  expires_at: 'expires_at',
  status: 'status',
  slug: 'slug',
  fingerprint: 'fingerprints',
  fingerprints: 'fingerprints',
}

// RFC 4180: quoted fields may hold commas, newlines and "" for a literal quote.
// Each returned row carries .line, the file line it starts on, so problems can point at the right place
// even when values span several lines or blank lines are skipped.
export const parseCSV = (text) => {
  const rows = []
  let row = []
  let field = ''
  let quoted = false
  let line = 1
  let rowLine = 1
  let quoteLine = 1
  const input = text.replace(/^﻿/, '')

  for (let i = 0; i < input.length; i++) {
    const ch = input[i]
    if (quoted) {
      if (ch === '"' && input[i + 1] === '"') {
        field += '"'
        i++
      } else if (ch === '"') {
        quoted = false
      } else {
        if (ch === '\n' || (ch === '\r' && input[i + 1] !== '\n')) line++
        field += ch
      }
    } else if (ch === '"') {
      quoted = true
      quoteLine = line
    } else if (ch === ',') {
      row.push(field)
      field = ''
    } else if (ch === '\n' || ch === '\r') {
      if (ch === '\r' && input[i + 1] === '\n') i++
      row.push(field)
      row.line = rowLine
      rows.push(row)
      row = []
      field = ''
      line++
      rowLine = line
    } else {
      field += ch
    }
  }
  if (quoted) {
    // An opening quote that never closes would otherwise swallow every following row into one cell.
    throw new Error(`The CSV has a quoted value starting on line ${quoteLine} that never ends: check for a missing closing quote (").`)
  }
  if (field !== '' || row.length > 0) {
    row.push(field)
    row.line = rowLine
    rows.push(row)
  }

  return rows.filter((r) => r.some((cell) => cell.trim() !== ''))
}

const normalizeHeader = (header) => header.trim().toLowerCase().replace(/[\s-]+/g, '_')

// Accepts RFC3339 as is, reads "2024-03-12 10:22:33" (no zone) as UTC, and otherwise tries Date.
// Anything unreadable is passed through so the server reports it against the right row.
const toTimestamp = (raw) => {
  const value = raw.trim()
  if (!value) return null
  if (/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$/.test(value)) return value
  const naive = value.match(/^(\d{4}-\d{2}-\d{2})[ T](\d{2}:\d{2})(:\d{2}(\.\d+)?)?$/)
  if (naive) return `${naive[1]}T${naive[2]}${naive[3] || ':00'}Z`
  if (/^\d{4}-\d{2}-\d{2}$/.test(value)) return `${value}T00:00:00Z`
  const parsed = new Date(value)
  return Number.isNaN(parsed.getTime()) ? value : parsed.toISOString().replace('.000Z', 'Z')
}

export const describeCSV = (text) => {
  const rows = parseCSV(text)
  if (rows.length < 2) throw new Error('The CSV needs a header row and at least one license.')
  const headers = rows[0].map(normalizeHeader)
  if (!headers.some((h) => columnAliases[h] === 'license_key')) {
    throw new Error('The CSV needs a "key" or "license_key" column.')
  }
  return {
    rows: rows.slice(1),
    headers,
    hasSlugColumn: headers.some((h) => columnAliases[h] === 'slug'),
    metadataColumns: headers.filter((h) => h && !columnAliases[h]),
  }
}

export const csvToImportDocument = ({ rows, headers }, defaultSlug) => {
  const problems = []
  const licenses = rows.map((cells) => {
    const license = { license_key: '', slug: defaultSlug, metadata: {} }
    headers.forEach((header, idx) => {
      const raw = (cells[idx] ?? '').trim()
      if (!header || raw === '') return
      const field = columnAliases[header]
      switch (field) {
        case 'license_key':
        case 'slug':
          license[field] = raw
          break
        case 'max_activations': {
          // Blank cells are skipped above, so the slug's seat count applies to them.
          if (!/^\d+$/.test(raw) || Number(raw) < 1) {
            problems.push(`Line ${cells.line}: ${header} "${raw}" must be a whole number of at least 1, or blank to use the slug's seat count.`)
            break
          }
          license.max_activations = Number(raw)
          break
        }
        case 'created_at':
        case 'expires_at':
          license[field] = toTimestamp(raw)
          break
        case 'fingerprints': {
          const fingerprints = raw.split(/[;,|\s]+/).filter(Boolean)
          license.activations = [...(license.activations || []), ...fingerprints.map((fingerprint) => ({ fingerprint }))]
          break
        }
        case 'status': {
          const status = raw.toLowerCase()
          license.status = status === 'disabled' ? 'revoked' : status
          break
        }
        default:
          license.metadata[header] = raw
      }
    })
    return license
  })

  if (problems.length > 0) {
    const shown = problems.slice(0, 5).join(' ')
    const more = problems.length > 5 ? ` …and ${problems.length - 5} more.` : ''
    throw new Error(`${shown}${more}`)
  }
  return { licenses }
}
