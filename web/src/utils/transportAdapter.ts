import type { AxiosAdapter } from 'axios'

// The console uses Axios defaults. The static demo supplies its own adapter
// through a dedicated Vite alias.
export const transportAdapter: AxiosAdapter | undefined = undefined
