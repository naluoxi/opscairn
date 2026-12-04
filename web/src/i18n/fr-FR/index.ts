import account from './account'
import ai from './ai'
import alerts from './alerts'
import appearance from './appearance'
import assets from './assets'
import audit from './audit'
import common from './common'
import credentials from './credentials'
import database from './database'
import docker from './docker'
import files from './files'
import memory from './memory'
import monitoring from './monitoring'
import navigation from './navigation'
import personalSpace from './personal-space'
import settings from './settings'
import workspace from './workspace'

export default {
  ...account,
  ...ai,
  ...alerts,
  ...appearance,
  ...assets,
  ...audit,
  ...common,
  ...credentials,
  ...database,
  ...docker,
  ...files,
  ...memory,
  ...monitoring,
  ...navigation,
  ...personalSpace,
  ...settings,
  ...workspace,
} as const
