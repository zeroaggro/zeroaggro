/**
 * What to paste on a device; the public guides (SETUP_DOCS) explain every step. A new agent gets the
 * whole config and the first-time install from the GitHub Release. A device whose token was rotated
 * already has a config of its own and runs with the old token: it gets the token alone, and a
 * restart. Pure text; the token is only ever in the caller's memory.
 */
import type { DeviceRole } from '../api/types';
import { INGEST_ORIGIN } from './sinks';

export interface SetupTab {
  id: 'config' | 'linux' | 'windows';
  label: string;
  code: string;
}

export interface DeviceSetup {
  name: string;
  role: DeviceRole;
  token: string;
  /** An existing device's new token, not a new device. */
  rotated: boolean;
}

/** The public setup guide per kind of device: a navigation link, the SPA loads nothing from there. */
export const SETUP_DOCS: Readonly<Record<DeviceRole, string>> = {
  agent: 'https://zeroaggro.com/docs/agent',
  relay: 'https://zeroaggro.com/docs/relay',
};
const RELEASES = 'https://github.com/zeroaggro/zeroaggro/releases';

const LINUX_CONFIG = '/etc/zeroaggro-agent/agent.yaml';
const LINUX_BIN = '/opt/zeroaggro-agent/zeroaggro-agent';
const WINDOWS_DATA = 'C:\\ProgramData\\ZeroAggro';
const WINDOWS_CONFIG = `${WINDOWS_DATA}\\agent.yaml`;
const WINDOWS_DIR = 'C:\\Program Files\\ZeroAggro\\agent';
const WINDOWS_BIN = `${WINDOWS_DIR}\\zeroaggro-agent.exe`;
const WINDOWS_RELAY_BIN = 'C:\\Program Files\\ZeroAggro\\relay\\zeroaggro-relay.exe';
export const RELAY_TOKEN_FILE = '/etc/zeroaggro/cloud-token';

/** A YAML scalar for any device name: plain when that is unambiguous, else a double-quoted (JSON) string. */
export function yamlString(s: string): string {
  const plain = /^[A-Za-z][A-Za-z0-9._-]*$/.test(s) && !/^(true|false|yes|no|on|off|null|y|n)$/i.test(s);
  return plain ? s : JSON.stringify(s);
}

export function agentYaml({ name, token }: Pick<DeviceSetup, 'name' | 'token'>): string {
  const limits = (key: string, warn: number) => [`${key}:`, '  enabled: true', `  warn_percent: ${warn}`, '  critical_percent: 95'];
  return [
    `# ${LINUX_CONFIG}   (Windows: ${WINDOWS_CONFIG})`,
    `primary_url: ${INGEST_ORIGIN}`,
    `primary_token: "${token}"`,
    `hostname: ${yamlString(name)}`,
    '',
    'heartbeat_interval: 30s',
    'collect_interval: 30s',
    '',
    ...limits('cpu', 85),
    ...limits('memory', 85),
    ...limits('disk', 80),
  ].join('\n');
}

export function relayJson(): string {
  return ['"cloud": {', `  "url": "${INGEST_ORIGIN}",`, `  "token_file": "${RELAY_TOKEN_FILE}"`, '}'].join('\n');
}

/** One `&&` chain from the download on, so that a failed checksum also stops a paste of all lines. */
function agentLinux(): string {
  const asAgent = `runuser -u zeroaggro-agent -- ${LINUX_BIN}`;
  return [
    `# first-time setup, explained at ${SETUP_DOCS.agent}`,
    '# as root, in the folder where you saved agent.yaml',
    `VER=$(curl -fsSLI -o /dev/null -w '%{url_effective}' ${RELEASES}/latest | awk -F/ '{print $NF}')`,
    '# for a pre-release or a specific version instead: VER=vX.Y.Z',
    "ARCH=$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')",
    'BIN=zeroaggro-agent_${VER}_linux_$ARCH',
    `BASE=${RELEASES}/download/$VER`,
    'curl -fL --fail-early --remote-name-all "$BASE/$BIN" "$BASE/SHA256SUMS" "$BASE/zeroaggro-agent.service" &&',
    '  grep "  $BIN\\$" SHA256SUMS | sha256sum -c - &&',
    '  { id -u zeroaggro-agent >/dev/null 2>&1 ||',
    '    useradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin zeroaggro-agent; } &&',
    '  install -d -o zeroaggro-agent -g zeroaggro-agent -m 0755 /opt/zeroaggro-agent &&',
    `  install -o zeroaggro-agent -g zeroaggro-agent -m 0755 "$BIN" ${LINUX_BIN} &&`,
    '  install -d -o root -g zeroaggro-agent -m 0750 /etc/zeroaggro-agent &&',
    `  install -o root -g zeroaggro-agent -m 0640 agent.yaml ${LINUX_CONFIG} &&`,
    '  install -o root -g root -m 0644 zeroaggro-agent.service /etc/systemd/system/zeroaggro-agent.service &&',
    `  ${asAgent} -check-config -config ${LINUX_CONFIG} &&`,
    `  ${asAgent} -once -config ${LINUX_CONFIG} &&`,
    '  systemctl daemon-reload &&',
    '  systemctl enable --now zeroaggro-agent &&',
    '  rm agent.yaml',
  ].join('\n');
}

