import { tr } from '@/i18n'

import type { Directive } from 'vue'

interface TableState {
  observer: MutationObserver
}

const states = new WeakMap<HTMLElement, TableState>()

function annotateTable(table: HTMLElement) {
  table.setAttribute('role', 'table')
  const headers = Array.from(table.querySelectorAll<HTMLTableCellElement>('.el-table__header th'))
    .filter((header) => !header.classList.contains('gutter'))
  const explicitPrimary = headers.some(header => header.classList.contains('oc-mobile-primary'))
  const columns = headers.map((header, index) => ({
    key: Array.from(header.classList).find((name) => /^el-table_\d+_column_\d+$/.test(name)),
    label: header.querySelector('.cell')?.textContent?.trim() ?? '',
    primary: explicitPrimary ? header.classList.contains('oc-mobile-primary') : index === 0,
    actions: header.classList.contains('oc-actions') || header.classList.contains('oc-mobile-actions'),
    full: header.classList.contains('oc-mobile-full'),
  }))

  for (const header of headers) {
    const key = Array.from(header.classList).find((name) => /^el-table_\d+_column_\d+$/.test(name))
    if (key) header.id = `${key}-heading`
    header.setAttribute('role', 'columnheader')
  }
  for (const element of table.querySelectorAll('.el-table__header, .el-table__body')) element.setAttribute('role', 'presentation')
  for (const group of table.querySelectorAll('thead, tbody')) group.setAttribute('role', 'rowgroup')
  for (const row of table.querySelectorAll('tr')) row.setAttribute('role', 'row')

  // Keep Element Plus as the single owner of cell rendering and interactions.
  // Labels are refreshed for conditional columns, async data and translated headers.
  for (const cell of table.querySelectorAll<HTMLTableCellElement>('.el-table__body td')) {
    const column = columns.find((item) => item.key && cell.classList.contains(item.key))
    if (!column) continue
    cell.setAttribute('role', 'cell')
    cell.setAttribute('headers', `${column.key}-heading`)
    cell.dataset.mobileLabel = column.label || (column.actions ? tr('common.responsiveTable.actions') : '')
    cell.toggleAttribute('data-mobile-primary', column.primary)
    cell.toggleAttribute('data-mobile-actions', column.actions)
    cell.toggleAttribute('data-mobile-full', column.full)
  }
}

export const responsiveTable: Directive<HTMLElement> = {
  mounted(table) {
    const state: TableState = {
      observer: new MutationObserver(() => annotateTable(table)),
    }
    states.set(table, state)
    table.setAttribute('data-responsive-table', '')
    annotateTable(table)
    state.observer.observe(table, { childList: true, subtree: true, characterData: true })
  },
  updated: annotateTable,
  unmounted(table) {
    states.get(table)?.observer.disconnect()
    states.delete(table)
  },
}
