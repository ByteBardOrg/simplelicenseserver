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
export const parseCSV = (text) => {
  const rows = []
  let row = []
  let field = ''
  let quoted = false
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
        field += ch
      }
    } else if (ch === '"') {
      quoted = true
    } else if (ch === ',') {
      row.push(field)
      field = ''
    } else if (ch === '\n' || ch === '\r') {
      if (ch === '\r' && input[i + 1] === '\n') i++
      row.push(field)
      rows.push(row)
      row = []
      field = ''
    } else {
      field += ch
    }
  }
  if (field !== '' || row.length > 0) {
    row.push(field)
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
  const naive = value.match(/^(\d{4}-\d{2}-\d{2})[ T](\d{2}:\d{2}(:\d{2})?)(\.\d+)?$/)
  if (naive) return `${naive[1]}T${naive[2]}${naive[3] ? '' : ':00'}Z`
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

export const csvToImportDocument = ({ rows, headers }, defaultSlug) => ({
  licenses: rows.map((cells) => {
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
          // Non-numbers are passed through so the server reports them against the row.
          const n = Number(raw)
          license.max_activations = Number.isInteger(n) ? n : raw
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
  }),
})
