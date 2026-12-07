import type {
  DatabaseConnection, DatabaseExecution, DatabaseTransaction, GridState, SQLHistoryEntry, SQLResult,
} from '@/apis/databases'
import type { SavedDrafts } from '@/sqlDrafts'
import { copy, json, missing, problem, unchanged, unavailable, type DemoRequest } from './http'

type Cell = string | null
type Order = [id: string, date: string, quantity: string, note: Cell]
type Transaction = { view: DatabaseTransaction; base: number; orders: Order[] }
type Query = { result: SQLResult; orderIDs?: string[] }
type Execution = {
  view: DatabaseExecution
  sql: string
  transaction?: Transaction
  orderIDs?: string[]
  generation: number
  dataVersion: number
}

export const bookshopDB = '21'
export const bookshopCampaign = { start: '2026-11-24', end: '2026-12-01' } as const
export const reportCutoff = '2026-11-29'
const reportBooks = 43
const stamp = (seconds = 0) => new Date(Date.now() + seconds * 1000).toISOString()
const ordersSQL = 'SELECT * FROM public.orders ORDER BY order_id;'
const totalSQL = 'SELECT SUM(quantity) AS books_sold FROM public.orders;'
const initialOrders: Order[] = [
  ['1001', '2026-11-24', '16', 'Early access'],
  ['1002', '2026-11-25', '4', null],
  ['1003', '2026-11-26', '7', 'In store'],
  ['1004', '2026-11-27', '3', 'Online'],
  ['1005', '2026-11-28', '5', 'Online'],
  ['1006', '2026-11-29', '8', 'In store'],
  ['1007', '2026-11-30', '8', 'Online'],
  ['1008', '2026-12-01', '5', 'Online'],
]
let orders = structuredClone(initialOrders)
let version = 0
let nextID = 0
const transactions = new Map<string, Transaction>()
const executions = new Map<string, Execution>()
let workspace: SavedDrafts | undefined

const orderColumns = ['order_id', 'order_date', 'quantity', 'note']
const reportColumns = ['report_name', 'cutoff_date', 'reported_books']
export const bookshopConnection = (): DatabaseConnection => ({
  id: bookshopDB, name: copy('Trailhead Books', '山径书店'), database: 'bookshop',
  engine: 'postgres', address: '192.0.2.12', port: 5432, username: 'bookshop_demo',
  tls_mode: 'require', version: '1', access: 'read_write', created_at: '2026-11-09T00:00:00Z',
})

function result(columns: string[], rows: Cell[][]): SQLResult {
  return { columns, rows, affected: String(rows.length), elapsed_ms: 4, truncated: false, message: '' }
}

function seedDrafts(): SavedDrafts {
  return {
    revision: 0,
    active: 'first',
    tabs: [
      { id: 'first', title: copy('Orders', '订单明细'), sql: ordersSQL },
      { id: 'total', title: copy('Sales total', '销量合计'), sql: totalSQL },
      { id: 'report', title: copy('Report snapshot', '报表快照'), sql: 'SELECT * FROM reporting.sales_report;' },
    ],
  }
}

export function bookshopMetadata(kind: string | null, schema?: string | null, table?: string | null) {
  if (kind === 'schemas') return result(['schema_name'], [['public'], ['reporting']])
  if (kind === 'tables') return result(['table_schema', 'table_name', 'table_type'], [
    ['public', 'orders', 'BASE TABLE'],
    ['reporting', 'sales_report', 'BASE TABLE'],
  ])
  const isOrders = schema === 'public' && table === 'orders'
  const isReport = schema === 'reporting' && table === 'sales_report'
  if (!isOrders && !isReport) return
  const columns = isOrders ? orderColumns : reportColumns
  const types = isOrders ? ['integer', 'date', 'integer', 'text'] : ['text', 'date', 'integer']
  if (kind === 'columns') return result(['column_name', 'data_type', 'is_nullable'], columns.map((name, index) => [
    name, types[index], name === 'note' ? 'YES' : 'NO',
  ]))
  if (kind === 'indexes') return result(['index_name', 'definition'], isOrders
    ? [['orders_pkey', 'CREATE UNIQUE INDEX orders_pkey ON public.orders USING btree (order_id)']]
    : [])
  if (kind === 'ddl') {
    const table = isOrders ? 'public.orders' : 'reporting.sales_report'
    const fields = columns.map((name, index) => `  ${name} ${types[index]}${name === 'note' ? '' : ' NOT NULL'}`)
    if (isOrders) fields.push('  PRIMARY KEY (order_id)')
    return result(['definition'], [[`CREATE TABLE ${table} (\n${fields.join(',\n')}\n);`]])
  }
}

