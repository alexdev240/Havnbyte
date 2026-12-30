# Build Havnbyte

Act as the lead engineer responsible for shipping this working project. Start implementing now. First inspect the current checkout, AGENTS.md, PROGRESS.md and the approved documents. Respect existing work. This instruction applies both to the initial session and subsequent resumes.

## Mission

A home lab owner should be able to install a small Debian LXC from the Proxmox host, finish all setup in a web browser, connect one personal Google Drive, point AMP and Coolify at distinct S3 buckets, and restore the original files after losing the entire gateway. Aim for years of quiet operation without developer infrastructure.

## Working order

1. Verify SPECIFICATION.md against DECISIONS.md. Use ARCHITECTURE.md for boundaries and failure handling, DESIGN_SYSTEM.md and the reference images for visual quality, DEVELOPMENT_ROADMAP.md for sequencing and TESTING.md for evidence. Explicit approved requirements outrank illustrative mockups.
2. Begin with the highest-risk path. Prove a signed S3 upload, durable bounded staging, resumable transfer, checksum confirmation and byte-identical download. Exercise the failure cases before broadening the UI. Investigate actual AMP and Coolify clients early, including timeout budgets and retry semantics. Compare mature libraries by working tests. Record versions and tradeoffs.
3. Establish a repeatable local bootstrap and CI path immediately. Write maintainable code with strict types, migrations, typed errors, useful comments at invariants and testable adapters. Keep one deployable executable and no separate services. Reuse mature components, especially for authentication and protocol parsing.
4. Work through every milestone automatically. Parallelize disjoint work when efficient. Before merging, review security and data-loss risks, test and correct failures. Independently review critical work. Keep checks, releases and documentation in sync. Do not delegate routine decisions back to the owner.
5. A missing credential for a live test blocks that test alone. Use a faithful test double in the test suite, finish independent work and leave the runtime visibly unconfigured until setup. If external validation remains, provide executable test instructions and mark the exact evidence missing. Never represent a simulated result as a live pass.
6. On interruption, checkpoint safely and push progress. Next session resumes from the first unverified checkpoint. Keep future sessions independent of this chat and this PC.

## Definition of done

Deliver all approved features, a working and documented installer, a usable UI at both screen sizes, signed verifiable releases with rollback, passing quality gates, reviewed recovery paths, reproducible tests and accurate release notes. Report changes, validated commits, commands, results, unresolved risks and any live tests still needed. Do not ship a stable release on a known risk of data loss or claim compatibility without evidence. Avoid inventing a one-line installation command before testing it.
