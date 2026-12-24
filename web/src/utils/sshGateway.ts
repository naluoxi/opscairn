import { isAxiosError } from 'axios'
import { tr } from '@/i18n'
import { auditLabel } from '@/i18n/auditLabels'
import { formError } from '@/utils/forms'

export function gatewayFailure(error: unknown, operation: 'key' | 'revoke') {
  const status = isAxiosError(error) ? error.response?.status : undefined
  if (status === 403) return { message: auditLabel('reasons', 'access_denied') ?? tr('common.forms.requestFailed'), reload: false }
  if (status === 400 && operation === 'key') {
    return { message: tr('settings.sshGateway.invalidKey'), reload: false }
  }
  if (status === 409 && operation === 'key') {
    return { message: tr('settings.sshGateway.duplicateKey'), reload: false }
  }
  const reload = !status || status >= 500
  return { message: formError(error, tr(reload ? 'common.forms.unknownOutcome' : 'common.forms.requestFailed')), reload }
}

// Send a single OpenSSH public key without the optional user/host comment.
// The server independently parses the wire key and checks its strength.
export function loginPublicKey(input: string) {
  const match = /^(ssh-ed25519|ssh-rsa|ecdsa-sha2-nistp(?:256|384|521))[ \t]+([A-Za-z0-9+/]+={0,2})(?:[ \t]+.*)?$/.exec(input.trim())
  return match ? `${match[1]} ${match[2]}` : ''
}