function query(sql: string, source: Order[]): Query | undefined {
  // The demo only recognizes this bounded SELECT grammar for the two fixture tables.
  const statement = sql.trim().replace(/;$/, '').replace(/"([a-z_]+)"/gi, '$1').toLowerCase()
  if (/^select\s+1$/.test(statement)) return { result: result(['?column?'], [['1']]) }
  const parsed = statement.match(/^select\s+([a-z0-9_,\s*()]+)\s+from\s+((?:public\.)?orders|(?:reporting\.)?sales_report)(?:\s+where\s+order_date\s*(?:(>=|>|=|<=|<)\s*'(\d{4}-\d{2}-\d{2})'|between\s+'(\d{4}-\d{2}-\d{2})'\s+and\s+'(\d{4}-\d{2}-\d{2})'))?(?:\s+order\s+by\s+([a-z_]+)(?:\s+(asc|desc))?)?(?:\s+limit\s+(\d{1,4}))?$/)
  if (!parsed) return
  const [, projection, table, operator, date, fromDate, throughDate, orderBy, direction, limit] = parsed
  const isOrders = table.endsWith('orders')
  const columns = isOrders ? orderColumns : reportColumns
  if (((operator || fromDate) && !isOrders) || (orderBy && !columns.includes(orderBy))) return
  let rows: Cell[][] = isOrders ? [...source] : [['November campaign', reportCutoff, String(reportBooks)]]
  if (fromDate) {
    rows = rows.filter(([, value]) => Boolean(value && value >= fromDate && value <= throughDate))
  } else if (operator) {
    rows = rows.filter(([, value]) => {
      if (!value) return false
      if (operator === '>') return value > date
      if (operator === '>=') return value >= date
      if (operator === '<') return value < date
      if (operator === '<=') return value <= date
      return value === date
    })
  }
  const aggregate = projection.trim().match(/^(count\s*\(\s*\*\s*\)|sum\s*\(\s*quantity\s*\))(?:\s+as\s+([a-z_]+))?$/)
  if (aggregate) {
    const isCount = aggregate[1].startsWith('count')
    if (!isCount && !isOrders) return
    const total = isCount ? rows.length : rows.reduce((sum, row) => sum + Number(row[2]), 0)
    return { result: result([aggregate[2] ?? (isCount ? 'count' : 'sum')], limit === '0' ? [] : [[isCount || rows.length ? String(total) : null]]) }
  }
  if (orderBy) {
    const column = columns.indexOf(orderBy)
    const descending = direction === 'desc'
    rows.sort((left, right) => {
      const leftValue = left[column]
      const rightValue = right[column]
      if (leftValue === rightValue) return 0
      if (leftValue === null) return descending ? -1 : 1
      if (rightValue === null) return descending ? 1 : -1
      const comparison = leftValue.localeCompare(rightValue, 'en', { numeric: true })
      return descending ? -comparison : comparison
    })
  }
  if (limit !== undefined) rows = rows.slice(0, Number(limit))
  const selected = projection.trim() === '*' ? columns : projection.split(',').map(name => name.trim())
  if (selected.some(column => !columns.includes(column))) return
  return {
    result: result(selected, rows.map(row => selected.map(name => row[columns.indexOf(name)]))),
    orderIDs: isOrders && selected === orderColumns ? rows.map(row => String(row[0])) : undefined,
  }
}

// The standalone read-only tool sees only the committed rows, just like auto-commit queries.
export function queryBookshop(sql: string): SQLResult {
  const selected = query(sql, orders)
  if (!selected) throw new Error('Unsupported bookshop fixture query')
  return { ...selected.result, command_tag: `SELECT ${selected.result.rows.length}` }
}

function sqlUnavailable() {
  return problem(copy(
    'The demo supports SELECT on orders and sales_report, COUNT(*) and SUM(quantity). Use the result grid to edit orders.',
    '演示支持查询 orders 和 sales_report，以及 COUNT(*) 和 SUM(quantity)。修改订单请使用结果表格。',
  ))
}

