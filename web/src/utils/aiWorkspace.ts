import type { WorkspaceRegistration } from '@/apis/aiWorkspace'
import { releaseTag } from '@/utils/agentDownload'

export function workspaceInstallCommand(registration: WorkspaceRegistration, panel: URL, upgrade: boolean) {
  const { token, panel_tag, grpc_port } = registration
  if (!/^https?:$/.test(panel.protocol) || !/^[a-zA-Z\d.:[\]-]+$/.test(panel.hostname) ||
      !/^[a-zA-Z\d._=-]+$/.test(token) || !Number.isInteger(grpc_port) || grpc_port < 1 || grpc_port > 65535)
    return ''
  const script = releaseTag(panel_tag)
    ? `curl --disable -fsSL --proto '=https' 'https://github.com/naluoxi/opscairn/releases/download/${panel_tag}/install-sandbox.sh' | sudo bash -s --`
    : 'sudo bash ./dist/sandbox/install-sandbox.sh --dir ./dist/sandbox'
  if (upgrade) return `${script} --upgrade --token '${token}'`
  return `${script} --panel '${panel.origin}' --grpc '${panel.hostname}:${grpc_port}' --token '${token}'`
}
