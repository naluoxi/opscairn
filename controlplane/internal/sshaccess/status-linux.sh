# Fixed read-only probe. No user arguments, PTY, sudo, installation or sourced files.
LC_ALL=C
PATH=/usr/sbin:/usr/bin:/sbin:/bin
export LC_ALL PATH
[ "$(uname -s)" = Linux ] || exit 42
printf '\n@opscairn:system\n'
uname -n
uname -r
uname -m
printf '\n@opscairn:os\n'
cat /etc/os-release 2>/dev/null
printf '\n@opscairn:cpuinfo\n'
cat /proc/cpuinfo 2>/dev/null
printf '\n@opscairn:stat\n'
cat /proc/stat 2>/dev/null
printf '\n@opscairn:uptime\n'
cat /proc/uptime 2>/dev/null
printf '\n@opscairn:boot\n'
cat /proc/sys/kernel/random/boot_id 2>/dev/null
printf '\n@opscairn:mem\n'
cat /proc/meminfo 2>/dev/null
printf '\n@opscairn:load\n'
cat /proc/loadavg 2>/dev/null
printf '\n@opscairn:net\n'
cat /proc/net/dev 2>/dev/null
printf '\n@opscairn:disk\n'
df -kP -l 2>/dev/null
printf '\n@opscairn:end\n'