function prepare(sql: string, transaction?: Transaction) {
  const prepared = query(sql, transaction?.orders ?? orders)
  if (!prepared) return sqlUnavailable()
  const id = String(++nextID)
  const view: DatabaseExecution = {
    id, connection_id: bookshopDB, status: 'prepared', requires_confirmation: false,
    digest: `query-${id}`, expires_at: stamp(60),
  }
  executions.set(id, { view, sql, transaction, generation: 0, dataVersion: version })
  return json(view)
}

function confirm(execution: Execution) {
  const { view, transaction } = execution
  if (view.status !== 'prepared') return unchanged()
  if (transaction && transaction.view.state !== 'active') return missing()
  const output = query(execution.sql, transaction?.orders ?? orders)
  if (!output) return sqlUnavailable()
  view.status = 'succeeded'
  view.result = { ...output.result, command_tag: 'SELECT', statement_sql: execution.sql }
  execution.orderIDs = output.orderIDs
  execution.dataVersion = transaction ? Number(transaction.view.revision) : version
  if (transaction) view.result.transaction_id = transaction.view.id
  if (output.orderIDs?.length) view.result.grid = {
    id: `page-${view.id}`, statement: 0, execution: view.id, transaction: transaction?.view.id,
  }
  return unchanged()
}

function grid(execution: Execution, operation: string, body: DemoRequest['body']) {
  const { view, transaction, orderIDs } = execution
  if (!orderIDs || !view.result?.grid || body.page !== view.result.grid.id || body.statement !== 0) return missing()
  const writable = transaction
    ? transaction.view.state === 'active' && execution.dataVersion === Number(transaction.view.revision)
    : execution.dataVersion === version
  const state: GridState = { writable: writable ? [2, 3] : null, generation: execution.generation }
  if (operation === 'inspect') return json(state)
  if (!writable || body.generation !== execution.generation) {
    return problem(copy('The rows changed. Run the query again.', '订单已变更，请重新查询。'), 409, 'grid_stale')
  }
  if (!Array.isArray(body.changes)) return unavailable()
  const updated = structuredClone(transaction?.orders ?? orders)
  const rows: NonNullable<GridState['rows']> = {}
  for (const change of body.changes) {
    const id = orderIDs[change?.row]
    const row = updated.find(item => item[0] === id)
    if (!row || !change.cells || typeof change.cells !== 'object') return unavailable()
    for (const [column, value] of Object.entries(change.cells)) {
      if (column === '3' && (value === null || (typeof value === 'string' && value.length <= 240))) row[3] = value
      else if (column === '2' && typeof value === 'string' && /^\d{1,4}$/.test(value)) row[2] = value
      else return problem(copy('Enter a whole quantity or a note of up to 240 characters.', '请输入整数数量或不超过 240 个字符的备注。'), 422, 'grid_rejected')
    }
    rows[change.row] = row
  }
  if (transaction) {
    transaction.orders = updated
    transaction.view.updated_rows = String(Number(transaction.view.updated_rows) + Object.keys(rows).length)
    transaction.view.revision = String(++execution.dataVersion)
    transaction.view.sql_sequence = String(Number(transaction.view.sql_sequence) + 1)
  } else {
    orders = updated
    execution.dataVersion = ++version
  }
  Object.entries(rows).forEach(([index, row]) => { view.result!.rows[Number(index)] = row })
  return json({ ...state, generation: ++execution.generation, rows })
}

function begin() {
  const active = [...transactions.values()].find(transaction => transaction.view.state === 'active')
  if (active) return json(active.view)
  const id = String(++nextID)
  const view: DatabaseTransaction = {
    id, connection_id: bookshopDB, state: 'active', native_state: 'in_transaction',
    revision: '1', sql_sequence: '0', updated_rows: '0', affected_known: true,
    lease_until: stamp(3600), started_at: stamp(),
  }
  transactions.set(id, { view, base: version, orders: structuredClone(orders) })
  return json(view)
}

