import type { GatewayPath } from './gateways'
import request from '@/utils/request'
import { tr } from '@/i18n'

export type DatabaseAccess = 'none' | 'read_only' | 'read_write'

export const databaseAccessLabel = (access: DatabaseAccess) => tr(({
  none: 'database.databasesView.wuPermission',
  read_only: 'database.databasesView.readOnlyAccess',
  read_write: 'database.databasesView.readWriteAccess',
} as const)[access])

export interface DatabaseGrantEdit {
  id: string
  expected: DatabaseAccess
  access: DatabaseAccess
}

export type DatabaseEngine = 'postgres' | 'mysql' | 'mariadb' | 'oracle'

export const databaseEngineLabel = (engine: DatabaseEngine) => ({
  postgres: 'PostgreSQL', mysql: 'MySQL', mariadb: 'MariaDB', oracle: 'Oracle',
})[engine] ?? engine

export interface DatabaseConnection {
  gateway?: GatewayPath
  id: string
  name: string
  engine: DatabaseEngine
  address: string
  port: number
  database: string
  username: string
  tls_mode: 'verify-full' | 'require' | 'disable'
  oracle_mode?: '' | 'thin' | 'thick'
  oracle_client_profile?: string
  jdbc_driver_id?: string
  sql_capability?: 'full' | 'manual' | 'unavailable'
  version: string
  access: Exclude<DatabaseAccess, 'none'>
  created_at: string
}

export interface DatabaseTestResult {
  ok: true
  server_version?: string
}

export interface SQLHistoryEntry {
  id: string
  preview: string
  status: 'succeeded' | 'running' | 'failed' | 'unknown' | 'partial'
  database_error?: boolean
  created_at: string
  started_at?: string
  elapsed_ms?: number
}

export interface DatabaseInput {
  gateway?: GatewayPath
  name: string
  engine: DatabaseEngine
  address: string
  port: number
  database: string
  username: string
  tls_mode: 'verify-full' | 'require' | 'disable'
  oracle_mode?: '' | 'thin' | 'thick'
  oracle_client_profile?: string
  jdbc_driver_id?: string
  password?: string
}

export interface DatabaseDriver {
  id: string
  engine: DatabaseEngine
  version: string
  status: 'missing' | 'installed' | 'damaged'
  licenses: string[]
  executable: boolean
  can_download: boolean
}

export interface GridPage {
  id: string
  statement: number
  execution: string
  transaction?: string
}

export interface GridState {
  writable: number[] | null
  generation: number
  rows?: Record<number, (string | null)[]>
}

export interface SQLResult {
  grid?: GridPage
  insert_target?: { schema: string; table: string; columns: { name: string; type: string }[] }
  returning?: boolean
  reread_available?: boolean
  reread_requires_confirmation?: boolean
  reexecuted?: boolean
  read_offset?: string
  read_limit?: number
  read_execution_id?: string
  read_statement_index?: number
  cursor_id?: string
  cursor_execution_id?: string
  cursor_page?: string
  can_fetch_more?: boolean
  paged?: boolean
  update_count_reported?: boolean
  server_version?: string
  transaction_state?: string
  transaction_id?: string
  statement_label?: string
  statement_sql?: string
  statement_count?: number
  updated_rows?: string
  started_at?: string
  finished_at?: string
  statement_index?: number
  command_tag?: string
  result_sets?: SQLResult[]
  column_comments?: string[]
  columns: string[]
  rows: (string | null)[][]
  affected: string
  truncated: boolean
  elapsed_ms: number
  message: string
  error_severity?: string
  error_message?: string
  error_detail?: string
  error_hint?: string
  error_code?: string
  error_position?: number
}

export interface SQLPlan {
  has_controls: boolean
  steps: { sql: string; kind: 'sql' | 'begin' | 'commit' | 'rollback' | 'unsupported'; message?: string; join_with_next?: '\n' }[]
}

export interface DatabaseExecution {
  unfiltered_write?: boolean
  reexecution?: { sql: string; action: string; returning: boolean; manual: boolean }
  requires_confirmation: boolean
  id: string
  connection_id: string
  status: 'prepared' | 'running' | 'succeeded' | 'failed' | 'unknown' | 'expired'
  digest: string
  expires_at: string
  result?: SQLResult
}

export interface DatabaseGrant {
  user_id: string
  access: Exclude<DatabaseAccess, 'none'>
}

export interface DatabaseTransaction {
  started_at?: string
  finished_at?: string
  elapsed_ms?: number
  id: string
  connection_id: string
  revision: string
  state: string
  outcome?: string
  native_state?: string
  sql_sequence?: string
  updated_rows: string
  affected_known: boolean
  lease_until: string
  message?: string
}