/** One script block with its own error handling, for the same reason as the chain in agentLinux. */
function agentWindows(): string {
  return [
    `# first-time setup, explained at ${SETUP_DOCS.agent}`,
    '# PowerShell as Administrator, in the folder where you saved agent.yaml',
    `$ver = (curl.exe -fsSLI -o NUL -w '%{url_effective}' ${RELEASES}/latest).Split('/')[-1]`,
    '# for a pre-release or a specific version instead: $ver = "vX.Y.Z"',
    '& {',
    "  $ErrorActionPreference = 'Stop'",
    '  function Assert-Ok($step) { if ($LASTEXITCODE) { throw "$step failed with exit code $LASTEXITCODE, setup stopped" } }',
    '  $file = "zeroaggro-agent_${ver}_windows_amd64.exe"',
    `  $base = "${RELEASES}/download/$ver"`,
    '  curl.exe -fsSL --fail-early --remote-name-all "$base/$file" "$base/SHA256SUMS"',
    '  if ($LASTEXITCODE) { throw "Download failed, nothing was installed" }',
    "  $want = (Select-String -Path SHA256SUMS -SimpleMatch $file).Line -split '\\s+' | Select-Object -First 1",
    '  if ((Get-FileHash $file -Algorithm SHA256).Hash -ne $want) { throw "Checksum mismatch, nothing was installed" }',
    `  $dir = "${WINDOWS_DIR}"`,
    `  $data = "${WINDOWS_DATA}"`,
    '  New-Item -ItemType Directory -Force $dir, $data | Out-Null',
    '  icacls $data /inheritance:r /grant:r "*S-1-5-18:(OI)(CI)F" "*S-1-5-32-544:(OI)(CI)F"',
    '  Assert-Ok "icacls"',
    '  Copy-Item .\\agent.yaml "$data\\agent.yaml"',
    '  icacls "$data\\agent.yaml" /reset',
    '  Assert-Ok "icacls"',
    '  Copy-Item ".\\$file" "$dir\\zeroaggro-agent.exe"',
    '  & "$dir\\zeroaggro-agent.exe" -check-config -config "$data\\agent.yaml"',
    '  if ($LASTEXITCODE) { throw "agent.yaml has an error, the service was not installed" }',
    '  New-Service -Name zeroaggro-agent -DisplayName "ZeroAggro agent" -StartupType Automatic `',
    '    -BinaryPathName "`"$dir\\zeroaggro-agent.exe`" -config `"$data\\agent.yaml`""',
    '  sc.exe config zeroaggro-agent start= delayed-auto',
    '  Assert-Ok "sc.exe config"',
    '  sc.exe failure zeroaggro-agent reset= 86400 actions= restart/5000/restart/5000/restart/30000',
    '  Assert-Ok "sc.exe failure"',
    '  sc.exe failureflag zeroaggro-agent 1',
    '  Assert-Ok "sc.exe failureflag"',
    '  sc.exe start zeroaggro-agent',
    '  Assert-Ok "sc.exe start"',
    '  Remove-Item .\\agent.yaml',
    '}',
  ].join('\n');
}

/** One command to the shell, so that a paste of all lines can't end up as the answer to `read`. */
function relayTokenFile(): string {
  return [
    '# as root on the relay host, in bash: asks for the token, so it stays out of the shell history',
    '# (another path if cloud.token_file in relay.json names one)',
    "read -rsp 'Relay token: ' token && echo &&",
    `  (umask 077 && printf '%s\\n' "$token" > ${RELAY_TOKEN_FILE}) &&`,
    `  chown zeroaggro-relay: ${RELAY_TOKEN_FILE} &&`,
    '  systemctl restart zeroaggro-relay; unset token',
  ].join('\n');
}

function relayRestartWindows(): string {
  return [
    '# elevated PowerShell, once the new token is in the token file',
    `& "${WINDOWS_RELAY_BIN}" service stop`,
    `& "${WINDOWS_RELAY_BIN}" service start`,
  ].join('\n');
}

function agentRestartLinux(): string {
  return [
    `# as root, once the new primary_token is in ${LINUX_CONFIG}`,
    `${LINUX_BIN} -check-config -config ${LINUX_CONFIG} &&`,
    '  systemctl restart zeroaggro-agent',
  ].join('\n');
}

function agentRestartWindows(): string {
  return [
    `# elevated PowerShell, once the new primary_token is in ${WINDOWS_CONFIG}`,
    `& "${WINDOWS_BIN}" -check-config -config "${WINDOWS_CONFIG}"`,
    'Restart-Service zeroaggro-agent',
  ].join('\n');
}

/** The tabs of the token drawer, the config first. */
export function setupTabs(d: DeviceSetup): SetupTab[] {
  if (d.rotated) {
    const relay = d.role === 'relay';
    return [
      { id: 'config', label: relay ? 'Token file' : 'agent.yaml', code: relay ? d.token : `primary_token: "${d.token}"` },
      { id: 'linux', label: 'Linux', code: relay ? relayTokenFile() : agentRestartLinux() },
      { id: 'windows', label: 'Windows', code: relay ? relayRestartWindows() : agentRestartWindows() },
    ];
  }
  if (d.role === 'relay') {
    return [
      { id: 'config', label: 'relay.json', code: relayJson() },
      { id: 'linux', label: 'Token file', code: relayTokenFile() },
    ];
  }
  return [
    { id: 'config', label: 'agent.yaml', code: agentYaml(d) },
    { id: 'linux', label: 'Linux', code: agentLinux() },
    { id: 'windows', label: 'Windows', code: agentWindows() },
  ];
}