function end(transaction: Transaction, commit: boolean, body: DemoRequest['body']) {
  const { view } = transaction
  if (view.state !== 'active') return json(view)
  if (body.confirmed !== true || body.revision !== view.revision) return unavailable()
  if (commit && transaction.base !== version) {
    return problem(copy('The ledger changed during this transaction. Roll back and try again.', '事务期间订单已变更。请回滚后重试。'), 409)
  }
  if (commit) {
    orders = transaction.orders
    version++
  }
  view.state = commit ? 'committed' : 'rolled_back'
  view.outcome = commit ? 'commit_acknowledged' : 'rollback_acknowledged'
  view.finished_at = stamp()
  return json(view)
}

export function databaseSocket(url: URL) {
  const id = url.pathname.match(/^\/api\/database-transactions\/(\d+)\/connection$/)?.[1]
  return !!id && transactions.get(id)?.view.state === 'active'
}

export function databaseRequest({ url, method, body }: DemoRequest): Response | undefined {
  if (method === 'GET' && url.pathname === '/api/databases') return json([bookshopConnection()])
  const root = `/api/databases/${bookshopDB}/`
  if (url.pathname.startsWith(root)) {
    const operation = url.pathname.slice(root.length)
    if (operation === 'metadata' && method === 'GET') {
      const { searchParams } = url
      return json(bookshopMetadata(searchParams.get('kind'), searchParams.get('schema'), searchParams.get('table')) ?? result([], []))
    }
    if (operation === 'test' && method === 'POST') return json({ ok: true, server_version: '17.3' })
    if (operation === 'transactions' && method === 'POST') return begin()
    if (operation === 'query-workspace') {
      workspace ??= seedDrafts()
      if (method === 'GET') return json(workspace)
      if (method !== 'PUT') return unavailable()
      if (body.revision !== workspace.revision) return problem('Query tabs changed.', 409)
      workspace = {
        revision: workspace.revision + 1,
        active: String(body.active ?? ''),
        tabs: body.tabs as SavedDrafts['tabs'],
      }
      return json({ revision: workspace.revision })
    }
    if (operation === 'execution-history' && method === 'GET') {
      const entries = [...executions.values()].reverse().flatMap(({ view, sql }) => {
        if (view.status !== 'succeeded') return []
        return [{ id: view.id, status: view.status, preview: sql, created_at: view.expires_at, elapsed_ms: 4 } satisfies SQLHistoryEntry]
      })
      return json({ entries, more: false })
    }
    if (operation.startsWith('execution-history/') && method === 'GET') {
      const execution = executions.get(operation.split('/')[1])
      return execution ? json({ sql: execution.sql }) : missing()
    }
    if ((operation === 'sql-plan' || operation === 'executions') && method === 'POST') {
      const sql = String(body.sql ?? '')
      if (operation === 'sql-plan') return query(sql, orders)
        ? json({ has_controls: false, steps: [{ sql, kind: 'sql' }] }) : sqlUnavailable()
      const transaction = body.transaction_id === undefined ? undefined : transactions.get(String(body.transaction_id))
      if (body.transaction_id !== undefined && transaction?.view.state !== 'active') return missing()
      return prepare(sql, transaction)
    }
  }
  const txnPath = url.pathname.match(/^\/api\/database-transactions\/(\d+)(?:\/(commit|rollback))?$/)
  if (txnPath) {
    const transaction = transactions.get(txnPath[1])
    if (!transaction) return missing()
    if (method === 'GET' && !txnPath[2]) return json(transaction.view)
    if (method === 'POST' && txnPath[2]) return end(transaction, txnPath[2] === 'commit', body)
  }
  const sqlPath = url.pathname.match(/^\/api\/database-executions\/(\d+)(?:\/(confirm|cancel|grid\/(?:inspect|save)))?$/)
  if (sqlPath) {
    const execution = executions.get(sqlPath[1])
    if (!execution) return missing()
    if (method === 'GET' && !sqlPath[2]) return json(execution.view)
    if (method === 'POST' && sqlPath[2] === 'confirm' && body.digest === execution.view.digest) return confirm(execution)
    if (method === 'POST' && sqlPath[2] === 'cancel') {
      if (execution.view.status === 'prepared') execution.view.status = 'expired'
      return unchanged()
    }
    if (method === 'POST' && sqlPath[2]?.startsWith('grid/')) return grid(execution, sqlPath[2].slice(5), body)
  }
}
