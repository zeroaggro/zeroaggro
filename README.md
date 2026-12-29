# ZeroAggro

> *Catch issues before your users pull aggro.*

ZeroAggro monitors servers, game servers and apps, and shows **standing issues** instead of an endless alert log: a problem opens one issue, updates it while it lasts and resolves it when it is gone. An empty dashboard means everything is fine.

This repository holds the open-source parts: everything that runs on your machines or ships inside your app.

| Component | Where | What it does |
| --- | --- | --- |
| `zeroaggro-agent` | [`cmd/agent`](cmd/agent) | Reports CPU, memory, disk, folders and local JSON files of a Linux or Windows machine. It only makes outbound calls and never runs remote commands. |
| `zeroaggro-relay` | [`cmd/relay`](cmd/relay) | A self-hosted receiver with a SQLite database and a built-in dashboard. Use it on its own, or as the backup that alerts you when the hosted service or your internet connection is down. |
| Dashboard | [`ui`](ui) | The Vue 3 + TypeScript app that is embedded in the relay. It loads nothing from third parties. |
| Analytics SDKs | [`sdk/csharp`](sdk/csharp), [`sdk/c`](sdk/c) | Standalone clients for anonymous, opt-in game and app analytics. No user, device or install IDs. |
| `zeroaggro-updater` | [`cmd/zeroaggro-updater`](cmd/zeroaggro-updater) | Keeps a Docker installation of the relay up to date from the signed release feed, and rolls back an update that does not start. |

The hosted service at [zeroaggro.com](https://zeroaggro.com) (`zeroaggro-cloud`) is not open source and not part of this repository. The agent and the relay work without it.

## Quick start

- **Monitor a machine:** [zeroaggro.com/docs/agent](https://zeroaggro.com/docs/agent)
- **Host your own relay:** [zeroaggro.com/docs/relay](https://zeroaggro.com/docs/relay)
- **Add analytics to your game or app:** [zeroaggro.com/docs/analytics](https://zeroaggro.com/docs/analytics)

Ready-made binaries are on the [releases page](https://github.com/zeroaggro/zeroaggro/releases). Download `SHA256SUMS` next to them and check them before you install:

```sh
sha256sum -c --ignore-missing SHA256SUMS
```

Example configurations: [`agent.example.yaml`](cmd/agent/agent.example.yaml) and [`relay.example.json`](cmd/relay/relay.example.json). The systemd units are [`zeroaggro-agent.service`](deploy/agent/zeroaggro-agent.service) and [`zeroaggro-relay.service`](deploy/systemd/zeroaggro-relay.service).

## Build from source

You need the Go version in [`go.mod`](go.mod) or newer. The dashboard also needs the Node.js version in [`ui/.nvmrc`](ui/.nvmrc).

```sh
# The agent
go build ./cmd/agent

# The relay with the dashboard
cd ui && npm ci && npm run build && cd ..
go build -tags embedui ./cmd/relay
```

Without `-tags embedui` the relay builds without Node.js and serves a placeholder page instead of the dashboard. `docker build -t zeroaggro-relay .` builds the relay image, dashboard included.

The SDKs have their own build instructions: [C#](sdk/csharp/README.md) and [C](sdk/c/README.md).

## Contributing and security

Bug reports and ideas are welcome as [issues](https://github.com/zeroaggro/zeroaggro/issues). The commits here are published snapshots, so pull requests can't be merged directly: accepted changes appear with the next snapshot.

Please don't report a vulnerability in a public issue. Use **Report a vulnerability** on the repository's [Security tab](https://github.com/zeroaggro/zeroaggro/security) instead.

## License

[Apache License 2.0](LICENSE)
