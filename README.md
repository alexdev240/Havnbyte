<img src="design/havnbyte.png" alt="" width="76">

# Havnbyte

A self-hosted S3 gateway for Google Drive.

Point CubeCoders AMP and Coolify at a private S3 endpoint. Keep ordinary, downloadable backup files in a personal Google Drive account. If the gateway disappears, the verified files should still be usable.

**Project status · Design approved, implementation pending.** The screens below are design references with illustrative data. No validated installer is available yet. Keep your existing backups.

![Desktop overview concept](design/overview-dark.png)

## How it will work

1. Create an unprivileged Debian container using a single Proxmox host command. Finish setup in a browser on your LAN.
2. Connect your Google account, create buckets and issue independent credentials for AMP and Coolify.
3. Watch pending transfers, checksum verification and missing backup alerts. Restore via S3, the dashboard or directly from Drive.

The default mode waits for remote verification. An optional local acknowledgement mode accepts a window of data loss if the cache disk fails. Havnbyte will show which copies are still local.

![Mobile overview and file browser concepts](design/mobile-light.png)

## Continue development

Clone the project on any computer with Git and open the repository root in your preferred coding app.

```sh
git clone https://github.com/alexdev240/Havnbyte.git
cd Havnbyte
```

**One prompt for Antigravity Desktop, Codex or Claude Code**

> Continue Havnbyte from PROGRESS.md. Follow AGENTS.md and MASTER_PROMPT.md, verify the current branch and work through the remaining milestones.

See [switching computers and agents](docs/HANDOFF.md) for in-progress branches, local prerequisites and clean handoffs.

| For | Read |
| --- | --- |
| Current work and remaining checks | [Progress](PROGRESS.md) · [Roadmap](DEVELOPMENT_ROADMAP.md) |
| Agent instructions | [Master prompt](MASTER_PROMPT.md) · [Working agreement](AGENTS.md) |
| Requirements and rationale | [Specification](SPECIFICATION.md) · [Decisions](DECISIONS.md) |
| Implementation | [Architecture](ARCHITECTURE.md) · [Design system](DESIGN_SYSTEM.md) |
| Release evidence | [Testing](TESTING.md) |

MIT licensed. No telemetry or hosted control plane.
