export const hostIconOptions = [
  { key: 'dsm', name: 'Synology DSM' },
  { key: 'proxmox', name: 'Proxmox VE' },
  { key: 'linux', name: 'Linux' },
  { key: 'windows', name: 'Windows' },
  { key: 'macos', name: 'macOS' },
  { key: 'raspberry-pi', name: 'Raspberry Pi' },
  { key: 'debian', name: 'Debian' },
  { key: 'ubuntu', name: 'Ubuntu' },
  { key: 'arch-linux', name: 'Arch Linux' },
  { key: 'fedora', name: 'Fedora' },
  { key: 'rocky-linux', name: 'Rocky Linux' },
  { key: 'almalinux', name: 'AlmaLinux' },
  { key: 'alpine-linux', name: 'Alpine Linux' },
  { key: 'red-hat', name: 'Red Hat' },
  { key: 'opensuse', name: 'openSUSE' },
  { key: 'truenas', name: 'TrueNAS' },
  { key: 'unraid', name: 'Unraid' },
  { key: 'qnap', name: 'QNAP' },
  { key: 'openmediavault', name: 'OpenMediaVault' },
  { key: 'vmware', name: 'VMware ESXi' },
  { key: 'virtualbox', name: 'VirtualBox' },
  { key: 'docker', name: 'Docker' },
  { key: 'kubernetes', name: 'Kubernetes' },
  { key: 'alibaba-cloud', name: 'Alibaba Cloud' },
  { key: 'tencent-cloud', name: 'Tencent Cloud' },
  { key: 'volcengine', name: 'Volcengine' },
  { key: 'oracle-cloud', name: 'Oracle Cloud' },
  { key: 'linode', name: 'Linode' },
  { key: 'ovhcloud', name: 'OVHcloud' },
  { key: 'vultr', name: 'Vultr' },
  { key: 'aws', name: 'Amazon Web Services' },
  { key: 'google-cloud', name: 'Google Cloud' },
  { key: 'azure', name: 'Microsoft Azure' },
  { key: 'cloudflare', name: 'Cloudflare' },
  { key: 'digitalocean', name: 'DigitalOcean' },
  { key: 'hetzner', name: 'Hetzner' },
]

const images = import.meta.glob<string>('./assets/icons/hosts/**/*.svg', {
  eager: true,
  query: '?url',
  import: 'default',
})

export function hostIconURL(key?: string, dark = false) {
  const image = images[`./assets/icons/hosts/${key}.svg`]
  return dark ? images[`./assets/icons/hosts/dark/${key}.svg`] ?? image : image
}
