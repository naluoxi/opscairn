<script setup lang="ts">
withDefaults(defineProps<{ name: string; size?: number }>(), { size: 18 })
const sidebarFrame = 'M6 4h12a3 3 0 0 1 3 3v10a3 3 0 0 1-3 3H6a3 3 0 0 1-3-3V7a3 3 0 0 1 3-3z'
const transactionCylinder =
  'M18 6c0 1.7-3.4 3-7.5 3S3 7.7 3 6s3.4-3 7.5-3S18 4.3 18 6z M3 6v11c0 1.7 3.4 3 7.5 3h.5 M18 6v4.5 M3 11.5c0 1.7 3.4 3 7.5 3h.5'
// Approval icons adapted from Keyline Icons; source and MIT notice: assets/icons/keyline/.
const approvalShieldPath =
  'M5.18251 5.16845C7.83034 4.85425 9.82952 3.53222 11.0242 2.37315C11.537 1.87562 12.463 1.87562 12.9758 2.37315C14.1705 3.53222 16.1697 4.85425 18.8175 5.16845C19.4672 5.24554 20 5.75056 20 6.38285V12.5708C20 14.3452 19.7111 16.1513 18.612 17.5729C17.4097 19.1277 15.5033 20.8703 12.8298 21.8525C12.2945 22.0492 11.7055 22.0492 11.1702 21.8525C8.49668 20.8703 6.59026 19.1277 5.38804 17.5729C4.28885 16.1513 4 14.3452 4 12.5708V6.38285C4 5.75056 4.53284 5.24554 5.18251 5.16845Z'
