/** The rules behind the Devices screens (#278): setup texts, liveness, sources of a device, error texts, and both agents adapters. */
import { describe, expect, it, vi } from 'vitest';
import { createAgentsClient } from '../src/api/agents';
import { ApiError } from '../src/api/errors';
import { createFixtureApi } from '../src/api/fixture';
import { FIXTURE_MAX_DEVICES } from '../src/api/fixtures/agents';
import type { Node, Source } from '../src/api/types';
import { agentYaml, SETUP_DOCS, setupTabs, yamlString } from '../src/domain/deviceSetup';
import { collectorLine, describeDeviceError, deviceLiveness, deviceNameProblem, deviceVitals, projectSources, sourcesOfDevice } from '../src/domain/devices';
import { adrError, json } from './adrFixtures';

const TOKEN = `za_ag_${'x'.repeat(43)}`;
const NOW = Date.parse('2026-12-11T14:00:00Z');

describe('device setup', () => {
  it('writes an agent.yaml with the token, the name and the cloud ingest address', () => {
    const yaml = agentYaml({ name: 'vps-prod-01', token: TOKEN });
    expect(yaml).toContain('primary_url: https://in.zeroaggro.com\n');
    expect(yaml).toContain(`primary_token: "${TOKEN}"\n`);
    expect(yaml).toContain('hostname: vps-prod-01\n');
    expect(yaml).toContain('heartbeat_interval: 30s');
  });

  it.each([
    ['nas.local', 'nas.local'],
    ['true', '"true"'],
    ['42', '"42"'],
    ['Büro: NAS #1', '"Büro: NAS #1"'],
    ['a "b" \\ c', '"a \\"b\\" \\\\ c"'],
  ])('quotes the name %s when YAML would read it differently', (name, out) => {
    expect(yamlString(name)).toBe(out);
  });

  it('gives an agent the config and the Linux and Windows commands', () => {
    const tabs = setupTabs({ name: 'a', role: 'agent', token: TOKEN, rotated: false });
    expect(tabs.map((t) => t.label)).toEqual(['agent.yaml', 'Linux', 'Windows']);
    expect(tabs[1]!.code).toContain('systemctl enable --now zeroaggro-agent');
    expect(tabs[2]!.code).toContain('sc.exe start zeroaggro-agent');
    // The token is in the config only, never on a command line.
    expect(tabs.filter((t) => t.code.includes(TOKEN)).map((t) => t.id)).toEqual(['config']);
  });

  it('installs an agent for the first time: download, checksum, config check, service', () => {
    const [, linux, windows] = setupTabs({ name: 'a', role: 'agent', token: TOKEN, rotated: false });
    const inOrder = (code: string, steps: string[]) => {
      const at = steps.map((s) => code.indexOf(s));
      expect(at).not.toContain(-1);
      expect(at).toEqual([...at].sort((a, b) => a - b));
    };
    inOrder(linux!.code, [
      'https://zeroaggro.com/docs/agent',
      'https://github.com/zeroaggro/zeroaggro/releases/latest',
      'VER=vX.Y.Z',
      '"$BASE/SHA256SUMS"',
      // Only the line of this file: --ignore-missing accepts a list that doesn't name it.
      'grep "  $BIN\\$" SHA256SUMS | sha256sum -c - &&',
      'useradd --system',
      '-m 0640 agent.yaml /etc/zeroaggro-agent/agent.yaml',
      '-check-config',
      '-once',
      'systemctl enable --now zeroaggro-agent',
    ]);
    inOrder(windows!.code, [
      'https://zeroaggro.com/docs/agent',
      'https://github.com/zeroaggro/zeroaggro/releases/latest',
      '$ver = "vX.Y.Z"',
      '"$base/SHA256SUMS"',
      'throw "Checksum mismatch',
      'icacls $data /inheritance:r',
      '-check-config',
      'New-Service -Name zeroaggro-agent',
      'sc.exe failureflag zeroaggro-agent 1',
      'sc.exe start zeroaggro-agent',
    ]);
    // Nothing after the download may run on its own when the lines are pasted at once.
    const chain = linux!.code.slice(linux!.code.indexOf('curl -fL')).split('\n');
    for (const line of chain.slice(0, -1)) expect(line).toMatch(/(&&|\|\|)$/);
    // PowerShell goes on after a program that failed: each one needs its own check.
    const lines = windows!.code.slice(windows!.code.indexOf('& {')).split('\n').map((l) => l.trim());
    const programs = lines.flatMap((l, i) => (/^(curl\.exe|icacls|sc\.exe|& ")/.test(l) ? [i] : []));
    expect(programs).toHaveLength(8);
    for (const i of programs) expect(lines[i + 1]).toMatch(/^(if \(\$LASTEXITCODE\) \{ throw |Assert-Ok )/);
    // Every address is ours, and no internal document is named.
    for (const t of [linux!, windows!]) {
      expect(t.code).not.toMatch(/docs\/[\w-]+\.md/);
      for (const url of t.code.match(/https?:\/\/[^\s"]+/g) ?? []) expect(url).toMatch(/^https:\/\/(zeroaggro\.com\/docs\/agent$|github\.com\/zeroaggro\/zeroaggro\/releases\/)/);
    }
  });

  it('names the public guide for each kind of device', () => {
    expect(SETUP_DOCS).toEqual({ agent: 'https://zeroaggro.com/docs/agent', relay: 'https://zeroaggro.com/docs/relay' });
  });

  it('gives a relay a relay.json block that names a token file, never the token itself', () => {
    const [config, file] = setupTabs({ name: 'r', role: 'relay', token: TOKEN, rotated: false });
    expect(config!.label).toBe('relay.json');
    expect(JSON.parse(`{${config!.code}}`)).toEqual({ cloud: { url: 'https://in.zeroaggro.com', token_file: '/etc/zeroaggro/cloud-token' } });
    expect(config!.code).not.toContain(TOKEN);
    // Asked for, not on a command line: it would stay in the shell history.
    expect(file!.code).not.toContain(TOKEN);
    expect(file!.code).toContain('read -rsp');
    expect(file!.code).toContain('umask 077');
  });

  it('gives a rotated agent the one line to replace and a restart, never a new config or a first start', () => {
    const [config, linux, windows] = setupTabs({ name: 'a', role: 'agent', token: TOKEN, rotated: true });
    expect(config!.code).toBe(`primary_token: "${TOKEN}"`);
    expect(linux!.code).toContain('systemctl restart zeroaggro-agent');
    expect(windows!.code).toContain('Restart-Service zeroaggro-agent');
    for (const t of [linux!, windows!]) expect(t.code).not.toMatch(/-once|enable --now|sc\.exe start|Copy-Item|install -o|New-Service|useradd|https:|za_ag_/);
  });

  it('gives a rotated relay the token file’s new content and a restart, and leaves relay.json alone', () => {
    const [file, linux, windows] = setupTabs({ name: 'r', role: 'relay', token: TOKEN, rotated: true });
    expect([file!.label, file!.code]).toEqual(['Token file', TOKEN]);
    expect(linux!.code).toContain('> /etc/zeroaggro/cloud-token');
    expect(linux!.code).toContain('systemctl restart zeroaggro-relay');
    expect(windows!.code).toMatch(/zeroaggro-relay\.exe" service stop\n.*zeroaggro-relay\.exe" service start$/);
    for (const t of [linux!, windows!]) expect(t.code).not.toMatch(/za_ag_|"cloud"/);
  });
});

describe('device rules', () => {
  const at = (sec: number) => new Date(NOW - sec * 1000).toISOString();

  it('names every liveness state in words', () => {
    expect(deviceLiveness({ status: 'ok', last_seen_at: at(8) }, NOW)).toEqual({ tone: 'ok', label: 'Healthy', ago: '8s ago' });
    expect(deviceLiveness({ status: 'late', last_seen_at: at(70) }, NOW)).toMatchObject({ tone: 'warn', label: 'Late' });
    expect(deviceLiveness({ status: 'missing', last_seen_at: at(400) }, NOW)).toMatchObject({ tone: 'crit', label: 'Unreachable' });
    expect(deviceLiveness({ status: 'never_seen', last_seen_at: null }, NOW)).toEqual({ tone: 'pend', label: 'Waiting for first heartbeat…', ago: null });
  });

  it('reads CPU and RAM from the latest samples and the fullest disk; unknown stays unknown', () => {
    const m = (metric_name: string, value: number) => ({ source_id: 'h', metric_name, time: at(8), value });
    const disk = (mount: string, used: number) => ({ key: mount, mount, used_bytes: used, total_bytes: 100, warn_pct: null, full_in_days: null });
    expect(deviceVitals({ latest: [m('cpu_usage_percent', 18.4), m('memory_usage_percent', 130)], disks: [disk('/', 20), disk('/data', 84)] })).toEqual({ cpu: 18, ram: 100, disk: 84 });
    expect(deviceVitals({ latest: [], disks: [] })).toEqual({ cpu: null, ram: null, disk: null });
  });

  it('sums a relay’s collectors, and shows an unknown kind as sent', () => {
    expect(collectorLine([{ kind: 'imap', total: 2, ok: 1, failing: 1 }, { kind: 'mqtt', total: 1, ok: 1, failing: 0 }])).toBe('2 / 3 collectors ok · IMAP 2 · mqtt 1');
    expect(collectorLine([])).toBe('No collectors reported');
  });

  it('splits sources into a device’s own, the project’s and the relay-local ones', () => {
    const src = (id: string, over: Partial<Source> = {}) => ({ id, agent_id: null, runs_on: null, local_only: false, ...over }) as Source;
    const node = { id: 'nas', sources: ['listed'] } as unknown as Node;
    const all = [src('bound', { agent_id: 'nas' }), src('listed'), src('http'), src('orphan', { agent_id: 'deleted' }), src('imap', { local_only: true })];
    expect(sourcesOfDevice(all, node).map((s) => s.id)).toEqual(['bound', 'listed']);
    // A source of a device that is gone stays visible with the project's.
    expect(projectSources(all, [node]).map((s) => s.id)).toEqual(['http', 'orphan']);
  });

  it('refuses the names the cloud refuses', () => {
    expect(deviceNameProblem('  ')).toBe('Enter a name for the device.');
    expect(deviceNameProblem('x'.repeat(101))).toBe('Use at most 100 characters.');
    expect(deviceNameProblem('a\u0007b')).toBe('Remove control characters.');
    expect(deviceNameProblem('nas-01')).toBeNull();
  });

  it('says what a failed change means', () => {
    expect(describeDeviceError(new ApiError(403, '/x', 'Your plan allows 5 agents per project', 'plan_limit_exceeded'), 'create')).toBe(
      'Your plan allows 5 agents per project. Delete a device you no longer need or upgrade the plan.',
    );
    expect(describeDeviceError(new ApiError(403, '/x', 'no', 'forbidden'), 'delete')).toBe('Only owners and editors can change devices.');
    expect(describeDeviceError(new ApiError(404, '/x', 'no', 'not_found'), 'rotate')).toContain('no longer exists');
    // A lost answer to a rotation: the old token may be dead.
    expect(describeDeviceError(new ApiError(502, '/x', 'bad gateway'), 'rotate')).toContain('rotate again');
    expect(describeDeviceError(new TypeError('x'), 'create')).toBe('Something went wrong. Try again.');
  });
});

describe('agents client (cloud)', () => {
  const wire = { id: 'ag_1', name: 'nas-01', kind: 'agent', status: 'pending', last_seen_at: null };
  const client = (answer: () => Response) => {
    const fetch = vi.fn(async (_url: string, _init?: RequestInit) => answer());
    return { fetch, c: createAgentsClient({ fetch }) };
  };
  const call = (fetch: ReturnType<typeof client>['fetch']) => {
    const [url, init] = fetch.mock.calls[0]!;
    return { url, method: init?.method ?? 'GET', body: init?.body ? JSON.parse(String(init.body)) : undefined };
  };

  it('lists the bare array', async () => {
    const { c, fetch } = client(() => json([wire, { ...wire, id: 'ag_2', name: '', kind: 'relay', status: 'online', last_seen_at: '2026-12-11T13:59:30Z' }]));
    expect(await c.listAgents('home')).toEqual([
      { ...wire, kind: 'agent' },
      { id: 'ag_2', name: 'ag_2', kind: 'relay', status: 'online', last_seen_at: '2026-12-11T13:59:30Z' },
    ]);
    expect(call(fetch)).toEqual({ url: '/api/v1/projects/home/agents', method: 'GET', body: undefined });
  });

  it('creates with name and kind and returns the token once', async () => {
    const { c, fetch } = client(() => json({ agent: { ...wire, kind: 'relay' }, token: TOKEN }, 201));
    expect(await c.createAgent('home', { name: 'nas-01', kind: 'relay' })).toEqual({ agent: { ...wire, kind: 'relay' }, token: TOKEN });
    expect(call(fetch)).toEqual({ url: '/api/v1/projects/home/agents', method: 'POST', body: { name: 'nas-01', kind: 'relay' } });
  });

  it('rotates and deletes one agent, with its ID escaped', async () => {
    const r = client(() => json({ token: TOKEN }));
    expect(await r.c.rotateAgentToken('home', 'a/b')).toBe(TOKEN);
    expect(call(r.fetch)).toMatchObject({ url: '/api/v1/projects/home/agents/a%2Fb/rotate-token', method: 'POST' });
    const d = client(() => new Response(null, { status: 204 }));
    await d.c.deleteAgent('home', 'a/b');
    expect(call(d.fetch)).toMatchObject({ url: '/api/v1/projects/home/agents/a%2Fb', method: 'DELETE' });
  });

  it('rejects an answer without a token and passes the plan limit on', async () => {
    await expect(client(() => json({ agent: wire }, 201)).c.createAgent('home', { name: 'a', kind: 'agent' })).rejects.toBeInstanceOf(ApiError);
    await expect(client(() => json(adrError('plan_limit_exceeded', 'cap'), 403)).c.createAgent('home', { name: 'a', kind: 'agent' })).rejects.toMatchObject({ code: 'plan_limit_exceeded' });
  });
});

describe('agents client (demo)', () => {
  it('creates, reports, rotates and deletes in the demo’s own tables', async () => {
    const { agents, client, demo } = createFixtureApi();
    const { agent, token } = await agents.createAgent('game', { name: ' eu-3 ', kind: 'agent' });
    expect(agent).toMatchObject({ name: 'eu-3', kind: 'agent', status: 'pending', last_seen_at: null });
    expect(token).toMatch(/^za_ag_[A-Za-z0-9_-]{43}$/);
    const node = async () => (await client.listNodes('game')).find((n) => n.id === agent.id);
    expect(await node()).toMatchObject({ status: 'never_seen', role: 'agent', token_hint: token.slice(-4) });

    demo!.simulateHeartbeat('game', agent.id);
    expect(await node()).toMatchObject({ status: 'ok' });
    expect((await client.listSources('game')).filter((s) => s.agent_id === agent.id)).toHaveLength(2);

    expect(await agents.rotateAgentToken('game', agent.id)).not.toBe(token);
    await agents.deleteAgent('game', agent.id);
    expect(await node()).toBeUndefined();
    expect((await client.listSources('game')).some((s) => s.agent_id === agent.id)).toBe(false);
    await expect(agents.deleteAgent('game', agent.id)).rejects.toMatchObject({ code: 'not_found' });
  });

  it('takes a deleted device’s open issues with it, as the cloud does', async () => {
    const { agents, client } = createFixtureApi();
    expect(await client.listIssues('game', 'open')).toHaveLength(2);
    await agents.deleteAgent('game', 'eu-1');
    expect(await client.listIssues('game', 'open')).toEqual([]);
  });

  it('refuses bad names, unknown projects and more devices than the plan allows', async () => {
    const { agents } = createFixtureApi();
    await expect(agents.createAgent('game', { name: ' ', kind: 'agent' })).rejects.toMatchObject({ code: 'invalid_request', field: 'name' });
    await expect(agents.listAgents('nope')).rejects.toBeInstanceOf(ApiError);
    for (let i = (await agents.listAgents('game')).length; i < FIXTURE_MAX_DEVICES; i++) await agents.createAgent('game', { name: `x${i}`, kind: 'relay' });
    await expect(agents.createAgent('game', { name: 'one more', kind: 'agent' })).rejects.toMatchObject({ code: 'plan_limit_exceeded' });
  });

  it('keeps each demo’s changes to itself', async () => {
    const before = (await createFixtureApi().agents.listAgents('home')).length;
    await createFixtureApi().agents.createAgent('home', { name: 'x', kind: 'agent' });
    expect(await createFixtureApi().agents.listAgents('home')).toHaveLength(before);
  });
});