export const databaseApi = {
  inspectGrid: (grid: GridPage) => request<GridState>({
    url: `/api/database-executions/${grid.execution}/grid/inspect`,
    method: 'POST',
    data: { page: grid.id, statement: grid.statement },
  }),
  saveGrid: (grid: GridPage, generation: number, changes: { row: number; cells: Record<number, string | null> }[]) =>
    request<GridState>({
      url: `/api/database-executions/${grid.execution}/grid/save`,
      method: 'POST',
      timeout: 35000,
      data: { page: grid.id, statement: grid.statement, generation, changes },
    }),
  prepareResultRead: (execution: string, statementIndex: number, action: 'next' | 'all' | 'refresh') =>
    request<DatabaseExecution>({
      url: `/api/database-executions/${execution}/result-read`,
      method: 'POST',
      data: { statement_index: statementIndex, action },
    }),
  fetchCursor: (execution: string, cursor: string, page: string) =>
    request<SQLResult>({
      url: `/api/database-executions/${execution}/cursors/${cursor}/fetch`,
      method: 'POST',
      data: { page },
      timeout: 35000,
    }),
  closeCursor: (execution: string, cursor: string) =>
    request<void>({ url: `/api/database-executions/${execution}/cursors/${cursor}`, method: 'DELETE' }),
  drivers: () => request<DatabaseDriver[]>({ url: '/api/database-drivers' }),
  installDriver: (id: string) => request<void>({
    url: `/api/database-drivers/${encodeURIComponent(id)}/install`,
    method: 'POST',
    timeout: 70000,
  }),
  plan: (id: string, sql: string) =>
    request<SQLPlan>({ url: `/api/databases/${id}/sql-plan`, method: 'POST', data: { sql } }),
  beginTransaction: (id: string) =>
    request<DatabaseTransaction>({
      url: `/api/databases/${id}/transactions`,
      method: 'POST',
    }),
  transactionStatus: (id: string) =>
    request<DatabaseTransaction>({ url: `/api/database-transactions/${id}` }),
  endTransaction: (id: string, commit: boolean, revision: string) =>
    request<DatabaseTransaction>({
      url: `/api/database-transactions/${id}/${commit ? 'commit' : 'rollback'}`,
      method: 'POST',
      data: { confirmed: true, revision },
      timeout: 35000,
    }),
  transactionSocket: (id: string) =>
    new WebSocket(
      `${location.protocol === 'https:' ? 'wss:' : 'ws:'}//${location.host}/api/database-transactions/${id}/connection`,
    ),
  list: () => request<DatabaseConnection[]>({ url: '/api/databases' }),
  save: (id: string | undefined, data: DatabaseInput) =>
    request<{ id: string }>({
      url: id ? `/api/databases/${id}` : '/api/databases',
      method: id ? 'PUT' : 'POST',
      data,
    }),
  remove: (id: string) =>
    request<void>({ url: `/api/databases/${id}`, method: 'DELETE' }),
  test: (id: string) =>
    request<DatabaseTestResult>({ url: `/api/databases/${id}/test`, method: 'POST' }),
  metadata: (id: string, kind = 'tables', schema = '', table = '', signal?: AbortSignal) =>
    request<SQLResult>({
      url: `/api/databases/${id}/metadata`,
      params: { kind, schema, table },
      signal,
      timeout: 35000,
    }),
  history: (id: string, owner: string, before?: string) =>
    request<{ entries: SQLHistoryEntry[]; more: boolean }>({
      url: `/api/databases/${id}/execution-history`, params: { owner_id: owner, before },
    }),
  historySQL: (id: string, owner: string, execution: string) =>
    request<{ sql: string }>({ url: `/api/databases/${id}/execution-history/${execution}`, params: { owner_id: owner } }),
  prepare: (id: string, sql: string, transactionId?: string, timeoutMS?: number) =>
    request<DatabaseExecution>({
      url: `/api/databases/${id}/executions`,
      method: 'POST',
      data: { sql, transaction_id: transactionId, timeout_ms: timeoutMS },
    }),
  confirm: (execution: DatabaseExecution) =>
    request<void>({
      url: `/api/database-executions/${execution.id}/confirm`,
      method: 'POST',
      data: { digest: execution.digest },
    }),
  status: (id: string) =>
    request<DatabaseExecution>({ url: `/api/database-executions/${id}` }),
  cancel: (id: string) =>
    request<void>({
      url: `/api/database-executions/${id}/cancel`,
      method: 'POST',
    }),
  grants: (id: string) =>
    request<DatabaseGrant[]>({ url: `/api/databases/${id}/grants` }),
  patchGrants: (id: string, edits: DatabaseGrantEdit[]) =>
    request<void>({
      url: `/api/databases/${id}/grants`,
      method: 'PATCH',
      data: { edits },
    }),
}