const paths: Record<string, string> = {
  menu: 'M4 6h16 M4 12h16 M4 18h16',
  chat: 'M5 4h14a2 2 0 0 1 2 2v10a2 2 0 0 1-2 2H9l-6 4V6a2 2 0 0 1 2-2z M7 9h10 M7 13h6',
  docker:
    'M2.5 11.8h13.7c-.4-1.8.2-3.3 1.5-4.4.9.8 1.4 2 1.5 3.2 1-.3 2.2-.1 3 .4-.5 1.5-1.9 2.5-3.5 2.5-1.4 4.1-4.5 6-9.3 6-4 0-6.9-2.6-6.9-7.7z M4.5 11.8V8h8v3.8 M8.5 11.8V4.2h4V8 M6 14.6h.01',
  gear: 'M10 3h4l.6 2.4 1.5.9 2.4-.7 2 3.4-1.8 1.7v2.5l1.8 1.7-2 3.4-2.4-.7-1.5.9L14 21h-4l-.6-2.5-1.5-.9-2.4.7-2-3.4 1.8-1.7v-2.5L3.5 9l2-3.4 2.4.7 1.5-.9z M15 12a3 3 0 1 1-6 0 3 3 0 0 1 6 0z',
  collapseNavigation: 'M4 4h16a1 1 0 0 1 1 1v14a1 1 0 0 1-1 1H4a1 1 0 0 1-1-1V5a1 1 0 0 1 1-1z M9 4v16 M16 9l-3 3 3 3',
  expandNavigation: 'M4 4h16a1 1 0 0 1 1 1v14a1 1 0 0 1-1 1H4a1 1 0 0 1-1-1V5a1 1 0 0 1 1-1z M9 4v16 M14 9l3 3-3 3',
  brain:
    'M12 4a3 3 0 0 0-5-1 4 4 0 0 0-3 6 4 4 0 0 0 0 6 4 4 0 0 0 3 6 3 3 0 0 0 5-1V4z M12 4a3 3 0 0 1 5-1 4 4 0 0 1 3 6 4 4 0 0 1 0 6 4 4 0 0 1-3 6 3 3 0 0 1-5-1 M7 7v3 M17 7v3 M6 15h2 M16 15h2',
  settings: 'M4 6h16 M4 12h16 M4 18h16 M8 3v6 M16 9v6 M10 15v6',
  server:
    'M4 3h16v7H4z M4 14h16v7H4z M7 6.5h.01 M7 17.5h.01 M12 6.5h5 M12 17.5h5',
  serverAlert:
    'M14 14H5a2 2 0 0 1-2-2V7a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2v2.5 M7 9.5h.01 M10.5 9.5h5 M18.5 12.5v4.25 M18.5 20h.01',
  file: 'M14 2H5v20h14V7z M14 2v6h5',
  disconnect: 'M12 2v10 M7 5a8 8 0 1 0 10 0',
  close: 'M6 6l12 12 M6 18L18 6',
  folder:
    'M3 7V5a2 2 0 0 1 2-2h5l2 3h7a2 2 0 0 1 2 2v11a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V7z',
  key: 'M14 14a6 6 0 1 0-4-4L3 17v4h4v-3h3v-3z M17 7h.01',
  phoneCode: 'M8 2.5h8a2 2 0 0 1 2 2v15a2 2 0 0 1-2 2H8a2 2 0 0 1-2-2v-15a2 2 0 0 1 2-2z M10 5h4 M9 12h.1 M12 12h.1 M15 12h.1 M11 18.5h2',
  lock: 'M5 10h14a1 1 0 0 1 1 1v9a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1v-9a1 1 0 0 1 1-1z M7.5 10V7a4.5 4.5 0 0 1 9 0v3 M12 14v3',
  users:
    'M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2 M16 3a4 4 0 0 1 0 8 M22 21v-2a4 4 0 0 0-3-3.87 M13 7a4 4 0 1 1-8 0a4 4 0 0 1 8 0',
  terminal: 'M3 4h18v16H3z M7 8l4 4-4 4 M14 16h3',
  desktop: 'M3 4h18v13H3z M8 21h8 M12 17v4',
  keyboard: 'M2 6h20v12H2z M5 9h.01 M9 9h.01 M13 9h.01 M17 9h.01 M5 12h.01 M9 12h.01 M13 12h.01 M17 12h.01 M7 15h10',
  mouse: 'M12 2a6 6 0 0 0-6 6v8a6 6 0 0 0 12 0V8a6 6 0 0 0-6-6z M12 2v7',
  clipboard: 'M9 4H5v17h14V4h-4 M9 2h6v5H9z M8 11h8 M8 15h8',
  copy: 'M16 8V5a2 2 0 0 0-2-2H5a2 2 0 0 0-2 2v9a2 2 0 0 0 2 2h3 M10 8h9a2 2 0 0 1 2 2v9a2 2 0 0 1-2 2h-9a2 2 0 0 1-2-2v-9a2 2 0 0 1 2-2z',
  treeSSH: 'M4 5h16v14H4z M7 9l3 3-3 3 M13 15h4',
  treeAgent:
    'M7 6h10a1 1 0 0 1 1 1v10a1 1 0 0 1-1 1H7a1 1 0 0 1-1-1V7a1 1 0 0 1 1-1z M10 10h4v4h-4z M9 3v3 M15 3v3 M9 18v3 M15 18v3 M3 9h3 M3 15h3 M18 9h3 M18 15h3',
  treeVNC: 'M4 5h16v12H4z M12 17v3 M9 20h6 M9 8l6 2.5-2.8 1.1-1.1 2.8z',
  treeRDP: 'M9 5h11v10 M4 9h12v10H4z',
  treeHost:
    'M6 4h12a2 2 0 0 1 2 2v2a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2V6a2 2 0 0 1 2-2z M6 14h12a2 2 0 0 1 2 2v2a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2v-2a2 2 0 0 1 2-2z M7 7h.01 M7 17h.01 M11 7h6 M11 17h6',
  treeDatabase:
    'M20 7c0 1.7-3.6 3-8 3S4 8.7 4 7s3.6-3 8-3 8 1.3 8 3z M4 7v10c0 1.7 3.6 3 8 3s8-1.3 8-3V7 M4 12c0 1.7 3.6 3 8 3s8-1.3 8-3',
  database:
    'M20 6c0 2.2-3.6 4-8 4S4 8.2 4 6s3.6-4 8-4 8 1.8 8 4z M4 6v12c0 2.2 3.6 4 8 4s8-1.8 8-4V6 M4 12c0 2.2 3.6 4 8 4s8-1.8 8-4',
  databaseCommit: `${transactionCylinder} M14 16.5l2.75 2.75L22 14`,
  databaseRollback: `${transactionCylinder} M16.5 13l-3.5 3.5 3.5 3.5 M13 16.5h6a2.5 2.5 0 0 1 0 5h-1`,
  plus: 'M12 5v14 M5 12h14',
  search: 'M21 21l-5-5 M18 10a8 8 0 1 1-16 0a8 8 0 0 1 16 0',
  globe: 'M21 12a9 9 0 1 1-18 0 9 9 0 1 1 18 0 M3 12h18 M12 3a4 9 0 1 1 0 18 4 9 0 1 1 0-18',
  history: 'M3 11a9 9 0 1 1 2 7 M3 5v6h6 M12 7v5l3 2',
  sidebar: `${sidebarFrame} M8 8v8`,
  sidebarOpen: `${sidebarFrame} M9 4v16`,
  compose: 'M12 4H7a4 4 0 0 0-4 4v9a4 4 0 0 0 4 4h9a4 4 0 0 0 4-4v-4 M11 13l-1 3 3-1 8-8a2.1 2.1 0 0 0-3-3z',
  refresh: 'M20 7a9 9 0 1 0 1 8 M20 3v5h-5',
  processing: 'M12 3a9 9 0 1 1-9 9',
  play: 'M7 4l13 8-13 8z',
  pause: 'M21 12a9 9 0 1 1-18 0a9 9 0 0 1 18 0 M9 8v8 M15 8v8',
  warning: 'M12 3L2 21h20z M12 9v5 M12 17h.01',
  info: 'M21 12a9 9 0 1 1-18 0a9 9 0 0 1 18 0 M12 11v6 M12 7h.01',
  arrowUp: 'M12 20V4 M5 11l7-7 7 7',
  arrowDown: 'M12 4v16 M5 13l7 7 7-7',
  arrowRight: 'M4 12h16 M13 5l7 7-7 7',
  arrowLeft: 'M20 12H4 M11 5l-7 7 7 7',
  upload: 'M12 16V3 M7 8l5-5 5 5 M4 15v6h16v-6',
  download: 'M12 3v13 M7 11l5 5 5-5 M4 16v5h16v-5',
  folderPlus: 'M3 7V5a2 2 0 0 1 2-2h5l2 3h7a2 2 0 0 1 2 2v11a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V7z M12 10v7 M8.5 13.5h7',
  scan: 'M8 3H3v5 M16 3h5v5 M3 16v5h5 M21 16v5h-5 M8 12h8 M12 8v8',
  chevronDown: 'M6 9l6 6 6-6',
  chevronLeft: 'M15 6l-6 6 6 6',
  edit: 'M3 21l1-5L16 4a2.83 2.83 0 0 1 4 4L8 20z M13.5 6.5l4 4',
  archive: 'M3 3h18v5H3z M5 8v12h14V8 M10 12h4',
  trash: 'M3 6h18 M9 6V3h6v3 M5 6l1 15h12l1-15 M10 10v7 M14 10v7',
  shield: 'M12 3l8 3v6c0 5-8 9-8 9s-8-4-8-9V6z M8 12l3 3 5-5',
  hand:
    'M11.0991 8.384L10.6566 4.586C10.485 3.7192 9.6065 3.1464 8.6906 3.3042C7.771 3.4625 7.1611 4.2971 7.3283 5.1682L8.434 13.6532C8.469 13.9211 8.1257 14.0793 7.924 13.8883L5.4898 11.5822C4.9857 11.1046 4.1909 11.0423 3.6108 11.4349C2.987 11.8571 2.8147 12.6647 3.2165 13.2832L4.9181 15.9026C8.5408 22.1944 12.7674 22.1944 15.1826 21.9082C19.6629 21.1366 20.9836 16.7211 20.998 13.49C21.001 13.3014 21.0001 9.7027 20.9988 7.027C20.9984 6.2092 20.2972 5.5474 19.4323 5.5474C18.5672 5.5474 17.8658 6.2106 17.8658 7.0287L17.8658 7.7302M11.0991 8.384L11.2579 10.4687M11.0991 8.384L10.8717 3.6524C10.8311 2.8082 11.5 2.0831 12.3901 2.0066C13.3264 1.9261 14.1488 2.5916 14.2093 3.4789L14.3364 5.3415M17.9984 10.937L17.8658 7.7302L17.7633 5.1763C17.7274 4.2835 16.9351 3.5861 15.9908 3.6162C15.0234 3.6471 14.2746 4.4281 14.3364 5.3415M14.3364 5.3415L14.6988 10.6534',
  shieldTerminal:
    'M9 8.5L11.4738 10.6204C11.5846 10.7154 11.6484 10.854 11.6484 11C11.6484 11.146 11.5846 11.2846 11.4738 11.3796L9 13.5M13 15.5L15 15.5',
  shieldAlert: 'M12 7L12 13',
  undo: 'M8 4L3 9l5 5 M3 9h11a6 6 0 0 1 0 12h-3',
  check: 'M5 12l4 4L19 6',
  chart: 'M4 3v18h17 M8 16v-5 M13 16V7 M18 16v-8',
}
</script>

<template>
  <svg
    :width="size"
    :height="size"
    viewBox="0 0 24 24"
    fill="none"
    stroke="currentColor"
    stroke-width="1.6"
    stroke-linecap="round"
    stroke-linejoin="round"
    aria-hidden="true"
  >
    <template v-if="name === 'shieldTerminal' || name === 'shieldAlert'">
      <path :d="approvalShieldPath" />
      <g transform="translate(2.4 2.4) scale(0.8)">
        <path :d="paths[name]" />
        <path
          v-if="name === 'shieldAlert'"
          d="M13 17C13 17.5523 12.5523 18 12 18C11.4477 18 11 17.5523 11 17C11 16.4477 11.4477 16 12 16C12.5523 16 13 16.4477 13 17Z"
          fill="currentColor"
          stroke="none"
        />
      </g>
    </template>
    <g v-else-if="name === 'compaction'">
      <path d="M3.5 4v13a4 4 0 0 0 4 4H11 M13 3h3.5a4 4 0 0 1 4 4v13 M8.5 9.5h7 M8.5 14h4.5" />
      <g fill="currentColor" stroke="none">
        <circle cx="3.5" cy="4" r="1.9" />
        <circle cx="20.5" cy="20" r="1.9" />
      </g>
    </g>
    <g v-else-if="name === 'more'" fill="currentColor" stroke="none">
      <circle v-for="x in [5, 12, 19]" :key="x" :cx="x" cy="12" r="1.8" />
    </g>
    <path v-else :d="paths[name] ?? paths.server" />
  </svg>
</template>
